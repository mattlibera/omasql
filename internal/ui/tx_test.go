package ui

import (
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
