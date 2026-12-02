package tunnel

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"omasql/internal/config"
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
	cl, err := e.FindShell("", false)
	if err != nil || cl.Path != "/usr/bin/mysql" || cl.Flavor != FlavorMariaDB {
		t.Fatalf("%+v %v", cl, err)
	}
	d, _ := e.FindDump(true)
	if d.Path != "/usr/bin/mysqldump" || d.Flavor != FlavorMySQL {
		t.Fatalf("%+v", d)
	}
	e = env(map[string]string{"mycli": "", "mariadb": ""})
	if cl, _ := e.FindShell("", true); cl.Flavor != FlavorMycli {
		t.Fatal("mycli first")
	}
	if cl, _ := e.FindShell("mariadb", true); cl.Flavor != FlavorMariaDB {
		t.Fatal("prefer wins")
	}
	e = env(nil)
	e.HasOmarchy = true
	if _, err := e.FindShell("", false); !errors.Is(err, ErrNoClient) || !strings.Contains(err.Error(), "omarchy pkg add mariadb-clients") {
		t.Fatal(err)
	}
}

func TestShellInvocation(t *testing.T) {
	c := config.Connection{User: "app", Database: "shop", SSL: "required", Env: "production"}
	inv := Shell(Client{Path: "/usr/bin/mysql", Flavor: FlavorMySQL}, c, "127.0.0.1", 4000, `p"w\x`, []string{"--table"})
	want := []string{"--defaults-extra-file=" + DefaultsPlaceholder, "--host=127.0.0.1", "--port=4000", "--user=app",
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
	want := []string{"--defaults-extra-file=" + DefaultsPlaceholder, "--host=127.0.0.1", "--port=1", "--user=root",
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
