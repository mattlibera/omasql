//go:build integration

package db

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
)

// checkManualCommit runs the engine-independent manual-commit checks on
// users row 5; kill terminates a server connection by id.
func checkManualCommit(t *testing.T, name string, sess *Session, kill string) {
	t.Helper()
	ctx := context.Background()
	get := func() sql.NullString {
		var v sql.NullString
		if err := sess.DB().QueryRow("SELECT name FROM users WHERE id = 5").Scan(&v); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return v
	}
	orig := get()
	t.Cleanup(func() {
		sess.Rollback(ctx)
		sess.DB().Exec(fmt.Sprintf("UPDATE users SET name = %s WHERE id = 5", sess.info.DialectOf().QuoteLiteral(Value{Raw: []byte(orig.String), Null: !orig.Valid})))
	})

	sess.SetManualCommit(true)
	if _, err := sess.Run(ctx, "SELECT 1"); err != nil || sess.Tx().Open {
		t.Fatalf("%s: a read opened a transaction (err %v)", name, err)
	}
	if _, err := sess.Run(ctx, "UPDATE users SET name = 'tx-test' WHERE id = 5"); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	st := sess.Tx()
	if !st.Open || len(st.Writes) != 1 || st.Writes[0].Affected != 1 {
		t.Fatalf("%s: after a write in manual mode: %+v", name, st)
	}
	if get() != orig {
		t.Errorf("%s: uncommitted write visible on the pool", name)
	}
	if err := sess.Rollback(ctx); err != nil || sess.Tx().Open || get() != orig {
		t.Errorf("%s: rollback: err %v, open %v, value %v", name, err, sess.Tx().Open, get())
	}

	if _, err := sess.Run(ctx, "UPDATE nosuch SET a = 1"); err == nil || sess.Tx().Open {
		t.Errorf("%s: failed first write left a transaction open (err %v)", name, err)
	}

	sess.SetManualCommit(false)
	for _, q := range []string{"BEGIN", "UPDATE users SET name = 'tx-commit' WHERE id = 5"} {
		if _, err := sess.Run(ctx, q); err != nil {
			t.Fatalf("%s: %s: %v", name, q, err)
		}
	}
	if !sess.Tx().Open || len(sess.Tx().Writes) != 1 {
		t.Errorf("%s: typed BEGIN not tracked: %+v", name, sess.Tx())
	}
	if _, err := sess.Run(ctx, "COMMIT"); err != nil || sess.Tx().Open || get().String != "tx-commit" {
		t.Errorf("%s: typed COMMIT: err %v, open %v, value %v", name, err, sess.Tx().Open, get())
	}
	if _, err := sess.Run(ctx, "UPDATE users SET name = 'autocommit' WHERE id = 5"); err != nil || sess.Tx().Open {
		t.Errorf("%s: manual off opened a transaction (err %v)", name, err)
	}

	sess.SetManualCommit(true)
	if _, err := sess.Run(ctx, "UPDATE users SET name = 'killed' WHERE id = 5"); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.DB().Exec(fmt.Sprintf(kill, sess.pinnedID)); err != nil {
		t.Fatalf("%s: kill: %v", name, err)
	}
	if err := sess.TxAlive(ctx); err != nil {
		t.Fatalf("%s: TxAlive: %v", name, err)
	}
	if st := sess.Tx(); st.Open || st.Lost == "" {
		t.Errorf("%s: killed connection not noticed: %+v", name, st)
	}
	if get().String != "autocommit" {
		t.Errorf("%s: killed transaction's write survived: %v", name, get())
	}
}

func TestManualCommitMySQL(t *testing.T) {
	for _, s := range servers {
		checkManualCommit(t, s.name, open(t, s, "local"), "KILL %d")
	}
}

func TestManualCommitPG(t *testing.T) {
	checkManualCommit(t, "postgres", openPGTest(t, "local"), "SELECT pg_terminate_backend(%d)")
}

