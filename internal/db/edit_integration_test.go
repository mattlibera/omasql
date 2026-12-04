//go:build integration

package db

import (
	"context"
	"strings"
	"testing"
	"time"
)

// checkApplyInEditor: result edits join the editor's transaction inside a
// savepoint; a batch whose row no longer matches leaves nothing behind but
// keeps what the transaction did before.
func checkApplyInEditor(t *testing.T, name string, sess *Session, schema string) {
	t.Helper()
	ctx := context.Background()
	d := sess.info.DialectOf()
	cols, err := sess.Columns(ctx, schema, "users")
	if err != nil {
		t.Fatal(err)
	}
	ni := -1
	for i, c := range cols {
		if c.Name == "name" {
			ni = i
		}
	}
	upd := func(id, val string) Statement {
		st, err := BuildChanges(d, schema, "users", cols, []RowChange{{Kind: ChangeUpdate,
			PK: []Value{{Raw: []byte(id)}}, Set: map[int]Value{ni: {Raw: []byte(val)}}}})
		if err != nil {
			t.Fatal(err)
		}
		return st[0]
	}
	inTx := func() string {
		r, err := sess.Run(ctx, "SELECT name FROM users WHERE id = 5")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return string(r.Rows[0][0].Raw)
	}
	pooled := func() string {
		var s string
		sess.DB().QueryRow("SELECT name FROM users WHERE id = 5").Scan(&s)
		return s
	}
	orig := pooled()
	t.Cleanup(func() { sess.Rollback(ctx) })

	// No transaction open: auto-BEGIN, the write is counted and invisible
	// outside.
	sess.SetManualCommit(true)
	if err := sess.ApplyInEditor(ctx, []Statement{upd("5", "edit-1")}, true); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if st := sess.Tx(); !st.Open || len(st.Writes) != 1 || st.Writes[0].Affected != 1 {
		t.Fatalf("%s: after apply: %+v", name, st)
	}
	if pooled() != orig || inTx() != "edit-1" {
		t.Errorf("%s: pooled %q, in tx %q", name, pooled(), inTx())
	}

	// A batch where one row doesn't match: savepoint rolled back, earlier
	// write kept, transaction still open.
	err = sess.ApplyInEditor(ctx, []Statement{upd("5", "edit-2"), upd("999999", "x")}, true)
	if err == nil || !strings.Contains(err.Error(), "no row matched") {
		t.Fatalf("%s: want a no-row error, got %v", name, err)
	}
	if st := sess.Tx(); !st.Open || st.Failed || len(st.Writes) != 1 {
		t.Errorf("%s: after a failed batch: %+v", name, st)
	}
	if inTx() != "edit-1" {
		t.Errorf("%s: failed batch left %q", name, inTx())
	}
	if err := sess.Rollback(ctx); err != nil || pooled() != orig {
		t.Fatalf("%s: rollback: %v, %q", name, err, pooled())
	}

	// Auto-begun and failing: no transaction left open.
	if err := sess.ApplyInEditor(ctx, []Statement{upd("999999", "x")}, true); err == nil || sess.Tx().Open {
		t.Errorf("%s: auto-begun failed batch: err %v, open %v", name, err, sess.Tx().Open)
	}

	// Not joining: committed on its own, no transaction left open.
	sess.SetManualCommit(false)
	if err := sess.ApplyInEditor(ctx, []Statement{upd("5", "own-tx")}, false); err != nil || sess.Tx().Open || pooled() != "own-tx" {
		t.Errorf("%s: own transaction: err %v open %v value %q", name, err, sess.Tx().Open, pooled())
	}
	sess.DB().Exec("UPDATE users SET name = 'Blob Owner' WHERE id = 5")

	// A row locked elsewhere past the deadline: the statement is cancelled,
	// the batch undone, the earlier write and the connection kept.
	sess.SetManualCommit(true)
	if err := sess.ApplyInEditor(ctx, []Statement{upd("6", "first")}, true); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	other, err := sess.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.ExecContext(ctx, "BEGIN")
	if _, err := other.ExecContext(ctx, "UPDATE users SET name = name WHERE id = 5"); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, time.Second)
	err = sess.ApplyInEditor(short, []Statement{upd("5", "blocked")}, true)
	cancel()
	other.ExecContext(ctx, "ROLLBACK")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("%s: want a timeout, got %v", name, err)
	}
	if st := sess.Tx(); !st.Open || st.Failed || len(st.Writes) != 1 {
		t.Errorf("%s: after a timeout: %+v", name, st)
	}
	r, err := sess.Run(ctx, "SELECT name FROM users WHERE id = 6")
	if err != nil || string(r.Rows[0][0].Raw) != "first" {
		t.Errorf("%s: connection or earlier write lost after a timeout: %v %v", name, err, r.Rows)
	}
	sess.Rollback(ctx)
}

