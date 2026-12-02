package tunnel

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mattlibera/omasql/internal/config"
)

func env(installed map[string]string) Env {
	return Env{
		LookPath: func(n string) (string, error) {
			if _, ok := installed[n]; ok {
				return "/usr/bin/" + n, nil
			}
			return "", errors.New("no")
		},
		Version: func(p string) string { return installed[strings.TrimPrefix(p, "/usr/bin/")] },
	}
}

func TestFindShellAndFlavor(t *testing.T) {
	e := env(map[string]string{"mysql": "mysql from 11.4.2-MariaDB, client 15.2", "mysqldump": "Ver 8.4"})
	cl, err := e.FindShell("", Server{})
	if err != nil || cl.Path != "/usr/bin/mysql" || cl.Flavor != FlavorMariaDB {
		t.Fatalf("%+v %v", cl, err)
	}
	d, _ := e.FindDump(Server{MariaDB: true})
	if d.Path != "/usr/bin/mysqldump" || d.Flavor != FlavorMySQL {
		t.Fatalf("%+v", d)
	}
	e = env(map[string]string{"mycli": "", "mariadb": ""})
	if cl, _ := e.FindShell("", Server{MariaDB: true}); cl.Flavor != FlavorMycli {
		t.Fatal("mycli first")
	}
	if cl, _ := e.FindShell("mariadb", Server{MariaDB: true}); cl.Flavor != FlavorMariaDB {
		t.Fatal("prefer wins")
	}
	if cl, _ := e.FindShell("", Server{MariaDB: true, StrictTLS: true}); cl.Flavor != FlavorMariaDB {
		t.Fatal("mycli doesn't get the TLS settings")
	}
	e = env(nil)
	e.HasOmarchy = true
	if _, err := e.FindShell("", Server{}); !errors.Is(err, ErrNoClient) || !strings.Contains(err.Error(), "omarchy pkg add mariadb-clients") {
		t.Fatal(err)
	}
}

func TestShellInvocation(t *testing.T) {
	c := config.Connection{User: "app", Database: "shop", SSL: "required", Env: "production"}
	inv := Shell(Client{Path: "/usr/bin/mysql", Flavor: FlavorMySQL}, c, "127.0.0.1", 4000, `p"w\x`, []string{"--table"})
	want := []string{"--defaults-file=" + DefaultsPlaceholder, "--host=127.0.0.1", "--port=4000", "--user=app",
		"--ssl-mode=REQUIRED", "--init-command=SET SESSION TRANSACTION READ ONLY", "--table", "shop"}
	if !slices.Equal(inv.Args, want) {
		t.Fatalf("%q", inv.Args)
	}
	if inv.Defaults != "[client]\npassword=\"p\\\"w\\\\x\"\n" || slices.ContainsFunc(inv.Args, func(a string) bool { return strings.Contains(a, "p\"w") }) {
		t.Fatalf("password must only be in the defaults file: %q", inv.Defaults)
	}
	c.Env, c.SSL = "local", "preferred"
	inv = Shell(Client{Path: "/usr/bin/mariadb", Flavor: FlavorMariaDB}, c, "127.0.0.1", 4000, "pw", nil)
	if slices.Contains(inv.Args, "--init-command="+readOnlyInit) || !slices.Contains(inv.Args, "--skip-ssl-verify-server-cert") {
		t.Fatalf("%q", inv.Args)
	}
	inv = Shell(Client{Path: "/usr/bin/mycli", Flavor: FlavorMycli}, c, "127.0.0.1", 4000, "pw", nil)
	if !slices.Equal(inv.Args, []string{"-h", "127.0.0.1", "-P", "4000", "-u", "app", "shop"}) || inv.Defaults != "" || !slices.Equal(inv.Env, []string{"MYSQL_PWD=pw"}) {
		t.Fatalf("%q %q", inv.Args, inv.Env)
	}
}

