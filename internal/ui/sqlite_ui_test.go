package ui

import (
	"strings"
	"testing"

	"github.com/mattlibera/omasql/internal/config"
)

func sqliteConns() []config.Connection {
	return []config.Connection{{ID: "lite", Name: "Lite", Engine: config.SQLite, Path: "/data/app.sqlite", Password: "none", Env: "production"}}
}

func connectSQLite(t *testing.T) (*driver, *fakeBackend) {
	t.Helper()
	be := &fakeBackend{conns: sqliteConns()}
	d := newDriver(t, be)
	d.keys("space")
	if d.m.active == nil || d.m.active.ID != "lite" {
		t.Fatalf("not connected")
	}
	return d, be
}

func TestSQLiteConfirmTargetIsFileName(t *testing.T) {
	d, _ := connectSQLite(t)
	if got := d.m.confirmTarget(); got != "app.sqlite" {
		t.Errorf("confirm target %q", got)
	}
}

func TestSQLiteConnListAndRows(t *testing.T) {
	d, _ := connectSQLite(t)
	d.m.rebuildConnList()
	if !strings.Contains(d.m.connList.items[0].Right, "sqlite") {
		t.Errorf("glyph %q", d.m.connList.items[0].Right)
	}
	if humanRows(-1) != "" {
		t.Errorf("unknown row count shows %q", humanRows(-1))
	}
}

func TestSQLiteDumpArgs(t *testing.T) {
	d, _ := connectSQLite(t)
	m := d.m
	m.database = "main"
	for kind, want := range map[string]string{
		"dump-table": "dump lite users -o /tmp/x.sql --pause",
		"dump-db":    "dump lite -o /tmp/x.sql --pause",
		"restore":    "restore lite /tmp/x.sql --pause",
		"import":     "import lite users /tmp/x.sql -d main --pause",
	} {
		m.ex = exportState{kind: kind, table: "users"}
		if got := strings.Join(m.dumpArgs("/tmp/x.sql"), " "); got != want {
			t.Errorf("%s: %q", kind, got)
		}
	}
}

func TestSQLiteGridCommitWhileEditorWrites(t *testing.T) {
	be := &fakeBackend{conns: []config.Connection{{ID: "lite", Name: "Lite", Engine: config.SQLite, Path: "/data/app.sqlite", Password: "none", Env: "staging"}}}
	d := newDriver(t, be)
	d.keys("space")
	d.runSQL("UPDATE users SET name = 'x' WHERE id = 1")
	if !d.m.tx.Open {
		t.Fatal("no transaction")
	}
	d.keys("[", "[") // back to the Data tab
	if d.m.mainTab != mainData {
		t.Fatalf("tab %d", d.m.mainTab)
	}
	d.keys("l", "i", "ctrl+u")
	d.typeText("y")
	d.keys("enter", "c")
	if d.m.modal == modalCommit || !strings.Contains(d.m.flash, "write lock") {
		t.Errorf("modal %d flash %q", d.m.modal, d.m.flash)
	}
}
