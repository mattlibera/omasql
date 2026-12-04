package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSQLiteConnection(t *testing.T) {
	home, _ := os.UserHomeDir()
	cs, err := load(t, "[[connection]]\nid='app'\nengine='sqlite'\npath='~/apps/db.sqlite'\nenv='staging'\n")
	if err != nil {
		t.Fatal(err)
	}
	c := cs[0]
	if !c.IsSQLite() || c.Path != filepath.Join(home, "apps/db.sqlite") || c.Password != "none" || c.Transport != "" || !c.UsesManualCommit() {
		t.Fatalf("%+v", c)
	}
	for _, body := range []string{
		"[[connection]]\nid='a'\nengine='sqlite'\n",                                // no path
		"[[connection]]\nid='a'\nengine='sqlite'\npath='/x.db'\ntransport='tcp'\n", // a transport
		"[[connection]]\nid='a'\nengine='sqlite'\npath='/x.db'\nhost='h'\n",        // a host
		"[[connection]]\nid='a'\nengine='sqlite'\npath='/x.db'\npassword='keyring'\n",
	} {
		if _, err := load(t, body); err == nil {
			t.Errorf("accepted:\n%s", body)
		}
	}
}

func TestAppendSQLiteConnection(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.toml")
	c := Connection{ID: "f", Name: "F", Engine: SQLite, Path: "/data/app.sqlite", Env: "production"}
	if err := AppendConnection(p, c, "none"); err != nil {
		t.Fatal(err)
	}
	cs, err := LoadConnections(p)
	if err != nil {
		b, _ := os.ReadFile(p)
		t.Fatalf("%v\n%s", err, b)
	}
	if got := cs[0]; !got.IsSQLite() || got.Path != c.Path || got.Env != "production" {
		t.Errorf("%+v", got)
	}
	b, _ := os.ReadFile(p)
	if strings.Contains(string(b), "host") || strings.Contains(string(b), "user") || strings.Contains(string(b), "transport") {
		t.Errorf("server fields written for a file:\n%s", b)
	}
}

func TestSQLiteFileAndURL(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "app.db")
	os.WriteFile(db, append([]byte("SQLite format 3\x00"), make([]byte, 84)...), 0o600)
	empty := filepath.Join(dir, "new.sqlite")
	os.WriteFile(empty, nil, 0o600)
	text := filepath.Join(dir, "notes.db")
	os.WriteFile(text, []byte("hello"), 0o600)

	for _, p := range []string{db, empty} {
		if !IsSQLiteFile(p) {
			t.Errorf("%s not recognised", p)
		}
		c, err := SQLiteFile(p)
		if err != nil || c.Path != p || !c.IsSQLite() || !c.Ephemeral || c.ID != "file:"+p || c.Validate() != nil {
			t.Errorf("%s: %+v %v", p, c, err)
		}
	}
	if IsSQLiteFile(text) || IsSQLiteFile(dir) || IsSQLiteFile(filepath.Join(dir, "missing.db")) {
		t.Error("non-SQLite path recognised")
	}
	c, err := ParseURL("sqlite://" + db)
	if err != nil || c.Path != db || !c.IsSQLite() {
		t.Errorf("url: %+v %v", c, err)
	}
}
