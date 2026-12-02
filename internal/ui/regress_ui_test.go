package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/mattlibera/omasql/internal/db"
)

// hold sends a message and returns its command without running it.
func (d *driver) hold(msg tea.Msg) tea.Cmd {
	m, cmd := d.m.Update(msg)
	d.m = m.(Model)
	return cmd
}

func (d *driver) holdKey(k string) tea.Cmd { return d.hold(key(k)) }

// R1: pressing c,y again while a commit is in flight applies the same statements twice.
func TestRegressDoubleCommit(t *testing.T) {
	d, be := openUsersLocal(t)
	d.keys("o") // new row
	d.keys("c")
	c1 := d.holdKey("y") // commit #1 in flight
	d.keys("c")
	if d.m.modal != modalCommit {
		t.Logf("second c did not open commit modal: modal=%d flash=%q", d.m.modal, d.m.flash)
	}
	c2 := d.holdKey("y")
	d.run(c1)
	d.run(c2)
	if len(be.sess.applied) > 1 {
		t.Fatalf("applied %d statements, INSERT duplicated: %v", len(be.sess.applied), be.sess.applied)
	}
}

// R2: cell editor open across a commit reload stages the edit on a different row.
func TestRegressEditAcrossReload(t *testing.T) {
	d, _ := openUsersLocal(t)
	// Editing is refused while a commit is in flight…
	d.keys("d", "d", "c")
	c1 := d.holdKey("y")
	d.keys("j", "j", "l", "i")
	if d.m.modal == modalCellEdit || !strings.Contains(d.m.flash, "a commit is running") {
		t.Fatalf("edit allowed during commit: modal=%d flash=%q", d.m.modal, d.m.flash)
	}
	d.run(c1)
	// …and an edit open when the rows reload stages nothing (row indexes moved).
	d.keys("j", "l", "i")
	if d.m.modal != modalCellEdit {
		t.Fatalf("edit modal not open, flash=%q", d.m.flash)
	}
	d.clearInput()
	d.typeText("X")
	p := db.Page{Keyset: true}
	for id := 2; id <= 201; id++ {
		p.Rows = append(p.Rows, []db.Value{{Raw: []byte(itoa(id))}, {Raw: []byte("user " + itoa(id))}})
	}
	d.send(pageMsg{seq: d.m.grid.seq, kind: pageReload, req: d.m.grid.lastReq, page: p})
	d.keys("enter")
	if n := d.m.grid.pending(); n != 0 {
		t.Fatalf("staged %d changes on a reloaded grid", n)
	}
}

func itoa(i int) string { return strings.TrimSpace(strings.Repeat(" ", 0) + fmtInt(i)) }
func fmtInt(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for i > 0 {
		s = string(rune('0'+i%10)) + s
		i /= 10
	}
	return s
}

// R3: readOnlyMsg arriving after a connection switch hijacks the new connection.
func TestRegressReadOnlyAfterSwitch(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space") // prod
	prod := d.m.sess
	d.keys("W")
	d.typeText("app")
	ro := d.holdKey("enter")  // SetReadOnly(prod,false) in flight
	d.keys("1", "k", "space") // connecting elsewhere is refused meanwhile
	if d.m.active.ID != "prod" || !strings.Contains(d.m.flash, "switching read-only") {
		t.Fatalf("switched to %s during the toggle (flash %q)", d.m.active.ID, d.m.flash)
	}
	// A successor for a session that is no longer current is dropped.
	msg := ro().(readOnlyMsg)
	msg.from = nil
	d.send(msg)
	if d.m.sess != prod || d.m.switchingRO {
		t.Fatalf("stale read-only result installed")
	}
}

// R4: W twice while the first switch is in flight leaves badge wrong.
func TestRegressDoubleW(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space") // prod
	d.keys("W")
	d.typeText("app")
	r1 := d.holdKey("enter")
	d.keys("W")
	d.typeText("app")
	r2 := d.holdKey("enter")
	d.run(r1)
	d.run(r2)
	hdr := strings.SplitN(d.view(), "\n", 2)[0]
	t.Logf("header: %s ro=%v override=%v", hdr, d.m.active.IsReadOnly(), d.m.roOverride)
	if !d.m.active.IsReadOnly() && !strings.Contains(hdr, "WRITES ON") {
		t.Fatalf("writes enabled on production but badge doesn't say so: %s", hdr)
	}
}

// R5: stale tablesMsg from previous connection.
func TestRegressStaleTables(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	m, cmd := d.m.Update(key("space")) // local: resolve pw
	d.m = m.(Model)
	pw := cmd()
	m, cmd = d.m.Update(pw)
	d.m = m.(Model)
	conn := cmd()
	m, cmd = d.m.Update(conn) // connected local; cmd = loadTables(local)+lists
	d.m = m.(Model)
	stale := cmd
	localSess := be.sess
	_ = localSess
	d.keys("1", "j", "space") // connect prod fully
	prod := be.sess
	prod.used = ""
	d.run(stale)
	if prod.used != "" {
		t.Logf("prod session got Use(%q) from local's tablesMsg", prod.used)
	}
}

// R6: tiny terminal + help modal panics.
func TestRegressTinyHelp(t *testing.T) {
	d, _ := openUsersLocal(t)
	d.send(tea.WindowSizeMsg{Width: 60, Height: 5})
	d.keys("?")
	_ = d.view()
}

// R7: duplicating a row with staged edits copies the original values.
func TestRegressDupEdited(t *testing.T) {
	d, _ := openUsersLocal(t)
	d.keys("l", "i")
	d.clearInput()
	d.typeText("Ada")
	d.keys("enter")
	d.keys("O")
	n := len(d.m.grid.rows) - 1
	t.Logf("dup row name: %q, newRow=%v", d.m.grid.cell(n, 1).Raw, d.m.grid.newRow[n])
	if d.m.grid.newRow[n] && string(d.m.grid.cell(n, 1).Raw) != "Ada" {
		t.Fatalf("dup copied original value %q instead of shown 'Ada'", d.m.grid.cell(n, 1).Raw)
	}
}

// R9: tablesMsg arriving while the cell editor is open panics the render.
func TestRegressCellEditTablesMsgPanic(t *testing.T) {
	d, _ := openUsersLocal(t)
	d.keys("esc")
	tc := d.holdKey("R") // reload tables in [2]
	d.keys("enter", "i")
	if d.m.modal != modalCellEdit {
		t.Fatalf("modal %d flash %q", d.m.modal, d.m.flash)
	}
	msg := tc()
	if b, ok := msg.(tea.BatchMsg); ok {
		msg = b[0]()
	}
	t.Logf("msg %T", msg)
	d.hold(msg) // don't run the follow-up preview
	_ = d.view()
}

// R10: R in the main view of a view drops kind and makes the view editable.
func TestRegressViewEditableAfterRefresh(t *testing.T) {
	d, _ := openUsersLocal(t)
	d.keys("esc", "j", "j", "space") // v_active
	if d.m.grid.table != "v_active" {
		t.Fatalf("table %s", d.m.grid.table)
	}
	d.keys("o")
	if d.m.grid.pending() != 0 {
		t.Fatal("precondition")
	}
	d.keys("R", "o")
	if d.m.grid.pending() != 0 {
		t.Fatalf("view became editable after R: pending=%d kind=%q", d.m.grid.pending(), d.m.grid.kind)
	}
}
