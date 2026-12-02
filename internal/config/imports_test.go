package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseMyCnf(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".my.cnf")
	os.WriteFile(p, []byte(`# mine
[mysql]
database = app
[client]
user=me
password="p#ss \"x\""
host = 127.0.0.1   # local
port=3307
ssl_mode=REQUIRED
!includedir /etc/mysql/conf.d
[clientprod]
host=db.prod.internal
user=ro
password
[mysqldump]
quick
[client-server]
user=nope
`), 0o600)
	cs, err := ParseMyCnf(p)
	if err != nil || len(cs) != 2 {
		t.Fatalf("%+v %v", cs, err)
	}
	c := cs[0]
	if c.ID != "mycnf" || c.User != "me" || c.Secret != `p#ss "x"` || c.Password != "inline" || c.SavePassword != "keyring" ||
		c.Host != "127.0.0.1" || c.Port != 3307 || c.Database != "app" || c.SSL != "required" || c.Transport != TCP || !c.Ephemeral {
		t.Fatalf("client: %+v", c)
	}
	c = cs[1]
	if c.ID != "mycnf-prod" || c.Host != "db.prod.internal" || c.User != "ro" || c.Password != "prompt" || c.Database != "app" || c.Port != 3307 {
		t.Fatalf("prod: %+v", c)
	}
	if cs, _ := ParseMyCnf(filepath.Join(t.TempDir(), "none")); cs != nil {
		t.Fatal("missing file")
	}
}

func TestMyCnfLocalhostIsSocket(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".my.cnf")
	os.WriteFile(p, []byte("[client]\nuser=root\nhost=localhost\nsocket=/run/mysqld/mysqld.sock\n"), 0o600)
	cs, _ := ParseMyCnf(p)
	if len(cs) != 1 || cs[0].Transport != Socket || cs[0].Socket != "/run/mysqld/mysqld.sock" {
		t.Fatalf("%+v", cs)
	}
	os.WriteFile(p, []byte("[client]\nuser=root\nhost=localhost\nprotocol=TCP\n"), 0o600)
	cs, _ = ParseMyCnf(p)
	if cs[0].Transport != TCP || cs[0].Host != "localhost" {
		t.Fatalf("%+v", cs[0])
	}
}

func TestParseURL(t *testing.T) {
	c, err := ParseURL("mysql://app:s%40cret@db.example.com:3307/shop?ssl=required")
	if err != nil || c.User != "app" || c.Secret != "s@cret" || c.Password != "inline" || c.Host != "db.example.com" ||
		c.Port != 3307 || c.Database != "shop" || c.SSL != "required" || c.ID != "url:app@db.example.com:3307/shop" || c.Name != "app@db.example.com:3307/shop" {
		t.Fatalf("%+v %v", c, err)
	}
	c, _ = ParseURL("mariadb://localhost")
	if c.User != "root" || c.Port != 3306 || c.Password != "prompt" {
		t.Fatalf("%+v", c)
	}
	c, _ = ParseURL("mysql://me@/app?socket=/tmp/mysql.sock")
	if c.Transport != Socket || c.Socket != "/tmp/mysql.sock" {
		t.Fatalf("%+v", c)
	}
	if _, err := ParseURL("oracle://x"); err == nil {
		t.Fatal("oracle should be rejected")
	}
	if _, err := ParseURL("mysql://h/?ssl=maybe"); err == nil {
		t.Fatal("bad ssl")
	}
}

func TestParsePostgresURL(t *testing.T) {
	c, err := ParseURL("postgres://app:pw@db:6543/shop?sslmode=require")
	if err != nil || !c.IsPostgres() || c.Port != 6543 || c.SSL != "required" || c.User != "app" {
		t.Fatalf("%+v %v", c, err)
	}
	c, _ = ParseURL("postgresql://localhost")
	if c.Port != 5432 || c.User != "postgres" {
		t.Fatalf("%+v", c)
	}
}
