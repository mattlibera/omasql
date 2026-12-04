package project

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattlibera/omasql/internal/config"
	"github.com/mattlibera/omasql/internal/docker"
)

func projectDir(t *testing.T, name, env string) string {
	dir := filepath.Join(t.TempDir(), name)
	os.MkdirAll(dir, 0o755)
	if env != "" {
		os.WriteFile(filepath.Join(dir, ".env"), []byte(env), 0o600)
	}
	return dir
}

func TestParseEnv(t *testing.T) {
	dir := projectDir(t, "p", "# c\nAPP_NAME=Shop\nexport DB_HOST=mysql # comment\nDB_PASSWORD='p#ss word'\nDB_DATABASE=\"${APP_NAME}_db\"\nEMPTY=\nA=omasql$nope\nB='q' # c\nC=\"x\\\"y\" # c\nD=${APP_NAME}$1\n")
	env, err := ParseEnv(filepath.Join(dir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if env["DB_HOST"] != "mysql" || env["DB_PASSWORD"] != "p#ss word" || env["DB_DATABASE"] != "Shop_db" || env["EMPTY"] != "" ||
		env["A"] != "omasql$nope" || env["B"] != "q" || env["C"] != `x"y` || env["D"] != "Shop$1" {
		t.Fatalf("%v", env)
	}
}

func TestDetectSail(t *testing.T) {
	dir := projectDir(t, "shop", "DB_CONNECTION=mysql\nDB_HOST=mysql\nDB_PORT=3306\nDB_DATABASE=laravel\nDB_USERNAME=sail\nDB_PASSWORD=password\n")
	cts := []docker.Container{
		{Name: "other-mysql-1", Labels: map[string]string{"com.docker.compose.project": "other", "com.docker.compose.service": "mysql", "com.docker.compose.project.working_dir": "/elsewhere"}},
		{Name: "shop-mysql-1", Labels: map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": "mysql", "com.docker.compose.project.working_dir": dir}},
	}
	c, err := Detect(dir, cts)
	if err != nil {
		t.Fatal(err)
	}
	if c.Transport != config.Docker || c.Docker.ComposeProject != "shop" || c.Docker.Service != "mysql" ||
		c.User != "sail" || c.Secret != "password" || c.Database != "laravel" || !c.Ephemeral || c.Name != "shop (.env)" {
		t.Fatalf("%+v %+v", c, c.Docker)
	}
}

func TestDetectLocalAndURL(t *testing.T) {
	c, err := Detect(projectDir(t, "a", "DB_HOST=127.0.0.1\nDB_PORT=33306\nDB_USERNAME=root\n"), nil)
	if err != nil || c.Transport != config.TCP || c.Port != 33306 || c.Host != "127.0.0.1" {
		t.Fatalf("local: %+v %v", c, err)
	}
	c, err = Detect(projectDir(t, "b", "DB_CONNECTION=mysql\nDB_URL=mysql://u:p%40ss@127.0.0.1:4000/app\n"), nil)
	if err != nil || c.User != "u" || c.Secret != "p@ss" || c.Port != 4000 || c.Database != "app" {
		t.Fatalf("url: %+v %v", c, err)
	}
	c, err = Detect(projectDir(t, "s", "DB_SOCKET=/run/mysqld/mysqld.sock\nDB_USERNAME=me\n"), nil)
	if err != nil || c.Transport != config.Socket || c.Socket != "/run/mysqld/mysqld.sock" {
		t.Fatalf("socket: %+v %v", c, err)
	}
	// unknown service host with no container: plain tcp to that host
	c, _ = Detect(projectDir(t, "r", "DB_HOST=db.internal\n"), nil)
	if c.Transport != config.TCP || c.Host != "db.internal" {
		t.Fatalf("remote: %+v", c)
	}
}

func TestDetectErrors(t *testing.T) {
	if _, err := Detect(projectDir(t, "none", ""), nil); !errors.Is(err, ErrNoEnv) {
		t.Fatal(err)
	}
	if _, err := Detect(projectDir(t, "sq", "DB_CONNECTION=sqlsrv\n"), nil); err == nil || !strings.Contains(err.Error(), "sqlsrv") {
		t.Fatal(err)
	}
}

func TestDetectPostgres(t *testing.T) {
	dir := projectDir(t, "shop", "DB_CONNECTION=pgsql\nDB_HOST=pgsql\nDB_DATABASE=laravel\nDB_USERNAME=sail\nDB_PASSWORD=password\n")
	cts := []docker.Container{{Name: "shop-pgsql-1", Labels: map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": "pgsql", "com.docker.compose.project.working_dir": dir}}}
	c, err := Detect(dir, cts)
	if err != nil || !c.IsPostgres() || c.Port != 5432 || c.Transport != config.Docker || c.Docker.Service != "pgsql" {
		t.Fatalf("%+v %v", c, err)
	}
	c, _ = Detect(projectDir(t, "u", "DATABASE_URL=postgresql://app:pw@127.0.0.1/shop\n"), nil)
	if !c.IsPostgres() || c.Port != 5432 || c.Database != "shop" {
		t.Fatalf("%+v", c)
	}
}

func TestDetectSQLite(t *testing.T) {
	dir := projectDir(t, "lara", "DB_CONNECTION=sqlite\n")
	c, err := Detect(dir, nil)
	if err != nil || !c.IsSQLite() || c.Path != filepath.Join(dir, "database", "database.sqlite") || c.Password != "none" || c.Validate() != nil {
		t.Fatalf("default path: %+v %v", c, err)
	}
	dir = projectDir(t, "lara2", "DB_CONNECTION=sqlite\nDB_DATABASE=storage/app.db\nDB_HOST=127.0.0.1\n")
	if c, _ := Detect(dir, nil); c.Path != filepath.Join(dir, "storage", "app.db") || c.Host != "" {
		t.Errorf("relative path: %+v", c)
	}
	dir = projectDir(t, "lara3", "DB_CONNECTION=sqlite\nDB_DATABASE=/srv/app.db\n")
	if c, _ := Detect(dir, nil); c.Path != "/srv/app.db" {
		t.Errorf("absolute path: %+v", c)
	}
}

func TestDetectSQLiteURLRelative(t *testing.T) {
	dir := projectDir(t, "lara4", "DB_URL=sqlite:database/x.sqlite\n")
	if c, err := Detect(dir, nil); err != nil || c.Path != filepath.Join(dir, "database", "x.sqlite") {
		t.Errorf("%+v %v", c, err)
	}
}
