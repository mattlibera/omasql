package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func load(t *testing.T, body string) ([]Connection, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return LoadConnections(p)
}

func TestLoadAppliesDefaults(t *testing.T) {
	cs, err := load(t, "[[connection]]\nid='a'\nname='A'\nuser='root'\n")
	if err != nil {
		t.Fatal(err)
	}
	c := cs[0]
	if c.Port != 3306 || c.SSL != "preferred" || c.Env != "local" || c.Transport != TCP || c.Password != "prompt" || c.Host != "127.0.0.1" {
		t.Fatalf("defaults not applied: %+v", c)
	}
}

func TestReadOnlyDefaults(t *testing.T) {
	f := false
	if !(Connection{Env: "production"}).IsReadOnly() {
		t.Error("production should default to read-only")
	}
	if (Connection{Env: "production", ReadOnly: &f}).IsReadOnly() {
		t.Error("explicit readonly=false should win")
	}
	if (Connection{Env: "local"}).IsReadOnly() {
		t.Error("local should default to writable")
	}
}

func TestValidate(t *testing.T) {
	cases := map[string]string{
		"missing id":     "[[connection]]\nname='x'\n",
		"dup":            "[[connection]]\nid='a'\n[[connection]]\nid='a'\n",
		"docker no opts": "[[connection]]\nid='a'\ntransport='docker'\n",
		"ssh no host":    "[[connection]]\nid='a'\ntransport='ssh'\n",
		"bad ssl":        "[[connection]]\nid='a'\nssl='maybe'\n",
		"literal pw":     "[[connection]]\nid='a'\npassword='hunter2'\n",
		"empty cmd":      "[[connection]]\nid='a'\npassword='cmd: '\n",
	}
	for name, body := range cases {
		if _, err := load(t, body); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	_, err := load(t, "[[connection]]\nid='a'\n[[connection]]\nid='a'\n")
	if err == nil || !strings.Contains(err.Error(), `"a"`) {
		t.Errorf("duplicate error should name the id: %v", err)
	}
}

func TestLoadMissingFile(t *testing.T) {
	cs, err := LoadConnections(filepath.Join(t.TempDir(), "nope.toml"))
	if err != nil || len(cs) != 0 {
		t.Fatalf("got %v %v", cs, err)
	}
}

func TestExampleFileIsValid(t *testing.T) {
	// The example is fully commented; uncommented it must still load.
	var b strings.Builder
	for _, l := range strings.Split(ExampleFile, "\n") {
		if strings.HasPrefix(l, "# ") && (strings.Contains(l, "=") || strings.HasPrefix(l, "# [")) && !strings.HasPrefix(l, "# password = \"keyring\" |") {
			b.WriteString(strings.TrimPrefix(l, "# ") + "\n")
		}
	}
	cs, err := load(t, b.String())
	if err != nil || len(cs) != 3 {
		t.Fatalf("example: %d conns, %v\n%s", len(cs), err, b.String())
	}
}

func TestDirHonoursXDG(t *testing.T) {
	d := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", d)
	if Dir() != filepath.Join(d, "omasql") {
		t.Fatal(Dir())
	}
}

func TestAppendConnection(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.toml")
	os.WriteFile(p, []byte("# my notes\n[[connection]]\nid='a'\n"), 0o600)
	c := Connection{ID: "shop-db", Name: `shop "db"`, Group: "Docker", Transport: Docker, User: "root", Database: "app",
		Docker: &DockerOpts{ComposeProject: "shop", Service: "db"}}
	if err := AppendConnection(p, c, "cmd:docker exec shop-db-1 printenv MYSQL_ROOT_PASSWORD"); err != nil {
		t.Fatal(err)
	}
	cs, err := LoadConnections(p)
	if err != nil || len(cs) != 2 {
		t.Fatalf("%v %v", cs, err)
	}
	got := cs[1]
	if got.Name != `shop "db"` || got.Docker.Service != "db" || !strings.HasPrefix(got.Password, "cmd:docker exec") {
		t.Fatalf("%+v", got)
	}
	b, _ := os.ReadFile(p)
	if !strings.HasPrefix(string(b), "# my notes") {
		t.Fatal("existing content must be kept")
	}
	if err := AppendConnection(p, c, "prompt"); err == nil {
		t.Fatal("duplicate id should be refused")
	}
}

func TestLoadSettings(t *testing.T) {
	dir := t.TempDir()
	s, err := LoadSettings(filepath.Join(dir, "missing.toml"))
	if err != nil || s.NotifyAfter != 10*time.Second {
		t.Fatal(s, err)
	}
	p := filepath.Join(dir, "config.toml")
	os.WriteFile(p, []byte("[keybinding.universal]\nquit = 'Q'\n[notify]\nafter_seconds = 2.5\n"), 0o600)
	if s, err = LoadSettings(p); err != nil || s.NotifyAfter != 2500*time.Millisecond {
		t.Fatal(s, err)
	}
	os.WriteFile(p, []byte("[notify]\nafter_seconds = 0\n[ui]\nmouse = false\n"), 0o600)
	if s, _ = LoadSettings(p); s.NotifyAfter != 0 || s.Mouse {
		t.Fatal(s)
	}
	os.WriteFile(p, []byte("[notify]\nafter_seconds = -1\n"), 0o600)
	if _, err = LoadSettings(p); err == nil {
		t.Fatal("negative should error")
	}
}

func TestPostgresEngine(t *testing.T) {
	cs, err := load(t, "[[connection]]\nid='pg'\nengine='postgres'\n")
	if err != nil || !cs[0].IsPostgres() || cs[0].Port != 5432 {
		t.Fatalf("%+v %v", cs, err)
	}
	if _, err := load(t, "[[connection]]\nid='x'\nengine='oracle'\n"); err == nil {
		t.Fatal("unknown engine")
	}
	p := filepath.Join(t.TempDir(), "c.toml")
	AppendConnection(p, Connection{ID: "pg", Engine: Postgres, Transport: TCP, Host: "h", Port: 5432, User: "u"}, "prompt")
	cs, _ = LoadConnections(p)
	if !cs[0].IsPostgres() {
		t.Fatal("engine not saved")
	}
}

func TestUsesManualCommit(t *testing.T) {
	off := false
	for _, tc := range []struct {
		c    Connection
		want bool
	}{
		{Connection{Env: "local"}, false},
		{Connection{Env: "staging"}, true},
		{Connection{Env: "production"}, true},
		{Connection{Env: "production", ManualCommit: &off}, false},
	} {
		if got := tc.c.UsesManualCommit(); got != tc.want {
			t.Errorf("%+v: UsesManualCommit = %v, want %v", tc.c, got, tc.want)
		}
	}
}
