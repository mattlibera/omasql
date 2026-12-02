package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/mattlibera/omasql/internal/db"
)

func TestRegressColonMultiBypass(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space", ":") // prod
	d.typeText("select 1; drop table users")
	d.keys("enter")
	if d.m.modal == modalConfirmSQL || len(be.sess.ran) == 0 {
		return // confirmed first, or refused outright
	}
	t.Errorf("no confirmation; ran %q", be.sess.ran)
}

func TestRegressVisualExplainBypass(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space", "3", "n")
	d.typeText("select 1;")
	d.keys("enter")
	d.typeText("drop table users")
	d.keys("esc", "g", "g", "V", "j", "ctrl+e")
	if d.m.modal == modalConfirmSQL || len(be.sess.ran) == 0 {
		return // confirmed first, or refused outright
	}
	t.Errorf("no confirmation; ran %q", be.sess.ran)
}

func TestRegressExportRerunsWrite(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space", "3", "n")
	sql := "WITH s AS (SELECT g FROM generate_series(1,2000) g) INSERT INTO t SELECT g FROM s RETURNING *"
	d.m.q.results = []db.Result{{SQL: sql, HasRows: true, Columns: []string{"g"}, Rows: [][]db.Value{{{Raw: []byte("1")}}}, Truncated: true}}
	d.m.showResult(0)
	d.m.q.focusResults = true
	m, _ := d.m.startExportPath("csv")
	if m.ex.query == sql {
		t.Errorf("export would re-run the INSERT: %q", m.ex.query)
	}
}

func TestRegressVisualLineChangeWholeBuffer(t *testing.T) {
	e := newEditor("a\nb")
	for _, k := range []string{"V", "j", "c"} {
		e.handleKey(key(k))
	}
	if len(e.lines) != 1 {
		t.Errorf("Vc on whole buffer leaves %d lines: %q", len(e.lines), e.Text())
	}
}

func TestRegressPasteInVisualThenEnterRuns(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space", "3", "n")
	d.typeText("update t set a=1 where id=1")
	d.keys("esc", "0", "v", "e") // select "update"
	d.send(tea.PasteMsg{Content: "x"})
	d.keys("enter") // user expects a newline in insert mode
	if len(be.sess.ran) > 0 {
		t.Errorf("enter after paste ran %q; text=%q insert=%v visual=%d", be.sess.ran, d.m.q.ed.Text(), d.m.q.ed.insert, d.m.q.ed.visual)
	}
}

func TestRegressPasteWithPendingOperator(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space", "3", "n")
	d.typeText("select a from t")
	d.keys("esc", "0", "d") // pending d
	d.send(tea.PasteMsg{Content: "x "})
	d.keys("esc", "w")
	if d.m.q.ed.pending != "" || !strings.Contains(d.m.q.ed.Text(), "select") {
		t.Errorf("operator survived the paste: %q pending=%q", d.m.q.ed.Text(), d.m.q.ed.pending)
	}
}

func TestRegressExportCancelLostByDumpMenu(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space", "space") // prod, open users in data view
	cancelled := false
	d.m.exCancel = func() { cancelled = true } // an export is running
	d.keys("x", "T", "esc")                    // look at dump, back out
	_, cmd := d.m.Update(key("ctrl+c"))
	quit := false
	if cmd != nil {
		_, quit = cmd().(tea.QuitMsg)
	}
	if !cancelled {
		t.Errorf("ctrl+c did not cancel the running export; quit=%v", quit)
	}
}
