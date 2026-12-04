package ui

import (
	"strings"
	"testing"

	"github.com/mattlibera/omasql/internal/db"
)

func usersResult(cols ...string) db.Result {
	if len(cols) == 0 {
		cols = []string{"id", "name"}
	}
	r := db.Result{HasRows: true, Columns: cols}
	for _, row := range [][]string{{"1", "ann"}, {"2", "bob"}} {
		r.Rows = append(r.Rows, []db.Value{{Raw: []byte(row[0])}, {Raw: []byte(row[1])}})
	}
	return r
}

// connectWithResult connects (local or staging) and runs sql, whose result
// is res.
func connectWithResult(t *testing.T, staging bool, sql string, res db.Result) (*driver, *fakeBackend) {
	t.Helper()
	var d *driver
	var be *fakeBackend
	if staging {
		d, be = connectStaging(t)
	} else {
		be = &fakeBackend{conns: conns()}
		d = newDriver(t, be)
		d.keys("space")
	}
	be.sess.selects = map[string]db.Result{sql: res}
	d.runSQL(sql)
	return d, be
}

// editName stages name = v on the cursor row.
func (d *driver) editName(v string) {
	d.keys("l", "i", "ctrl+u")
	d.typeText(v)
	d.keys("enter")
}

func TestResultEditNotEditable(t *testing.T) {
	d, _ := connectWithResult(t, false, "SELECT u.id, o.id FROM users u JOIN orders o ON o.uid = u.id", usersResult())
	d.keys("i")
	if !strings.Contains(d.m.flash, "results of joins can't be edited — open the table from [2]") {
		t.Errorf("flash %q", d.m.flash)
	}
}

func TestResultEditCommitLocal(t *testing.T) {
	d, be := connectWithResult(t, false, "SELECT * FROM users", usersResult())
	d.editName("zed")
	if n := d.m.q.res.pending(); n != 1 {
		t.Fatalf("pending %d, flash %q", n, d.m.flash)
	}
	if !strings.Contains(d.view(), "zed") {
		t.Errorf("staged value not shown:\n%s", d.view())
	}
	d.keys("c")
	if d.m.modal != modalCommit || !strings.Contains(d.view(), "UPDATE `app`.`users` SET `name` = 'zed' WHERE `id` = '1'") {
		t.Fatalf("review (modal %d):\n%s", d.m.modal, d.view())
	}
	ran := len(be.sess.ran)
	d.keys("y")
	if len(be.sess.applied) != 1 || len(be.sess.inEditor) != 0 {
		t.Fatalf("applied %d, in editor %d", len(be.sess.applied), len(be.sess.inEditor))
	}
	if len(be.sess.ran) != ran+1 || be.sess.ran[ran] != "SELECT * FROM users" {
		t.Errorf("result not re-run: %v", be.sess.ran[ran:])
	}
	if d.m.q.res.pending() != 0 || !strings.Contains(d.m.flash, "committed 1 statements") {
		t.Errorf("after commit: pending %d flash %q", d.m.q.res.pending(), d.m.flash)
	}
	// Still editable after the refresh.
	d.editName("again")
	if d.m.q.res.pending() != 1 {
		t.Errorf("not editable after refresh: %q", d.m.flash)
	}
}

func TestResultEditJoinsTransaction(t *testing.T) {
	d, be := connectWithResult(t, true, "SELECT * FROM users WHERE id < 3", usersResult())
	d.editName("zed")
	d.keys("j", "d", "d") // delete row 2
	d.keys("c")
	v := d.view()
	if d.m.modal != modalCommit || !strings.Contains(v, "joins the editor's transaction") || d.m.input.Focused() {
		t.Fatalf("review should be y/n and say it joins (modal %d):\n%s", d.m.modal, v)
	}
	d.keys("y")
	if len(be.sess.inEditor) != 2 || len(be.sess.applied) != 0 {
		t.Fatalf("in editor %d, applied %d", len(be.sess.inEditor), len(be.sess.applied))
	}
	if !strings.Contains(d.view(), "TX 2 writes") {
		t.Errorf("badge:\n%s", d.view())
	}
	// With nothing staged, c is the transaction's commit again.
	d.keys("c")
	if d.m.modal != modalTxCommit {
		t.Errorf("c with nothing staged: modal %d", d.m.modal)
	}
}

