package keymap

import (
	"strings"
	"testing"
)

func TestMatchContextBeforeUniversal(t *testing.T) {
	k := Defaults()
	if a, _ := k.Match(Grid, "l"); a != "right" {
		t.Errorf("grid l = %s", a)
	}
	if a, _ := k.Match(Tables, "l"); a != "next_panel" {
		t.Errorf("tables l = %s", a)
	}
	if a, _ := k.Match(Grid, "L"); a != "scroll_right" {
		t.Errorf("grid L = %s", a)
	}
}

func TestMergeOverride(t *testing.T) {
	k := Defaults()
	if err := k.Merge(map[string]map[string]string{"universal": {"quit": "ctrl+q"}}); err != nil {
		t.Fatal(err)
	}
	if a, _ := k.Match(Universal, "ctrl+q"); a != "quit" {
		t.Error("override not applied")
	}
	if _, ok := k.Match(Universal, "q"); ok {
		t.Error("old key still bound")
	}
}

func TestMergeUnknownActionErrors(t *testing.T) {
	err := Defaults().Merge(map[string]map[string]string{"grid": {"teleport": "t"}})
	if err == nil || !strings.Contains(err.Error(), "grid.teleport") {
		t.Fatal(err)
	}
}

func TestLoadFileMissingIsDefaults(t *testing.T) {
	k, err := LoadFile(t.TempDir() + "/nope.toml")
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := k.Match(Universal, "q"); a != "quit" {
		t.Fatal("not defaults")
	}
}