func TestDumpInvocation(t *testing.T) {
	cl := Client{Path: "/usr/bin/mariadb-dump", Flavor: FlavorMariaDB}
	c := config.Connection{User: "root", Database: "shop", SSL: "disabled"}
	inv, err := Dump(cl, c, "127.0.0.1", 1, "pw", []string{"users", "orders"}, []string{"--no-data"})
	want := []string{"--defaults-file=" + DefaultsPlaceholder, "--host=127.0.0.1", "--port=1", "--user=root",
		"--skip-ssl", "--single-transaction", "--no-tablespaces", "--no-data", "shop", "users", "orders"}
	if err != nil || !slices.Equal(inv.Args, want) {
		t.Fatalf("%q %v", inv.Args, err)
	}
	c.Database = ""
	if inv, _ := Dump(cl, c, "h", 1, "pw", nil, nil); inv.Args[len(inv.Args)-1] != "--all-databases" {
		t.Fatalf("%q", inv.Args)
	}
	if _, err := Dump(cl, c, "h", 1, "pw", []string{"t"}, nil); err == nil {
		t.Fatal("tables without a database")
	}
}

func TestPostgresClients(t *testing.T) {
	e := env(map[string]string{"psql": "", "pg_dump": "", "mycli": ""})
	cl, err := e.FindShell("", Server{Postgres: true})
	if err != nil || cl.Flavor != FlavorPostgres || cl.Path != "/usr/bin/psql" {
		t.Fatalf("%+v %v", cl, err)
	}
	c := config.Connection{Engine: config.Postgres, User: "app", Database: "shop", SSL: "required", Env: "production"}
	inv := Shell(cl, c, "127.0.0.1", 5000, `p:w\x`, []string{"-X"})
	if !slices.Equal(inv.Args, []string{"-h", "127.0.0.1", "-p", "5000", "-U", "app", "-d", "shop", "-X"}) ||
		inv.DefaultsEnv != "PGPASSFILE" || inv.Defaults != "*:*:*:*:p\\:w\\\\x\n" ||
		!slices.Contains(inv.Env, "PGOPTIONS=-c default_transaction_read_only=on") || !slices.Contains(inv.Env, "PGSSLMODE=require") {
		t.Fatalf("%q %q %q", inv.Args, inv.Env, inv.Defaults)
	}
	d, _ := e.FindDump(Server{Postgres: true})
	inv, _ = Dump(d, c, "h", 1, "pw", []string{"users", "orders"}, []string{"--schema-only"})
	if !slices.Equal(inv.Args[8:], []string{"-t", "users", "-t", "orders", "--schema-only"}) || slices.Contains(inv.Env, "PGOPTIONS=-c default_transaction_read_only=on") {
		t.Fatalf("%q", inv.Args)
	}
	if _, err := env(nil).FindDump(Server{Postgres: true}); err == nil || !strings.Contains(err.Error(), "PostgreSQL") {
		t.Fatal(err)
	}
}

func TestRestoreInvocation(t *testing.T) {
	e := env(map[string]string{"psql": "", "pg_restore": "", "mariadb": "", "mycli": ""})
	pg := config.Connection{Engine: config.Postgres, User: "app", Database: "shop", Env: "production"}
	cl, _ := e.FindRestore(Server{Postgres: true}, false)
	inv := Restore(cl, pg, "h", 1, "pw", nil)
	if cl.Path != "/usr/bin/psql" || !slices.Contains(inv.Args, "ON_ERROR_STOP=1") || slices.Contains(inv.Env, "PGOPTIONS=-c default_transaction_read_only=on") {
		t.Fatalf("%q %q", inv.Args, inv.Env)
	}
	cl, _ = e.FindRestore(Server{Postgres: true}, true)
	if inv := Restore(cl, pg, "h", 1, "pw", []string{"--no-owner"}); cl.Path != "/usr/bin/pg_restore" || slices.Contains(inv.Args, "ON_ERROR_STOP=1") || !slices.Contains(inv.Args, "--exit-on-error") || inv.Args[len(inv.Args)-1] != "--no-owner" {
		t.Fatalf("%q", inv.Args)
	}
	cl, _ = e.FindRestore(Server{}, false)
	my := config.Connection{User: "root", Database: "app", Env: "production"}
	inv = Restore(cl, my, "h", 1, "pw", nil)
	if cl.Flavor != FlavorMariaDB || inv.Args[len(inv.Args)-1] != "app" || slices.ContainsFunc(inv.Args, func(a string) bool { return strings.Contains(a, "READ ONLY") }) {
		t.Fatalf("%q", inv.Args)
	}
}

func TestWithIncludes(t *testing.T) {
	got := WithIncludes(DefaultsFile("pw"), OptionFiles("/home/u"), func(f string) bool { return f != "/etc/mysql/my.cnf" })
	if got != "!include /etc/my.cnf\n!include /home/u/.my.cnf\n[client]\npassword=\"pw\"\n" {
		t.Fatalf("%q", got)
	}
}
