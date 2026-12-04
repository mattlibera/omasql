package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/mattlibera/omasql/internal/config"
	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/docker"
	"github.com/mattlibera/omasql/internal/export"
	"github.com/mattlibera/omasql/internal/keymap"
	"github.com/mattlibera/omasql/internal/notify"
	"github.com/mattlibera/omasql/internal/project"
	"github.com/mattlibera/omasql/internal/secrets"
	"github.com/mattlibera/omasql/internal/theme"
	"github.com/mattlibera/omasql/internal/ui"
)

// version is set by `make` (-ldflags -X); `go install …@v0.1.0` leaves it
// empty and the module version comes from the build info instead.
var version = ""

func buildVersion() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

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
		Use:           "omasql [connection-id | project-dir | sqlite-file | mysql://, postgres:// or sqlite:// url]",
		Short:         "A lazygit-style MySQL, MariaDB, PostgreSQL and SQLite client for the terminal",
		Version:       buildVersion(),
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
				} else if _, saved := savedConnection(args[0]); !saved && config.IsSQLiteFile(args[0]) {
					c, err := config.SQLiteFile(args[0])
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
	root.AddCommand(newTestCmd(), newLsCmd(), newExecCmd(), newTunnelCmd(), newShellCmd(), newDumpCmd(), newRestoreCmd(), newImportCmd())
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
	tty, done, err := ttyIn()
	if err != nil {
		return "", errors.New("password required but there is no terminal to ask on")
	}
	defer done()
	fd := int(tty.Fd())
	// ReadPassword turns echo off; ctrl+c must not leave it off, and must
	// cancel even when a command has already claimed SIGINT.
	if st, err := term.GetState(fd); err == nil {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer signal.Stop(sig)
		type result struct {
			b   []byte
			err error
		}
		res := make(chan result, 1)
		fmt.Fprintf(os.Stderr, "password for %s: ", c.DisplayName())
		go func() {
			b, err := term.ReadPassword(fd)
			res <- result{b, err}
		}()
		select {
		case r := <-res:
			fmt.Fprintln(os.Stderr)
			return string(r.b), r.err
		case <-sig:
			term.Restore(fd, st)
			fmt.Fprintln(os.Stderr)
			return "", errors.New("cancelled")
		}
	}
	fmt.Fprintf(os.Stderr, "password for %s: ", c.DisplayName())
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

// ttyIn is the terminal to ask questions on: stdin, or /dev/tty when stdin
// carries data (e.g. a dump piped into restore).
func ttyIn() (*os.File, func(), error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		return os.Stdin, func() {}, nil
	}
	f, err := os.Open("/dev/tty")
	if err != nil {
		return nil, nil, err
	}
	return f, func() { f.Close() }, nil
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
	if _, saved := savedConnection(id); !saved && config.IsSQLiteFile(id) {
		return config.SQLiteFile(id)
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

// savedConnection looks id up among the saved connections (which win over
// a file of the same name in the working directory).
func savedConnection(id string) (config.Connection, bool) {
	conns, err := config.LoadConnections(config.ConnectionsPath())
	if err != nil {
		return config.Connection{}, false
	}
	return config.Find(conns, id)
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
	var format, nullText, table string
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
			stmts := db.Split(dialectFor(cmd.Context(), args[0]), src)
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
			ds, ok := s.(*db.Session)
			if !ok {
				return errors.New("unsupported session")
			}
			out := bufio.NewWriterSize(cmd.OutOrStdout(), 64<<10)
			defer out.Flush()
			for _, st := range stmts {
				w, err := export.New(out, format, nullText)
				if err != nil {
					return err
				}
				w.SQL(ds.Info().DialectOf(), table)
				r, err := ds.Stream(ctx, st.Text, w)
				if err != nil {
					return err
				}
				if !r.HasRows {
					fmt.Fprintf(cmd.ErrOrStderr(), "%d rows affected\n", r.Affected)
					continue
				}
				if err := w.End(); err != nil {
					return err
				}
			}
			return out.Flush()
		},
	}
	c.Flags().StringVarP(&format, "format", "f", "table", "table | csv | tsv | json | jsonl | sql (rows stream, no size limit)")
	c.Flags().StringVar(&table, "table", "export", "table name for -f sql INSERT statements")
	c.Flags().StringVar(&nullText, "null", `\N`, "how csv/tsv write NULL (table shows NULL, and 'NULL' for the string)")
	c.Flags().BoolVar(&yes, "yes", false, "allow destructive statements (DROP, TRUNCATE, ALTER, UPDATE/DELETE without WHERE)")
	return c
}