// A temporary table shadowing the real one on MySQL: edits that don't join
// a transaction still run on the editor's connection, so they reach the
// rows the editor showed (the temporary ones).
func TestApplyInEditorTempTableMySQL(t *testing.T) {
	ctx := context.Background()
	for _, s := range servers {
		sess := open(t, s, "local")
		if _, err := sess.Run(ctx, "CREATE TEMPORARY TABLE users (id int PRIMARY KEY, name text)"); err != nil {
			t.Fatal(err)
		}
		sess.Run(ctx, "INSERT INTO users VALUES (5, 'temp')")
		st := Statement{SQL: "UPDATE `fixture`.`users` SET `name` = ? WHERE `id` = ?", Args: []any{"temp-edit", "5"}, Kind: ChangeUpdate}
		if err := sess.ApplyInEditor(ctx, []Statement{st}, false); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		var real string
		sess.DB().QueryRow("SELECT name FROM users WHERE id = 5").Scan(&real)
		if real != "Blob Owner" {
			t.Errorf("%s: the real table was written: %q", s.name, real)
			sess.DB().Exec("UPDATE users SET name = 'Blob Owner' WHERE id = 5")
		}
		sess.Run(ctx, "DROP TEMPORARY TABLE users")
	}
}

func TestApplyInEditorMySQL(t *testing.T) {
	for _, s := range servers {
		checkApplyInEditor(t, s.name, open(t, s, "local"), "fixture")
	}
}

func TestApplyInEditorPG(t *testing.T) {
	sess := openPGTest(t, "local")
	checkApplyInEditor(t, "postgres", sess, "public")

	// A failed transaction refuses result edits.
	ctx := context.Background()
	sess.SetManualCommit(true)
	sess.Run(ctx, "UPDATE users SET name = name WHERE id = 5")
	sess.Run(ctx, "SELECT 1/0")
	if err := sess.ApplyInEditor(ctx, []Statement{{SQL: "UPDATE users SET name = name WHERE id = 5", Kind: ChangeUpdate}}, true); err == nil {
		t.Error("applied inside a failed transaction")
	}
	sess.Rollback(ctx)
}

func TestResultColumnsTempShadowPG(t *testing.T) {
	ctx := context.Background()
	sess := openPGTest(t, "local")
	sess.Use("public")
	if cols, err := sess.ResultColumns(ctx, "public", "users", false); err != nil || len(cols) == 0 {
		t.Fatalf("plain table: %v %v", cols, err)
	}
	if _, err := sess.Run(ctx, "CREATE TEMP TABLE users (id int PRIMARY KEY, name text)"); err != nil {
		t.Fatal(err)
	}
	defer sess.Run(ctx, "DROP TABLE pg_temp.users")
	if _, err := sess.ResultColumns(ctx, "public", "users", false); err == nil || !strings.Contains(err.Error(), "temporary") {
		t.Errorf("temp table not noticed: %v", err)
	}
	if _, err := sess.ResultColumns(ctx, "public", "users", true); err != nil {
		t.Errorf("qualified name refused: %v", err)
	}
	r, err := sess.Run(ctx, "SELECT 1")
	if err != nil || r.Database != "public" {
		t.Errorf("result database %q (%v)", r.Database, err)
	}
}
