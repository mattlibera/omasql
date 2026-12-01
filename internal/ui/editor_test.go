package ui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"omasql/internal/theme"
)

func edKeys(e *vimEditor, keys ...string) {
	for _, k := range keys {
		e.handleKey(key(k))
	}
}

func typeText(e *vimEditor, s string) {
	for _, r := range s {
		if r == '\n' {
			e.handleKey(key("enter"))
			continue
		}
		if r == ' ' {
			e.handleKey(key("space"))
			continue
		}
		e.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func TestEditorInsertAndMotions(t *testing.T) {
	e := newEditor("")
	edKeys(&e, "i")
	typeText(&e, "select id,\n  name from users")
	edKeys(&e, "esc")
	if e.Text() != "select id,\n  name from users" {
		t.Fatalf("%q", e.Text())
	}
	if e.row != 1 || e.col != 16 {
		t.Fatalf("cursor after esc: %d,%d", e.row, e.col)
	}
	edKeys(&e, "0")
	if e.col != 0 {
		t.Fatal("0")
	}
	edKeys(&e, "w")
	if e.col != 2 {
		t.Fatalf("w from col 0 over indent: %d", e.col)
	}
	edKeys(&e, "w", "w")
	if string(e.line()[e.col:e.col+5]) != "users" {
		t.Fatalf("w w: %d", e.col)
	}
	edKeys(&e, "b")
	if string(e.line()[e.col:e.col+4]) != "from" {
		t.Fatalf("b: %d", e.col)
	}
	edKeys(&e, "g", "g")
	if e.row != 0 || e.col != 0 {
		t.Fatal("gg")
	}
	edKeys(&e, "$")
	if e.col != 9 {
		t.Fatalf("$ = %d", e.col)
	}
}

func TestEditorOperatorsAndUndo(t *testing.T) {
	e := newEditor("one\ntwo\nthree")
	edKeys(&e, "j", "d", "d")
	if e.Text() != "one\nthree" {
		t.Fatalf("dd: %q", e.Text())
	}
	edKeys(&e, "p")
	if e.Text() != "one\nthree\ntwo" {
		t.Fatalf("p: %q", e.Text())
	}
	edKeys(&e, "u", "u")
	if e.Text() != "one\ntwo\nthree" {
		t.Fatalf("uu: %q", e.Text())
	}
	edKeys(&e, "ctrl+r")
	if e.Text() != "one\nthree" {
		t.Fatalf("redo: %q", e.Text())
	}
	e = newEditor("select foo from t")
	edKeys(&e, "w", "c", "w")
	typeText(&e, "bar")
	edKeys(&e, "esc")
	if e.Text() != "select bar from t" {
		t.Fatalf("cw: %q", e.Text())
	}
	edKeys(&e, "0", "d", "w")
	if e.Text() != "bar from t" {
		t.Fatalf("dw: %q", e.Text())
	}
	edKeys(&e, "o")
	typeText(&e, "limit 1")
	edKeys(&e, "esc", "k", "J")
	if e.Text() != "bar from t limit 1" {
		t.Fatalf("o + J: %q", e.Text())
	}
}

func TestEditorAutoindentAndOffset(t *testing.T) {
	e := newEditor("select 1;\n  select 2")
	edKeys(&e, "j", "A", "enter")
	typeText(&e, "x")
	if e.Text() != "select 1;\n  select 2\n  x" {
		t.Fatalf("%q", e.Text())
	}
	edKeys(&e, "esc", "g", "g", "j")
	if e.Offset() != len("select 1;\n")+e.col {
		t.Fatal("offset")
	}
}

func TestEditorNonEditorKeysFallThrough(t *testing.T) {
	e := newEditor("x")
	for _, k := range []string{"enter", "esc", "tab", "?", "E", "["} {
		if e.handleKey(key(k)) {
			t.Errorf("%s should not be consumed in normal mode", k)
		}
	}
}

func TestHighlightWidth(t *testing.T) {
	st := theme.NewStyles(theme.ANSI())
	got := highlightLine(st, []rune("select '山田' -- note"), 0, 30, 3, false)
	if w := ansi.StringWidth(got); w != 30 {
		t.Fatalf("width %d", w)
	}
}
