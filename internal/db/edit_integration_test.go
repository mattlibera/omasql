//go:build integration

package db

import (
	"context"
	"strings"
	"testing"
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
	if err := sess.ApplyInEditor(ctx, []Statement{upd("5", "edit-1")}); err != nil {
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
	err = sess.ApplyInEditor(ctx, []Statement{upd("5", "edit-2"), upd("999999", "x")})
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
	if err := sess.ApplyInEditor(ctx, []Statement{upd("999999", "x")}); err == nil || sess.Tx().Open {
		t.Errorf("%s: auto-begun failed batch: err %v, open %v", name, err, sess.Tx().Open)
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
	if err := sess.ApplyInEditor(ctx, []Statement{{SQL: "UPDATE users SET name = name WHERE id = 5", Kind: ChangeUpdate}}); err == nil {
		t.Error("applied inside a failed transaction")
	}
	sess.Rollback(ctx)
}
