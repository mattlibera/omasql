package ui

import (
	"errors"
	"strings"
	"testing"

	"github.com/mattlibera/omasql/internal/config"
	"github.com/mattlibera/omasql/internal/db"
)

func stagingConns() []config.Connection {
	return append([]config.Connection{{ID: "stage", Name: "Stage", Transport: config.TCP, Password: "none", Env: "staging", Database: "app"}}, conns()...)
}

// runSQL runs one statement through ':'.
func (d *driver) runSQL(sql string) {
	d.keys(":")
	d.typeText(sql)
	d.keys("enter")
}

func connectStaging(t *testing.T) (*driver, *fakeBackend) {
	t.Helper()
	be := &fakeBackend{conns: stagingConns()}
	d := newDriver(t, be)
	d.keys("space")
	if d.m.active == nil || d.m.active.ID != "stage" {
		t.Fatalf("not connected to stage")
	}
	return d, be
}

func TestTxManualDefaults(t *testing.T) {
	d, be := connectStaging(t)
	if !be.sess.manual || !d.m.manual {
		t.Errorf("staging should start in manual commit")
	}
	be2 := &fakeBackend{conns: conns()}
	d2 := newDriver(t, be2)
	d2.keys("space")
	if be2.sess.manual || d2.m.manual || len(be2.sess.manualSet) != 1 {
		t.Errorf("local should start without manual commit (set %v)", be2.sess.manualSet)
	}
	d2.keys("ctrl+t")
	if !be2.sess.manual || !strings.Contains(d2.m.flash, "manual commit on") {
		t.Errorf("ctrl+t: manual %v flash %q", be2.sess.manual, d2.m.flash)
	}
	d2.keys("]", "]") // Query tab
	if !strings.Contains(d2.view(), "Query · manual") {
		t.Errorf("Query tab doesn't say manual:\n%s", d2.view())
	}
	d2.keys("ctrl+t")
	if be2.sess.manual || !strings.Contains(d2.m.flash, "manual commit off") {
		t.Errorf("ctrl+t again: manual %v flash %q", be2.sess.manual, d2.m.flash)
	}
}

func TestTxBadgeReviewCommit(t *testing.T) {
	d, be := connectStaging(t)
	d.runSQL("UPDATE users SET name = 'x' WHERE id = 1")
	if !strings.Contains(d.view(), "TX 1 writes · 0:00") {
		t.Fatalf("no badge:\n%s", d.view())
	}
	d.keys("c")
	if d.m.modal != modalTxCommit || !strings.Contains(d.view(), "UPDATE users SET name = 'x' WHERE id = 1") {
		t.Fatalf("c didn't open the review (modal %d):\n%s", d.m.modal, d.view())
	}
	d.typeText("nope")
	d.keys("enter")
	if be.sess.commits != 0 || !d.m.tx.Open {
		t.Fatalf("committed without the typed name")
	}
	d.keys("c")
	d.typeText("app")
	d.keys("enter")
	if be.sess.commits != 1 || d.m.tx.Open || strings.Contains(d.view(), "TX ") {
		t.Errorf("commit: commits %d open %v", be.sess.commits, d.m.tx.Open)
	}
	if !strings.Contains(d.m.flash, "committed 1 writes") {
		t.Errorf("flash %q", d.m.flash)
	}
}

func TestTxRollback(t *testing.T) {
	d, be := connectStaging(t)
	d.runSQL("UPDATE users SET name = 'x' WHERE id = 1")
	d.keys("D")
	if d.m.modal != modalTxRollback || !strings.Contains(d.view(), "roll back 1 writes?") {
		t.Fatalf("D: modal %d\n%s", d.m.modal, d.view())
	}
	d.keys("y")
	if be.sess.rollbacks != 1 || d.m.tx.Open {
		t.Errorf("rollback: %d, open %v", be.sess.rollbacks, d.m.tx.Open)
	}
	d.keys("c")
	if d.m.modal != modalNone || !strings.Contains(d.m.flash, "no open transaction") {
		t.Errorf("c with nothing open: modal %d flash %q", d.m.modal, d.m.flash)
	}
}

func TestTxLostWhileIdle(t *testing.T) {
	d, be := connectStaging(t)
	d.runSQL("UPDATE users SET name = 'x' WHERE id = 1")
	be.sess.dropTx = true
	for i := 0; i < 15; i++ {
		d.send(txTickMsg{})
	}
	if be.sess.alive != 1 || d.m.tx.Open || !strings.Contains(d.m.flash, "the transaction was lost") {
		t.Errorf("alive checks %d open %v flash %q", be.sess.alive, d.m.tx.Open, d.m.flash)
	}
}

