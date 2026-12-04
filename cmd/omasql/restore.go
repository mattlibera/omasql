package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/mattlibera/omasql/internal/config"
	"github.com/mattlibera/omasql/internal/tunnel"
)

// dumpInput is a dump file opened for loading: decompressed, its format
// sniffed, with a byte counter for progress.
type dumpInput struct {
	r      io.Reader
	read   *atomic.Int64 // bytes of the file consumed (compressed, if gzipped)
	size   int64         // file size, -1 when unknown (stdin)
	custom bool          // pg_dump custom format (needs pg_restore)
	gz     bool
	close  func()
}

type countingReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func openDump(path string) (*dumpInput, error) {
	in := &dumpInput{read: &atomic.Int64{}, size: -1, close: func() {}}
	var f io.Reader = os.Stdin
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		if st, err := file.Stat(); err == nil {
			in.size = st.Size()
		}
		f, in.close = file, func() { file.Close() }
	}
	br := bufio.NewReaderSize(countingReader{f, in.read}, 64<<10)
	if magic, _ := br.Peek(2); bytes.Equal(magic, []byte{0x1f, 0x8b}) {
		gz, err := gzip.NewReader(br)
		if err != nil {
			in.close()
			return nil, err
		}
		in.gz = true
		br = bufio.NewReaderSize(gz, 64<<10)
	}
	if magic, _ := br.Peek(5); string(magic) == "PGDMP" {
		in.custom = true
	}
	in.r = br
	return in, nil
}

// progress prints "restoring 12.3 MB / 40.0 MB (31%)" to a terminal stderr
// until stop is called, with a row count when rows is given.
func progress(in *dumpInput, verb string, rows *atomic.Int64) (stop func()) {
	if !term.IsTerminal(int(os.Stderr.Fd())) {
		return func() {}
	}
	done := make(chan struct{})
	finished := make(chan struct{})
	line := func() string {
		s := verb + " " + human(in.read.Load())
		if in.size > 0 {
			s += fmt.Sprintf(" / %s (%d%%)", human(in.size), in.read.Load()*100/in.size)
		}
		if rows != nil {
			s += ", " + plural(rows.Load(), "row")
		}
		return s
	}
	go func() {
		defer close(finished)
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				fmt.Fprintf(os.Stderr, "\r\033[K%s\n", line())
				return
			case <-t.C:
				fmt.Fprintf(os.Stderr, "\r\033[K%s", line())
			}
		}
	}()
	return func() { close(done); <-finished }
}

func human(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// confirmRestore asks before loading: production needs the database name
// typed, anything else a y.
func confirmRestore(c config.Connection, file string) error {
	target := c.Database
	if c.IsSQLite() {
		target = filepath.Base(c.Path)
	}
	if target == "" {
		target = c.ID
	}
	return confirm(c, fmt.Sprintf("Restore %s into %s on %s", file, target, c.DisplayName()), target, "not restored")
}

// confirm asks question on the terminal: production needs typed entered,
// anything else a y. refused is the error text for a no.
func confirm(c config.Connection, question, typed, refused string) error {
	tty, done, err := ttyIn()
	if err != nil {
		return errors.New("this needs confirmation but there is no terminal; pass --yes")
	}
	defer done()
	rd := bufio.NewReader(tty)
	if c.Env == "production" {
		fmt.Fprintf(os.Stderr, "%s (PRODUCTION)?\nType %s to confirm: ", question, typed)
		ans, _ := rd.ReadString('\n')
		if strings.TrimSpace(ans) != typed {
			return errors.New(refused + ": confirmation did not match")
		}
		return nil
	}
	fmt.Fprintf(os.Stderr, "%s (%s)? [y/N] ", question, c.Env)
	ans, _ := rd.ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(ans)); a != "y" && a != "yes" {
		return errors.New(refused)
	}
	return nil
}

func newRestoreCmd() *cobra.Command {
	var yes, pause bool
	var database string
	cmd := &cobra.Command{
		Use:   "restore <connection-id | project-dir> <file | -> [-- client args]",
		Short: "Load a SQL dump (or pg_dump -Fc archive, optionally .gz) into a connection",
		Long: "Loads the dump with the server's own client over the connection's transport:\n" +
			"mysql/mariadb for MySQL, psql (or pg_restore for custom-format archives) for\n" +
			"Postgres. Stops at the first error. Asks first: production needs the database\n" +
			"name typed; --yes skips the question.",
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return pauseAfter(pause, func() error { return runRestore(cmd, args, yes, database) })
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	cmd.Flags().StringVarP(&database, "database", "d", "", "load into this database instead of the connection's")
	cmd.Flags().BoolVar(&pause, "pause", false, "wait for enter before exiting (used by the TUI)")
	cmd.Flags().MarkHidden("pause")
	return cmd
}

func runRestore(cmd *cobra.Command, args []string, yes bool, database string) error {
	own, extra := splitDash(cmd, args)
	if len(own) != 2 {
		return errors.New("restore takes a connection and a file (- for stdin)")
	}
	in, err := openDump(own[1])
	if err != nil {
		return err
	}
	defer in.close()
	ctx := cmd.Context()
	if c, err := findConnection(ctx, own[0]); err == nil && c.IsSQLite() {
		if in.custom {
			return errors.New("this is a pg_dump custom-format archive; the connection is a SQLite file")
		}
		if c.IsReadOnly() {
			return errors.New("the connection is read-only (env = production); restore into a writable copy")
		}
		if err := sqliteExists(c); err != nil {
			return err
		}
		if !yes {
			if err := confirmRestore(c, own[1]); err != nil {
				return err
			}
		}
		inv, err := sqliteRestore(c, exec.LookPath, extra)
		if err != nil {
			return err
		}
		stop := progress(in, "restoring", nil)
		err = runSQLiteClient(inv, in.r, os.Stdout)
		stop()
		return err
	}
	o, err := openTunnel(ctx, own[0], "127.0.0.1", 0)
	if err != nil {
		return err
	}
	defer o.stop()
	if database != "" {
		o.c.Database = database
	}
	if in.custom && !o.c.IsPostgres() {
		return errors.New("this is a pg_dump custom-format archive; the connection is MySQL")
	}
	if !yes {
		if err := confirmRestore(o.c, own[1]); err != nil {
			return err
		}
	}
	cl, err := tunnel.SystemEnv().FindRestore(o.server(), in.custom)
	if err != nil {
		return err
	}
	stop := progress(in, "restoring", nil)
	err = runClient(o, tunnel.Restore(cl, o.c, o.host, o.port, o.pw, extra), in.r, os.Stdout)
	stop()
	return err
}