func TestResultEditReadOnlyColumn(t *testing.T) {
	d, _ := connectWithResult(t, false, "SELECT id, upper(name) FROM users", usersResult("id", "upper(name)"))
	d.keys("l", "i")
	if d.m.modal == modalCellEdit || !strings.Contains(d.m.flash, "upper(name) isn't a column of users — read-only") {
		t.Errorf("modal %d flash %q", d.m.modal, d.m.flash)
	}
	d.keys("o")
	if !strings.Contains(d.m.flash, "Data tab") {
		t.Errorf("new row: flash %q", d.m.flash)
	}
}

func TestResultEditGuards(t *testing.T) {
	d, be := connectWithResult(t, false, "SELECT * FROM users", usersResult())
	d.editName("zed")
	ran := len(be.sess.ran)
	d.runSQL("SELECT 1")
	if len(be.sess.ran) != ran || d.m.q.res.pending() != 1 || !strings.Contains(d.m.flash, "staged changes") {
		t.Errorf("run with staged result edits: ran %v flash %q", be.sess.ran[ran:], d.m.flash)
	}
	d.keys("q")
	if d.m.modal != modalConfirmQuit {
		t.Errorf("quit with staged result edits: modal %d", d.m.modal)
	}
	d.keys("n")
	d.keys("D")
	if d.m.modal != modalConfirmDiscard {
		t.Fatalf("D: modal %d", d.m.modal)
	}
	d.keys("y")
	if d.m.q.res.pending() != 0 || be.sess.rollbacks != 0 {
		t.Errorf("discard: pending %d rollbacks %d", d.m.q.res.pending(), be.sess.rollbacks)
	}
}

func TestResultEditSwitchDBRefused(t *testing.T) {
	d, _ := connectWithResult(t, false, "SELECT * FROM users", usersResult())
	d.editName("zed")
	d.keys("2", "D")
	if d.m.modal == modalDBPicker || !strings.Contains(d.m.flash, "staged changes") {
		t.Errorf("switching database with staged result edits: modal %d flash %q", d.m.modal, d.m.flash)
	}
}

func TestResultEditUsesRunDatabase(t *testing.T) {
	d, be := connectWithResult(t, false, "SELECT * FROM users", usersResult())
	if len(be.sess.colsAsked) != 1 || be.sess.colsAsked[0] != "app.users" {
		t.Fatalf("columns asked for %v", be.sess.colsAsked)
	}
	d.editName("zed")
	d.keys("c")
	be.sess.used = "other" // the selection changed before the re-run
	d.keys("y")
	d.keys("i")
	if d.m.modal == modalCellEdit || !strings.Contains(d.m.flash, "database changed") {
		t.Errorf("result from another database still editable: modal %d flash %q", d.m.modal, d.m.flash)
	}
}

func TestResultEditRollbackRefreshes(t *testing.T) {
	d, be := connectWithResult(t, true, "SELECT * FROM users", usersResult())
	d.editName("zed")
	d.keys("c", "y")
	ran := len(be.sess.ran)
	d.keys("D")
	if d.m.modal != modalTxRollback {
		t.Fatalf("D: modal %d", d.m.modal)
	}
	d.keys("y")
	if be.sess.rollbacks != 1 || len(be.sess.ran) != ran+1 || be.sess.ran[ran] != "SELECT * FROM users" {
		t.Errorf("rollback %d, ran after %v", be.sess.rollbacks, be.sess.ran[ran:])
	}
}
