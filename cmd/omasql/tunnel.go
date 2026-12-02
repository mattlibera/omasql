package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"omasql/internal/config"
	"omasql/internal/db"
	"omasql/internal/secrets"
	"omasql/internal/tunnel"
	"omasql/internal/ui"
)

// openTunnel resolves a connection, serves it on bind:port and checks the
// credentials through the tunnel itself.
type openedTunnel struct {
	c         config.Connection
	pw        string
	target    db.Target
	host      string
	port      int
	isMariaDB bool
	stop      func()
}

func openTunnel(ctx context.Context, id, bind string, port int) (*openedTunnel, error) {
	c, err := findConnection(ctx, id)
	if err != nil {
		return nil, err
	}
	pw, err := ui.NewRealBackend().Password(ctx, c)
	if errors.Is(err, secrets.ErrNeedsPrompt) {
		pw, err = promptPassword(c)
	}
	if err != nil {
		return nil, err
	}
	t, err := ui.ResolveTarget(ctx, c)
	if err != nil {
		return nil, err
	}
	closeTarget := func() {
		if t.Close != nil {
			t.Close()
		}
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(bind, strconv.Itoa(port)))
	if err != nil {
		closeTarget()
		return nil, err
	}
	tctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tunnel.Serve(tctx, ln, t.DialContext, func(err error) {
			fmt.Fprintln(os.Stderr, "omasql: tunnel:", err)
		})
	}()
	o := &openedTunnel{c: c, pw: pw, target: t, host: bind, port: ln.Addr().(*net.TCPAddr).Port}
	o.stop = func() {
		cancel()
		<-done
		closeTarget()
	}
	if o.host == "0.0.0.0" || o.host == "::" {
		o.host = "127.0.0.1"
	}

	// Check the credentials through the tunnel before handing it out.
	probe := c
	probe.Transport, probe.Host, probe.Port, probe.Socket = config.TCP, o.host, o.port, ""
	s, err := db.Open(ctx, probe, pw, db.Target{Network: "tcp", Addr: net.JoinHostPort(o.host, strconv.Itoa(o.port))})
	if err != nil {
		o.stop()
		return nil, err
	}
	o.isMariaDB = s.Info().IsMariaDB
	s.Close()
	return o, nil
}

func (o *openedTunnel) server() tunnel.Server {
	return tunnel.Server{Postgres: o.c.IsPostgres(), MariaDB: o.isMariaDB}
}

func newTunnelCmd() *cobra.Command {
	var port int
	var bind string
	cmd := &cobra.Command{
		Use:   "tunnel <connection-id | project-dir>",
		Short: "Expose a connection (docker, ssh, socket) on a local TCP port",
		Long: "Resolves the connection the same way the TUI does and forwards a local port to it,\n" +
			"so any tool (mycli, a migration, Tinkerwell) can use it. Runs until ctrl+c.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			o, err := openTunnel(ctx, args[0], bind, port)
			if err != nil {
				return err
			}
			defer o.stop()
			c := o.c
			addr := net.JoinHostPort(o.host, strconv.Itoa(o.port))
			fmt.Printf("%s (%s) is on %s\n", c.DisplayName(), o.target.Describe(c), addr)
			scheme := "mysql"
			if c.IsPostgres() {
				scheme = "postgres"
			}
			fmt.Printf("  %s://%s@%s/%s\n", scheme, c.User, addr, c.Database)
			if c.IsReadOnly() {
				fmt.Println("  warning: read-only is not enforced through the tunnel")
			}
			if bind != "127.0.0.1" && bind != "localhost" && bind != "::1" {
				fmt.Printf("  warning: listening on %s, reachable from other machines\n", bind)
			}
			fmt.Println("ctrl+c to close")
			<-ctx.Done()
			return nil
		},
	}
	cmd.Flags().IntVarP(&port, "port", "p", 0, "local port (default: a free one)")
	cmd.Flags().StringVar(&bind, "bind", "127.0.0.1", "local address to listen on")
	return cmd
}

// runClient runs inv in the foreground through the tunnel and exits with its
// status. ctrl+c goes to the client, not to omasql.
func runClient(o *openedTunnel, inv tunnel.Invocation, stdin io.Reader) error {
	if inv.Defaults != "" {
		dir, err := os.MkdirTemp("", "omasql-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		f := filepath.Join(dir, "client.cnf")
		if err := os.WriteFile(f, []byte(inv.Defaults), 0o600); err != nil {
			return err
		}
		for i, a := range inv.Args {
			inv.Args[i] = strings.ReplaceAll(a, tunnel.DefaultsPlaceholder, f)
		}
		if inv.DefaultsEnv != "" {
			inv.Env = append(inv.Env, inv.DefaultsEnv+"="+f)
		}
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	defer signal.Stop(sig)
	go func() {
		for range sig {
		}
	}()
	c := exec.Command(inv.Path, inv.Args...)
	c.Stdin, c.Stdout, c.Stderr = stdin, os.Stdout, os.Stderr
	c.Env = append(os.Environ(), inv.Env...)
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return exitCode(ee.ExitCode())
	}
	return err
}

// exitCode carries a child's exit status out to main.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// splitDash separates cobra args from the pass-through args after "--".
func splitDash(cmd *cobra.Command, args []string) (own, extra []string) {
	if i := cmd.ArgsLenAtDash(); i >= 0 {
		return args[:i], args[i:]
	}
	return args, nil
}

func newShellCmd() *cobra.Command {
	var client string
	cmd := &cobra.Command{
		Use:   "shell <connection-id | project-dir> [-- client args]",
		Short: "Open mycli or the mysql/mariadb client over the connection's transport",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			own, extra := splitDash(cmd, args)
			if len(own) != 1 {
				return errors.New("shell takes one connection")
			}
			ctx := cmd.Context()
			o, err := openTunnel(ctx, own[0], "127.0.0.1", 0)
			if err != nil {
				return err
			}
			defer o.stop()
			cl, err := tunnel.SystemEnv().FindShell(client, o.server())
			if err != nil {
				return err
			}
			return runClient(o, tunnel.Shell(cl, o.c, o.host, o.port, o.pw, extra), os.Stdin)
		},
	}
	cmd.Flags().StringVar(&client, "client", "", "client binary (default: mycli, then mariadb/mysql)")
	return cmd
}

func newDumpCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "dump <connection-id | project-dir> [tables…] [-- mysqldump args]",
		Short: "Run mysqldump/mariadb-dump over the connection's transport (SQL to stdout)",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			own, extra := splitDash(cmd, args)
			if len(own) < 1 {
				return errors.New("dump needs a connection")
			}
			ctx := cmd.Context()
			o, err := openTunnel(ctx, own[0], "127.0.0.1", 0)
			if err != nil {
				return err
			}
			defer o.stop()
			cl, err := tunnel.SystemEnv().FindDump(o.server())
			if err != nil {
				return err
			}
			inv, err := tunnel.Dump(cl, o.c, o.host, o.port, o.pw, own[1:], extra)
			if err != nil {
				return err
			}
			return runClient(o, inv, os.Stdin)
		},
	}
}
