package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"omasql/internal/config"
	"omasql/internal/db"
	"omasql/internal/docker"
	"omasql/internal/keymap"
	"omasql/internal/notify"
	"omasql/internal/project"
	"omasql/internal/secrets"
	"omasql/internal/theme"
	"omasql/internal/ui"
)

var version = "dev"

func main() {
	if err := newRootCmd().Execute(); err != nil {
		var ec exitCode
		if errors.As(err, &ec) {
			os.Exit(int(ec)) // a client's own status; it already said why
		}
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "omasql [connection-id | project-dir | mysql://url]",
		Short:         "A lazygit-style MySQL/MariaDB client for the terminal",
		Version:       version,
		Args:          cobra.MaximumNArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			initial := ""
			var extra []config.Connection
			if len(args) == 1 {
				initial = args[0]
				if config.IsURL(args[0]) {
					c, err := config.ParseURL(args[0])
					if err != nil {
						return err
					}
					extra, initial = []config.Connection{c}, c.ID
				} else if isDir(args[0]) {
					c, err := projectConnection(cmd.Context(), args[0])
					if err != nil {
						return err
					}
					extra, initial = []config.Connection{c}, c.ID
				}
			}
			return runTUI(initial, extra)
		},
	}
	root.AddCommand(newTestCmd(), newLsCmd(), newExecCmd(), newTunnelCmd(), newShellCmd(), newDumpCmd())
	return root
}

// isDir reports whether arg names a directory ("." or a path), which means
// project mode rather than a saved connection id.
func isDir(arg string) bool {
	if arg != "." && !strings.ContainsRune(arg, '/') {
		return false
	}
	fi, err := os.Stat(arg)
	return err == nil && fi.IsDir()
}

func projectConnection(ctx context.Context, dir string) (config.Connection, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	be := ui.NewRealBackend()
	var cts []docker.Container
	if d, ok := be.(interface {
		DockerContainers(context.Context) []docker.Container
	}); ok {
		cts = d.DockerContainers(ctx)
	}
	return project.Detect(dir, cts)
}

func runTUI(initial string, extra []config.Connection) error {
	km, err := keymap.LoadFile(filepath.Join(config.Dir(), "config.toml"))
	if err != nil {
		return err
	}
	settings, err := config.LoadSettings(config.SettingsPath())
	if err != nil {
		return err
	}
	pal, _ := theme.Load()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates, _ := theme.Watch(ctx)
	m := ui.New(ui.Options{
		Backend: ui.NewRealBackend(), Keymap: km, Palette: pal,
		ThemeUpdates: updates, InitialConnection: initial, Extra: extra,
		Notifier: notify.NewSystem(), NotifyAfter: settings.NotifyAfter, Mouse: settings.Mouse,
	})
	_, err = tea.NewProgram(m).Run()
	return err
}

func newTestCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "test <connection-id>",
		Short: "Check that a saved connection works",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := findConnection(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			be := ui.NewRealBackend()
			pw, err := be.Password(ctx, c)
			if errors.Is(err, secrets.ErrNeedsPrompt) {
				pw, err = promptPassword(c)
			}
			if err != nil {
				return err
			}
			start := time.Now()
			s, err := be.Connect(ctx, c, pw)
			if err != nil {
				return err
			}
			defer s.Close()
			info := s.Info()
			var b strings.Builder
			fmt.Fprintf(&b, "ok %s %s", info.Target, info.ServerVersion)
			if info.IsMariaDB {
				b.WriteString(" (MariaDB)")
			}
			if info.ReadOnly {
				b.WriteString(" read-only")
			}
			fmt.Fprintf(&b, " %dms", time.Since(start).Milliseconds())
			fmt.Fprintln(cmd.OutOrStdout(), b.String())
			return nil
		},
	}
}

func promptPassword(c config.Connection) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("password required but stdin is not a terminal")
	}
	fmt.Fprintf(os.Stderr, "password for %s: ", c.DisplayName())
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

func newLsCmd() *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "ls",
		Short: "List saved connections",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			conns, err := config.LoadConnections(config.ConnectionsPath())
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				type row struct {
					ID, Name, Group, Env, Transport, Database string
					ReadOnly                                  bool
				}
				rows := []row{}
				for _, c := range conns {
					rows = append(rows, row{c.ID, c.DisplayName(), c.Group, c.Env, string(c.Transport), c.Database, c.IsReadOnly()})
				}
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(rows)
			}
			tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tENV\tTRANSPORT\tDATABASE")
			for _, c := range conns {
				env := c.Env
				if c.IsReadOnly() {
					env += " (ro)"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", c.ID, c.DisplayName(), env, c.Transport, c.Database)
			}
			return tw.Flush()
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return c
}

