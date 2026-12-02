package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setup(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

func TestHistoryNewestFirstAndDedup(t *testing.T) {
	setup(t)
	for _, q := range []string{"select 1", "select 2", "select 2", "select 3"} {
		if err := AppendHistory("c/../x", HistoryEntry{SQL: q}); err != nil {
			t.Fatal(err)
		}
	}
	h, err := History("c/../x", 10)
	if err != nil || len(h) != 3 || h[0].SQL != "select 3" || h[2].SQL != "select 1" {
		t.Fatalf("%v %v", h, err)
	}
	// path traversal in the connection id stays inside the history dir
	ents, _ := os.ReadDir(filepath.Join(dataDir(), "history"))
	if len(ents) != 1 || strings.Contains(ents[0].Name(), "/") {
		t.Fatal(ents)
	}
}

func TestHistorySkipsMalformed(t *testing.T) {
	setup(t)
	AppendHistory("c", HistoryEntry{SQL: "select 1"})
	f, _ := os.OpenFile(historyPath("c"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("{not json\n")
	f.Close()
	AppendHistory("c", HistoryEntry{SQL: "select 2"})
	if h, _ := History("c", 10); len(h) != 2 {
		t.Fatal(h)
	}
}

func TestSavedQueries(t *testing.T) {
	setup(t)
	p, err := SaveQuery("c", "daily revenue", "select 1")
	if err != nil {
		t.Fatal(err)
	}
	SaveQuery("c", "Alpha.sql", "select 2")
	qs, _ := Queries("c")
	if len(qs) != 2 || qs[0].Name != "Alpha" || qs[1].Name != "daily_revenue" {
		t.Fatal(qs)
	}
	b, _ := os.ReadFile(p)
	if string(b) != "select 1\n" {
		t.Fatal(string(b))
	}
	DeleteQuery(p)
	if qs, _ := Queries("c"); len(qs) != 1 {
		t.Fatal(qs)
	}
}

func TestHistoryHugeEntry(t *testing.T) {
	setup(t)
	AppendHistory("c", HistoryEntry{SQL: "select 1"})
	// A 5 MB line written by an older version (or by hand) doesn't hide
	// what follows it; new entries are capped.
	f, _ := os.OpenFile(historyPath("c"), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"sql":"` + strings.Repeat("x", 5<<20) + "\"}\n")
	f.Close()
	AppendHistory("c", HistoryEntry{SQL: "select 2"})
	AppendHistory("c", HistoryEntry{SQL: strings.Repeat("y", 1<<20)})
	h, err := History("c", 10)
	if err != nil || len(h) != 4 || h[1].SQL != "select 2" || len(h[0].SQL) > maxHistorySQL+100 {
		t.Fatalf("%d entries, err %v", len(h), err)
	}
}
