package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mattlibera/omasql/internal/config"
	"github.com/mattlibera/omasql/internal/tunnel"
)

const needSQLite3 = "this needs the sqlite3 client on your PATH (omarchy pkg add sqlite)"

// sqliteShell opens litecli (or sqlite3) on the file; read-only connections
// always get sqlite3 -readonly, which enforces it.
func sqliteShell(c config.Connection, client string, look func(string) (string, error), extra []string) (tunnel.Invocation, error) {
	ro := c.IsReadOnly()
	candidates := []string{"litecli", "sqlite3"}
	switch {
	case client != "" && ro && !strings.Contains(client, "sqlite3"):
		return tunnel.Invocation{}, fmt.Errorf("the connection is read-only and only sqlite3 -readonly enforces that; leave out --client %s", client)
	case client != "":
		candidates = []string{client}
	case ro:
		candidates = []string{"sqlite3"}
	}
	for _, name := range candidates {
		p, err := look(name)
		if err != nil {
			continue
		}
		var args []string
		if ro && strings.Contains(name, "sqlite3") {
			args = append(args, "-readonly")
		}
		args = append(append(args, extra...), c.Path)
		return tunnel.Invocation{Path: p, Args: args}, nil
	}
	if client != "" {
		return tunnel.Invocation{}, fmt.Errorf("%s not found on your PATH", client)
	}
	return tunnel.Invocation{}, errors.New(needSQLite3)
}

// sqliteDump writes the file (or some tables) as SQL with sqlite3 .dump.
func sqliteDump(c config.Connection, look func(string) (string, error), tables []string) (tunnel.Invocation, error) {
	p, err := look("sqlite3")
	if err != nil {
		return tunnel.Invocation{}, errors.New(needSQLite3)
	}
	return tunnel.Invocation{Path: p, Args: []string{"-readonly", c.Path, strings.TrimSpace(".dump " + strings.Join(tables, " "))}}, nil
}

// sqliteRestore feeds a dump to sqlite3, stopping at the first error.
func sqliteRestore(c config.Connection, look func(string) (string, error), extra []string) (tunnel.Invocation, error) {
	p, err := look("sqlite3")
	if err != nil {
		return tunnel.Invocation{}, errors.New(needSQLite3)
	}
	return tunnel.Invocation{Path: p, Args: append(append([]string{"-bail"}, extra...), c.Path)}, nil
}

// sqliteExists refuses a missing database file: sqlite3 would create it.
func sqliteExists(c config.Connection) error {
	if _, err := os.Stat(c.Path); err != nil {
		return fmt.Errorf("no database at %s (sqlite3 would create an empty one there)", c.Path)
	}
	return nil
}

// runSQLiteClient runs a local client (no tunnel, no password).
func runSQLiteClient(inv tunnel.Invocation, stdin io.Reader, stdout io.Writer) error {
	return runClient(nil, inv, stdin, stdout)
}

var errSQLiteTunnel = errors.New("that's a SQLite file: there's no server to tunnel to (open the file directly)")

// writeOutput runs fn into output (never overwriting; removed on failure),
// or stdout when output is "".
func writeOutput(output string, fn func(w io.Writer) error) error {
	if output == "" {
		return fn(os.Stdout)
	}
	f, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := fn(f); err != nil {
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
}