func TestManualCommitPGFailed(t *testing.T) {
	ctx := context.Background()
	sess := openPGTest(t, "local")
	sess.SetManualCommit(true)
	if _, err := sess.Run(ctx, "UPDATE users SET name = name WHERE id = 5"); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.Run(ctx, "SELECT 1/0"); err == nil {
		t.Fatal("1/0 succeeded")
	}
	if st := sess.Tx(); !st.Open || !st.Failed {
		t.Fatalf("not failed: %+v", st)
	}
	rolledBack, err := sess.Commit(ctx)
	if err != nil || !rolledBack || sess.Tx().Open {
		t.Errorf("commit of a failed transaction: rolledBack %v, err %v, open %v", rolledBack, err, sess.Tx().Open)
	}
}

// A DDL statement that fails at execution has still committed the open
// transaction on MySQL/MariaDB.
func TestManualCommitImplicitCommitFails(t *testing.T) {
	ctx := context.Background()
	for _, s := range servers {
		sess := open(t, s, "local")
		sess.SetManualCommit(true)
		if _, err := sess.Run(ctx, "UPDATE users SET name = name WHERE id = 5"); err != nil || !sess.Tx().Open {
			t.Fatalf("%s: %v", s.name, err)
		}
		if _, err := sess.Run(ctx, "DROP TABLE no_such_table_tx"); err == nil {
			t.Fatalf("%s: DROP of a missing table succeeded", s.name)
		}
		if sess.Tx().Open {
			t.Errorf("%s: badge still open after an implicit commit that failed", s.name)
		}
	}
}

// Behind a proxy the pooled check may land on another server: that's
// unknown, not lost.
func TestTxAliveOtherServer(t *testing.T) {
	ctx := context.Background()
	for name, sess := range map[string]*Session{"mysql": open(t, servers[0], "local"), "postgres": openPGTest(t, "local")} {
		sess.SetManualCommit(true)
		if _, err := sess.Run(ctx, "UPDATE users SET name = name WHERE id = 5"); err != nil {
			t.Fatal(err)
		}
		sess.pinnedID = 1 << 30 // no such connection here…
		sess.pinnedServer = "elsewhere:1"
		if err := sess.TxAlive(ctx); err != nil {
			t.Fatal(err)
		}
		if !sess.Tx().Open {
			t.Errorf("%s: transaction dropped after checking another server", name)
		}
	}
}

// A connection dropped while SET autocommit = 0 was on: the next session
// starts with autocommit on again, so COMMIT leaves nothing open.
func TestTxAliveResetsAutocommitOff(t *testing.T) {
	ctx := context.Background()
	for _, srv := range servers {
		s := open(t, srv, "local")
		if _, err := s.Run(ctx, "SET autocommit = 0"); err != nil || !s.Tx().Open {
			t.Fatalf("%s: %v", srv.name, err)
		}
		if _, err := s.DB().Exec(fmt.Sprintf("KILL %d", s.pinnedID)); err != nil {
			t.Fatal(err)
		}
		s.TxAlive(ctx)
		s.Run(ctx, "SELECT 1")
		s.Run(ctx, "COMMIT")
		if st := s.Tx(); st.Open {
			t.Errorf("%s: badge open after the connection with autocommit = 0 was replaced", srv.name)
		}
	}
}

// A statement that kills its own connection right after the automatic
// BEGIN: the next statement gets a fresh connection, not an error.
func TestAutoBeginFatalPG(t *testing.T) {
	ctx := context.Background()
	s := openPGTest(t, "local")
	s.SetManualCommit(true)
	if _, err := s.Run(ctx, "UPDATE users SET name = name WHERE id = 5 AND pg_terminate_backend(pg_backend_pid())"); err == nil {
		t.Fatal("the backend survived")
	}
	if s.Tx().Open {
		t.Error("badge open after the connection died")
	}
	if _, err := s.Run(ctx, "SELECT 1"); err != nil {
		t.Errorf("next statement: %v", err)
	}
}
