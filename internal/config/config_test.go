package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
