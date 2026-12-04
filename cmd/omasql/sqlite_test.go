package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattlibera/omasql/internal/config"
)

func lookIn(found ...string) func(string) (string, error) {
	return func(name string) (string, error) {
		for _, f := range found {
			if f == name {
				return "/usr/bin/" + name, nil
			}
		}
		return "", errors.New("not found")
	}
}

func TestSQLiteInvocations(t *testing.T) {
	ro, rw := true, false
	c := config.Connection{ID: "f", Engine: config.SQLite, Path: "/d/app.sqlite", ReadOnly: &rw}
	inv, err := sqliteShell(c, "", lookIn("litecli", "sqlite3"), nil)
	if err != nil || inv.Path != "/usr/bin/litecli" || strings.Join(inv.Args, " ") != "/d/app.sqlite" {
		t.Errorf("shell: %+v %v", inv, err)
	}
	c.ReadOnly = &ro
	inv, _ = sqliteShell(c, "", lookIn("litecli", "sqlite3"), []string{"-header"})
	if inv.Path != "/usr/bin/sqlite3" || strings.Join(inv.Args, " ") != "-readonly -header /d/app.sqlite" {
		t.Errorf("read-only shell should use sqlite3 -readonly: %+v", inv)
	}
	if _, err := sqliteShell(c, "", lookIn(), nil); err == nil || !strings.Contains(err.Error(), "sqlite3") {
		t.Errorf("no client: %v", err)
	}
	inv, _ = sqliteDump(c, lookIn("sqlite3"), []string{"users", "orders"})
	if strings.Join(inv.Args, "|") != "-readonly|/d/app.sqlite|.dump users orders" {
		t.Errorf("dump: %v", inv.Args)
	}
	inv, _ = sqliteRestore(c, lookIn("sqlite3"), nil)
	if strings.Join(inv.Args, " ") != "-bail /d/app.sqlite" {
		t.Errorf("restore: %v", inv.Args)
	}
}

func TestSQLiteDumpRestoreRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "src.sqlite")
	if out, err := exec.Command("sqlite3", src, "CREATE TABLE t (id INTEGER PRIMARY KEY, at DATETIME); INSERT INTO t VALUES (1, '2024-01-02T03:04:05Z');").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	dump := filepath.Join(dir, "d.sql")
	root := newRootCmd()
	root.SetArgs([]string{"dump", src, "-o", dump})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "dst.sqlite")
	os.WriteFile(dst, nil, 0o600)
	root = newRootCmd()
	root.SetArgs([]string{"restore", dst, dump, "--yes"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("sqlite3", dst, "SELECT at FROM t").Output()
	if err != nil || strings.TrimSpace(string(out)) != "2024-01-02T03:04:05Z" {
		t.Errorf("restored %q %v", out, err)
	}
	root = newRootCmd()
	root.SetArgs([]string{"tunnel", src})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "SQLite") {
		t.Errorf("tunnel to a file: %v", err)
	}
}