// findConnection resolves a saved connection id or a project directory.
func findConnection(ctx context.Context, id string) (config.Connection, error) {
	if config.IsURL(id) {
		return config.ParseURL(id)
	}
	if isDir(id) {
		return projectConnection(ctx, id)
	}
	conns, err := config.LoadConnections(config.ConnectionsPath())
	if err != nil {
		return config.Connection{}, err
	}
	c, ok := config.Find(conns, id)
	if !ok {
		return c, fmt.Errorf("unknown connection %q", id)
	}
	return c, nil
}

func connectCLI(ctx context.Context, id string) (ui.Session, config.Connection, error) {
	c, err := findConnection(ctx, id)
	if err != nil {
		return nil, c, err
	}
	be := ui.NewRealBackend()
	pw, err := be.Password(ctx, c)
	if errors.Is(err, secrets.ErrNeedsPrompt) {
		pw, err = promptPassword(c)
	}
	if err != nil {
		return nil, c, err
	}
	s, err := be.Connect(ctx, c, pw)
	return s, c, err
}

func newExecCmd() *cobra.Command {
	var format, nullText string
	var yes bool
	c := &cobra.Command{
		Use:   "exec <connection-id> [sql]",
		Short: "Run SQL against a saved connection (reads stdin when sql is omitted)",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			src := ""
			if len(args) == 2 {
				src = args[1]
			} else {
				b, err := io.ReadAll(cmd.InOrStdin())
				if err != nil {
					return err
				}
				src = string(b)
			}
			stmts := db.SplitStatements(src)
			if len(stmts) == 0 {
				return errors.New("no SQL given")
			}
			for _, st := range stmts {
				if k, why := db.Classify(st.Text); k == db.KindDestructive && !yes {
					return fmt.Errorf("refusing to run without --yes: %s", why)
				}
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			s, _, err := connectCLI(ctx, args[0])
			if err != nil {
				return err
			}
			defer s.Close()
			out := cmd.OutOrStdout()
			for _, st := range stmts {
				r, err := s.Run(ctx, st.Text)
				if err != nil {
					return err
				}
				if !r.HasRows {
					fmt.Fprintf(cmd.ErrOrStderr(), "%d rows affected\n", r.Affected)
					continue
				}
				if err := writeResult(out, format, nullText, r); err != nil {
					return err
				}
				if r.Truncated {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: output limited to %d rows\n", db.MaxResultRows)
				}
			}
			return nil
		},
	}
	c.Flags().StringVarP(&format, "format", "f", "table", "table | csv | tsv | json")
	c.Flags().StringVar(&nullText, "null", `\N`, "how csv/tsv write NULL (table shows NULL, and 'NULL' for the string)")
	c.Flags().BoolVar(&yes, "yes", false, "allow destructive statements (DROP, TRUNCATE, ALTER, UPDATE/DELETE without WHERE)")
	return c
}

// writeResult prints r. NULL must stay distinguishable from the string
// 'NULL': csv/tsv write nullText (default \N, as LOAD DATA reads it) and the
// table quotes a literal 'NULL' string.
func writeResult(w io.Writer, format, nullText string, r db.Result) error {
	cell := func(v db.Value) string {
		if v.Null {
			return nullText
		}
		if v.Binary {
			return fmt.Sprintf("0x%x", v.Raw)
		}
		return string(v.Raw)
	}
	switch format {
	case "json":
		rows := make([]map[string]any, 0, len(r.Rows))
		for _, row := range r.Rows {
			m := map[string]any{}
			for i, v := range row {
				if v.Null {
					m[r.Columns[i]] = nil
				} else {
					m[r.Columns[i]] = cell(v)
				}
			}
			rows = append(rows, m)
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(rows)
	case "csv", "tsv":
		cw := csv.NewWriter(w)
		if format == "tsv" {
			cw.Comma = '\t'
		}
		cw.Write(r.Columns)
		for _, row := range r.Rows {
			rec := make([]string, len(row))
			for i, v := range row {
				rec[i] = cell(v)
			}
			cw.Write(rec)
		}
		cw.Flush()
		return cw.Error()
	case "table":
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, strings.Join(r.Columns, "\t"))
		for _, row := range r.Rows {
			rec := make([]string, len(row))
			for i, v := range row {
				rec[i] = ui.CellText(v)
				if !v.Null && !v.Binary && strings.EqualFold(string(v.Raw), "null") {
					rec[i] = "'" + string(v.Raw) + "'"
				}
			}
			fmt.Fprintln(tw, strings.Join(rec, "\t"))
		}
		return tw.Flush()
	}
	return fmt.Errorf("unknown format %q", format)
}