func TestTxFailedBadge(t *testing.T) {
	d, _ := connectStaging(t)
	d.m.tx = db.TxState{Open: true, Failed: true}
	if !strings.Contains(d.view(), "TX failed — roll back (D)") {
		t.Errorf("no failed badge:\n%s", d.view())
	}
}

// openTx connects to staging and runs one write in manual mode.
func openTx(t *testing.T) (*driver, *fakeBackend) {
	t.Helper()
	d, be := connectStaging(t)
	d.runSQL("UPDATE users SET name = 'x' WHERE id = 1")
	if !d.m.tx.Open {
		t.Fatal("no transaction")
	}
	return d, be
}

func TestTxGuardQuit(t *testing.T) {
	d, be := openTx(t)
	sess := be.sess
	d.keys("q")
	if d.m.modal != modalTxGuard || !strings.Contains(d.view(), "c review & commit · r roll back · esc cancel") || sess.closed {
		t.Fatalf("quit with an open transaction: modal %d closed %v\n%s", d.m.modal, sess.closed, d.view())
	}
	d.keys("esc")
	if d.m.modal != modalNone || sess.closed || sess.rollbacks != 0 {
		t.Fatalf("esc should cancel")
	}
	d.keys("q", "r")
	if sess.rollbacks != 1 || !sess.closed {
		t.Errorf("r: rollbacks %d closed %v", sess.rollbacks, sess.closed)
	}
}

func TestTxGuardCommitThenQuit(t *testing.T) {
	d, be := openTx(t)
	sess := be.sess
	d.keys("q", "c")
	if d.m.modal != modalTxCommit {
		t.Fatalf("c in the guard should open the review, modal %d", d.m.modal)
	}
	d.typeText("app")
	d.keys("enter")
	if sess.commits != 1 || !sess.closed {
		t.Errorf("commit then quit: commits %d closed %v", sess.commits, sess.closed)
	}
}

func TestTxGuardConnect(t *testing.T) {
	d, be := openTx(t)
	n := len(be.connects)
	d.keys("1", "j", "space")
	if d.m.modal != modalTxGuard || len(be.connects) != n {
		t.Fatalf("connect with an open transaction: modal %d connects %d", d.m.modal, len(be.connects))
	}
	old := be.sess
	d.keys("r")
	if old.rollbacks != 1 || len(be.connects) != n+1 || d.m.active.ID != "local" {
		t.Errorf("after r: rollbacks %d connects %d active %s", old.rollbacks, len(be.connects), d.m.active.ID)
	}
}

func TestTxGuardReadOnly(t *testing.T) {
	d, be := openTx(t)
	old := be.sess
	d.keys("W")
	if d.m.modal != modalTxGuard {
		t.Fatalf("W with an open transaction: modal %d", d.m.modal)
	}
	d.keys("r")
	if old.rollbacks != 1 || be.sess == old || len(be.sess.manualSet) != 1 || !be.sess.manual {
		t.Errorf("after r: rollbacks %d new session %v manual %v", old.rollbacks, be.sess != old, be.sess.manualSet)
	}
}

func TestTxConfirmations(t *testing.T) {
	d, be := connectStaging(t)
	d.runSQL("DELETE FROM t")
	if d.m.modal != modalConfirmSQL || d.m.confirm.target != "" {
		t.Fatalf("DELETE in manual mode should ask y/n: modal %d", d.m.modal)
	}
	d.keys("n")
	d.runSQL("DROP TABLE t")
	if d.m.modal != modalConfirmSQL || d.m.confirm.target != "app" {
		t.Fatalf("MySQL DROP can't roll back: should need the typed name")
	}
	d.keys("esc")
	d.keys("ctrl+t") // manual off
	d.runSQL("DELETE FROM t")
	if d.m.modal != modalConfirmSQL || d.m.confirm.target != "app" {
		t.Fatalf("DELETE outside a transaction should need the typed name")
	}
	d.keys("esc")
	if len(be.sess.ran) != 0 {
		t.Errorf("ran %q", be.sess.ran)
	}
}

func TestTxImplicitCommitPrompt(t *testing.T) {
	d, be := openTx(t)
	d.runSQL("TRUNCATE t")
	if d.m.modal != modalConfirmSQL || !strings.Contains(d.view(), "this commits your open transaction (1 writes) first") {
		t.Fatalf("no implicit-commit warning: modal %d\n%s", d.m.modal, d.view())
	}
	if n := len(be.sess.ran); n != 1 {
		t.Errorf("ran %q before confirming", be.sess.ran)
	}
}

