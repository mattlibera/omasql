package main

import (
	"bufio"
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
	"syscall"

	"github.com/spf13/cobra"

	"github.com/mattlibera/omasql/internal/config"
	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/secrets"
	"github.com/mattlibera/omasql/internal/tunnel"
	"github.com/mattlibera/omasql/internal/ui"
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
	if c.IsSQLite() {
		return nil, errSQLiteTunnel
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
	ssl := o.c.SSL
	return tunnel.Server{Postgres: o.c.IsPostgres(), MariaDB: o.isMariaDB,
		StrictTLS: ssl == "required" || ssl == "verify-ca" || ssl == "verify-full"}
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
func runClient(o *openedTunnel, inv tunnel.Invocation, stdin io.Reader, stdout io.Writer) error {
	if inv.Defaults != "" {
		dir, err := os.MkdirTemp("", "omasql-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		f := filepath.Join(dir, "client.cnf")
		if inv.DefaultsEnv == "" { // a mysql/mariadb option file
			home, _ := os.UserHomeDir()
			inv.Defaults = tunnel.WithIncludes(inv.Defaults, tunnel.OptionFiles(home), func(p string) bool {
				st, err := os.Stat(p)
				return err == nil && st.Mode().IsRegular()
			})
		}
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
	// ctrl+c reaches the client through the terminal; omasql ignores it.
	// SIGHUP/SIGTERM are passed on, and omasql waits for the client so the
	// deferred cleanup (the password file, the tunnel) still runs.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGHUP, syscall.SIGTERM)
	defer signal.Stop(sig)
	c := exec.Command(inv.Path, inv.Args...)
	c.Stdin, c.Stdout = stdin, stdout
	c.Stderr = os.Stderr
	c.Env = append(os.Environ(), inv.Env...)
	if err := c.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case s := <-sig:
				if s != os.Interrupt {
					c.Process.Signal(s)
				}
			case <-done:
				return
			}
		}
	}()
	err := c.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return exitCode(128 + int(ws.Signal()))
		}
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
			if c, err := findConnection(ctx, own[0]); err == nil && c.IsSQLite() {
				if err := sqliteExists(c); err != nil {
					return err
				}
				inv, err := sqliteShell(c, client, exec.LookPath, extra)
				if err != nil {
					return err
				}
				return runSQLiteClient(inv, os.Stdin, os.Stdout)
			}
			o, err := openTunnel(ctx, own[0], "127.0.0.1", 0)
			if err != nil {
				return err
			}
			defer o.stop()
			cl, err := tunnel.SystemEnv().FindShell(client, o.server())
			if err != nil {
				return err
			}
			return runClient(o, tunnel.Shell(cl, o.c, o.host, o.port, o.pw, extra), os.Stdin, os.Stdout)
		},
	}
	cmd.Flags().StringVar(&client, "client", "", "client binary (default: mycli, then mariadb/mysql)")
	return cmd
}

func newDumpCmd() *cobra.Command {
	var database, output string
	var pause bool
	cmd := &cobra.Command{
		Use:   "dump <connection-id | project-dir> [tables…] [-- dump tool args]",
		Short: "Run mysqldump/mariadb-dump/pg_dump over the connection's transport",
		Long: "Writes SQL to stdout, or to --output (never overwriting; removed if the dump fails).\n" +
			"Postgres tables can be schema-qualified (public.users); -- -n <schema> dumps a schema.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return pauseAfter(pause, func() error {
				own, extra := splitDash(cmd, args)
				if len(own) < 1 {
					return errors.New("dump needs a connection")
				}
				ctx := cmd.Context()
				if c, err := findConnection(ctx, own[0]); err == nil && c.IsSQLite() {
					if err := sqliteExists(c); err != nil {
						return err
					}
					inv, err := sqliteDump(c, exec.LookPath, own[1:])
					if err != nil {
						return err
					}
					return writeOutput(output, func(w io.Writer) error { return runSQLiteClient(inv, os.Stdin, w) })
				}
				o, err := openTunnel(ctx, own[0], "127.0.0.1", 0)
				if err != nil {
					return err
				}
				defer o.stop()
				if database != "" {
					o.c.Database = database
				}
				cl, err := tunnel.SystemEnv().FindDump(o.server())
				if err != nil {
					return err
				}
				inv, err := tunnel.Dump(cl, o.c, o.host, o.port, o.pw, own[1:], extra)
				if err != nil {
					return err
				}
				if output == "" {
					return runClient(o, inv, os.Stdin, os.Stdout)
				}
				f, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
				if err != nil {
					return err
				}
				if err := runClient(o, inv, os.Stdin, f); err != nil {
					f.Close()
					os.Remove(output)
					return err
				}
				if err := f.Close(); err != nil {
					os.Remove(output)
					return err
				}
				fmt.Fprintf(os.Stderr, "dumped to %s (%s)\n", output, fileSize(output))
				return nil
			})
		},
	}
	cmd.Flags().StringVarP(&database, "database", "d", "", "dump this database instead of the connection's")
	cmd.Flags().StringVarP(&output, "output", "o", "", "write to this file instead of stdout (never overwrites)")
	cmd.Flags().BoolVar(&pause, "pause", false, "wait for enter before exiting (used by the TUI)")
	cmd.Flags().MarkHidden("pause")
	return cmd
}

func fileSize(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "?"
	}
	return human(st.Size())
}

// pauseAfter runs fn and, when pause is set, shows the outcome and waits for
// enter so the TUI's terminal handoff doesn't swallow it.
func pauseAfter(pause bool, fn func() error) error {
	err := fn()
	if !pause {
		return err
	}
	var ec exitCode
	switch {
	case err == nil:
		fmt.Fprint(os.Stderr, "\ndone")
	case errors.As(err, &ec):
		fmt.Fprintf(os.Stderr, "\nfailed (exit status %d)", int(ec))
	default:
		fmt.Fprintf(os.Stderr, "\nError: %v", err)
	}
	fmt.Fprint(os.Stderr, " — press enter to return ")
	if tty, done, terr := ttyIn(); terr == nil {
		bufio.NewReader(tty).ReadString('\n')
		done()
	}
	if err != nil && !errors.As(err, &ec) {
		return exitCode(1) // already shown
	}
	return err
}