func TestTxNoTxRefused(t *testing.T) {
	be := &fakeBackend{conns: stagingConns()}
	d := newDriver(t, be)
	d.keys("space")
	be.sess.pg = true
	d.runSQL("UPDATE users SET name = 'x' WHERE id = 1")
	d.runSQL("VACUUM")
	if !strings.Contains(d.m.flash, "can't run inside a transaction") || len(be.sess.ran) != 1 {
		t.Errorf("VACUUM in a transaction: flash %q ran %q", d.m.flash, be.sess.ran)
	}
}

func TestTxDataCommitWarns(t *testing.T) {
	d, _ := connectStaging(t)
	d.keys("space") // open users
	d.runSQL("UPDATE users SET name = 'x' WHERE id = 1")
	d.keys("esc", "2", "space") // back to the Data tab on users
	d.keys("l", "i")
	d.clearInput()
	d.typeText("Ada")
	d.keys("enter", "c")
	if d.m.modal != modalCommit || !strings.Contains(d.view(), "may wait on its locks") {
		t.Errorf("no lock warning: modal %d\n%s", d.m.modal, d.view())
	}
}

func TestTxFailedCommitDoesNotQuit(t *testing.T) {
	d, be := openTx(t)
	sess := be.sess
	sess.commitErr = errors.New("ERROR: could not serialize access (SQLSTATE 40001)")
	d.keys("q", "c")
	d.typeText("app")
	d.keys("enter")
	if sess.closed || d.m.txAfter != nil || d.m.modal != modalError {
		t.Errorf("failed commit: closed %v after %v modal %d", sess.closed, d.m.txAfter != nil, d.m.modal)
	}
}

func TestTxRolledBackCommitDoesNotQuit(t *testing.T) {
	d, be := openTx(t)
	sess := be.sess
	sess.tx.Failed = true // Postgres: COMMIT will roll back
	d.m.tx.Failed = true
	d.keys("q", "c")
	d.typeText("app")
	d.keys("enter")
	if sess.closed || !strings.Contains(d.m.flash, "COMMIT rolled it back") {
		t.Errorf("rolled-back commit: closed %v flash %q", sess.closed, d.m.flash)
	}
}

func TestTxGuardRefusedWhileRunning(t *testing.T) {
	d, _ := openTx(t)
	d.m.q.running = true
	d.keys("q")
	if d.m.modal == modalTxGuard || d.m.txAfter != nil || !strings.Contains(d.m.flash, "a query is running") {
		t.Errorf("guard while running: modal %d after %v flash %q", d.m.modal, d.m.txAfter != nil, d.m.flash)
	}
}

func TestTxGuardClosedMeanwhile(t *testing.T) {
	d, be := openTx(t)
	sess := be.sess
	d.keys("q")
	d.m.tx = db.TxState{} // the liveness check closed it while the guard showed
	d.keys("c")
	if !sess.closed {
		t.Errorf("guard with the transaction gone should carry on quitting")
	}
}

func TestTxSwitchRefusedIfOpenedMeanwhile(t *testing.T) {
	d, be := openTx(t)
	old := be.sess
	d.send(connectedMsg{p: pendingConnect{conn: conns()[0]}, sess: &fakeSession{rows: 1}})
	if d.m.sess != old || old.closed || !strings.Contains(d.m.flash, "transaction") {
		t.Errorf("switched under an open transaction: flash %q", d.m.flash)
	}
}

func TestTxNoRunWhileSwitching(t *testing.T) {
	d, be := connectStaging(t)
	d.m.connecting = "local"
	d.runSQL("UPDATE users SET name = 'x' WHERE id = 1")
	if len(be.sess.ran) != 0 {
		t.Errorf("ran %q while switching connection", be.sess.ran)
	}
}

func TestTxStaleSnapshotIgnored(t *testing.T) {
	d, be := connectStaging(t)
	d.m.tx = db.TxState{Seq: 5}
	d.send(txAliveMsg{sess: be.sess, tx: db.TxState{Open: true, Seq: 3}})
	if d.m.tx.Open {
		t.Errorf("an older snapshot reopened the badge")
	}
}

// A Data-tab commit stuck behind the editor's locks can be cancelled.
func TestCommitCancel(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("space")
	d.keys("enter") // open the first table
	d.keys("l", "i", "ctrl+u")
	d.typeText("z")
	d.keys("enter")
	if d.m.grid.pending() != 1 {
		t.Fatalf("pending %d (%q)", d.m.grid.pending(), d.m.flash)
	}
	d.keys("c")
	m, cmd := d.m.applyCommit() // started, not yet finished
	d.m = m
	d.keys("ctrl+c")
	d.run(cmd)
	if len(be.sess.applied) != 0 || d.m.grid.pending() != 1 || d.m.committing || !strings.Contains(d.m.flash, "commit cancelled") {
		t.Errorf("applied %d pending %d committing %v flash %q", len(be.sess.applied), d.m.grid.pending(), d.m.committing, d.m.flash)
	}
}
