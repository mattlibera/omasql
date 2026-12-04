package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattlibera/omasql/internal/config"
)

// sqliteFile creates a database file with setup run on it.
func sqliteFile(t *testing.T, setup string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "app.sqlite")
	d, err := sql.Open("sqlite3", "file:"+p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, st := range Split(SQLite, setup) {
		if _, err := d.Exec(st.Text); err != nil {
			t.Fatalf("%s: %v", st.Text, err)
		}
	}
	return p
}

func openSQLiteTest(t *testing.T, path string, ro bool) *Session {
	t.Helper()
	c := config.Connection{ID: "f", Engine: config.SQLite, Path: path, Password: "none", Env: "local", ReadOnly: &ro}
	tg, err := ResolveTarget(context.Background(), c, Deps{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), c, "", tg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.Use("main")
	return s
}

const fixtureSQLite = `
CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL, at DATETIME, ok BOOLEAN, price NUMERIC, f REAL, b BLOB, loose);
INSERT INTO users VALUES (1, 'ann', '2024-01-02T03:04:05.123Z', 1, '12.50', 0.1 + 0.2, x'00ff', 7);
INSERT INTO users VALUES (2, 'bob', 1700000000, 0, 'abc', 2.0, NULL, 'text');
CREATE TABLE logs (msg TEXT, n INTEGER);
INSERT INTO logs VALUES ('a', 1), ('b', 2), ('a', 1);
CREATE TABLE odd (rowid TEXT, v TEXT);
INSERT INTO odd VALUES ('r', 'x');
CREATE VIEW v_users AS SELECT id, name FROM users;
`

func raws(row []Value) []string {
	out := make([]string, len(row))
	for i, v := range row {
		switch {
		case v.Null:
			out[i] = "NULL"
		case v.Binary:
			out[i] = "0x" + strings.ToUpper(string(hexOf(v.Raw)))
		default:
			out[i] = string(v.Raw)
		}
	}
	return out
}

func hexOf(b []byte) []byte {
	const h = "0123456789abcdef"
	out := make([]byte, 0, 2*len(b))
	for _, c := range b {
		out = append(out, h[c>>4], h[c&15])
	}
	return out
}

func TestSQLiteOpen(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.sqlite")
	c := config.Connection{ID: "f", Engine: config.SQLite, Path: missing, Password: "none", Env: "local"}
	tg, _ := ResolveTarget(context.Background(), c, Deps{})
	if _, err := Open(context.Background(), c, "", tg); err == nil {
		t.Error("opened a missing file")
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("opening created the file")
	}

	p := sqliteFile(t, fixtureSQLite)
	s := openSQLiteTest(t, p, true)
	if i := s.Info(); i.DialectOf() != SQLite || !strings.HasPrefix(i.ServerVersion, "SQLite 3.") || !i.ReadOnly {
		t.Errorf("info %+v", i)
	}
	if _, err := s.Run(context.Background(), "UPDATE users SET name = 'x'"); err == nil {
		t.Error("write on a read-only connection")
	}
	rw, err := s.WithReadOnly(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Release()
	if _, err := rw.Run(context.Background(), "UPDATE users SET name = 'x' WHERE id = 2"); err != nil {
		t.Errorf("write after W: %v", err)
	}
}

func TestSQLiteValuesExact(t *testing.T) {
	s := openSQLiteTest(t, sqliteFile(t, fixtureSQLite), false)
	ctx := context.Background()
	want := [][]string{
		{"1", "ann", "2024-01-02T03:04:05.123Z", "1", "12.5", "0.30000000000000004", "0x00FF", "7"},
		{"2", "bob", "1700000000", "0", "abc", "2.0", "NULL", "text"},
	}
	r, err := s.Run(ctx, "SELECT * FROM users ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.Columns, ",") != "id,name,at,ok,price,f,b,loose" || r.Database != "main" {
		t.Errorf("columns %v database %q", r.Columns, r.Database)
	}
	cols, err := s.Columns(ctx, "main", "users")
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.FetchPage(ctx, PageRequest{DB: "main", Table: "users", Columns: cols, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for i, w := range want {
		if got := strings.Join(raws(r.Rows[i]), "|"); got != strings.Join(w, "|") {
			t.Errorf("Run row %d: %s", i, got)
		}
		if got := strings.Join(raws(p.Rows[i]), "|"); got != strings.Join(w, "|") {
			t.Errorf("FetchPage row %d: %s", i, got)
		}
	}

	// Editing one cell leaves the others byte-for-byte as stored.
	stmts, err := BuildChanges(SQLite, "main", "users", cols, []RowChange{{Kind: ChangeUpdate,
		PK: PKValues(cols, p.Rows[0]), Set: map[int]Value{1: {Raw: []byte("ann2")}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyChanges(ctx, stmts); err != nil {
		t.Fatal(err)
	}
	var at, typ string
	s.DB().QueryRow("SELECT at, typeof(at) FROM users WHERE id = 1").Scan(&at, &typ)
	if at != "2024-01-02T03:04:05.123Z" || typ != "text" {
		t.Errorf("untouched DATETIME changed: %q (%s)", at, typ)
	}

	// Affected rows: a DDL statement after an UPDATE doesn't report a stale count.
	if r, _ := s.Run(ctx, "UPDATE logs SET n = n WHERE msg = 'a'"); r.Affected != 2 {
		t.Errorf("update affected %d", r.Affected)
	}
	if r, _ := s.Run(ctx, "CREATE TABLE t2 (a)"); r.Affected != 0 {
		t.Errorf("DDL affected %d", r.Affected)
	}
}

func TestSQLiteSchema(t *testing.T) {
	s := openSQLiteTest(t, sqliteFile(t, fixtureSQLite+"CREATE TABLE seq (id INTEGER PRIMARY KEY AUTOINCREMENT);"), false)
	ctx := context.Background()
	if dbs, err := s.Databases(ctx); err != nil || strings.Join(dbs, ",") != "main" {
		t.Errorf("databases %v %v", dbs, err)
	}
	ts, err := s.Tables(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tb := range ts {
		names = append(names, tb.Name+":"+tb.Kind)
	}
	if strings.Join(names, ",") != "logs:table,odd:table,seq:table,users:table,v_users:view" {
		t.Errorf("tables %v", names)
	}
	sc, err := s.SchemaColumns(ctx, "main")
	if err != nil || strings.Join(sc["users"], ",") != "id,name,at,ok,price,f,b,loose" {
		t.Errorf("schema columns %v %v", sc["users"], err)
	}
	cols, _ := s.Columns(ctx, "main", "users")
	if !cols[0].PK || cols[0].Rowid || cols[0].Nullable || cols[1].Nullable || !cols[2].Nullable || cols[2].Type != "DATETIME" {
		t.Errorf("users columns %+v", cols)
	}
	if vc, _ := s.Columns(ctx, "main", "v_users"); len(vc) != 2 || vc[0].PK {
		t.Errorf("view columns %+v", vc)
	}
}

func TestSQLiteRowid(t *testing.T) {
	s := openSQLiteTest(t, sqliteFile(t, fixtureSQLite), false)
	ctx := context.Background()
	cols, err := s.Columns(ctx, "main", "logs")
	if err != nil {
		t.Fatal(err)
	}
	if len(cols) != 3 || cols[0].Name != "rowid" || !cols[0].PK || !cols[0].Rowid {
		t.Fatalf("logs columns %+v", cols)
	}
	if oc, _ := s.Columns(ctx, "main", "odd"); oc[0].Name != "_rowid_" || !oc[0].Rowid {
		t.Errorf("odd columns %+v", oc)
	}
	p, err := s.FetchPage(ctx, PageRequest{DB: "main", Table: "logs", Columns: cols, Limit: 10})
	if err != nil || len(p.Rows) != 3 || string(p.Rows[2][0].Raw) != "3" || !p.Keyset {
		t.Fatalf("page %v %v", p.Rows, err)
	}
	// Rows 1 and 3 are identical apart from rowid: the key tells them apart,
	// and the old values guard against a renumbered row.
	upd := func(row []Value, v string) []Statement {
		orig := map[int]Value{}
		for i, x := range row {
			orig[i] = x
		}
		st, err := BuildChanges(SQLite, "main", "logs", cols, []RowChange{{Kind: ChangeUpdate,
			PK: PKValues(cols, row), Orig: orig, Set: map[int]Value{1: {Raw: []byte(v)}}}})
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := upd(p.Rows[2], "c")
	if !strings.Contains(st[0].Display, `"msg" IS 'a'`) || !strings.Contains(st[0].Display, `"n" IS 1`) {
		t.Errorf("no old-value match: %s", st[0].Display)
	}
	if err := s.ApplyChanges(ctx, st); err != nil {
		t.Fatal(err)
	}
	var n int
	s.DB().QueryRow("SELECT count(*) FROM logs WHERE msg = 'c' AND rowid = 3").Scan(&n)
	if n != 1 {
		t.Error("rowid 3 not updated")
	}
	// Another row now has rowid 1's values changed under it: refused.
	s.DB().Exec("UPDATE logs SET n = 9 WHERE rowid = 1")
	if err := s.ApplyChanges(ctx, upd(p.Rows[0], "z")); err == nil || !strings.Contains(err.Error(), "no row matched") {
		t.Errorf("stale row updated: %v", err)
	}
}

func TestSQLiteManualCommit(t *testing.T) {
	p := sqliteFile(t, fixtureSQLite)
	s := openSQLiteTest(t, p, false)
	ctx := context.Background()
	name := func() string {
		var v string
		s.DB().QueryRow("SELECT name FROM users WHERE id = 2").Scan(&v)
		return v
	}
	s.SetManualCommit(true)
	if _, err := s.Run(ctx, "SELECT 1"); err != nil || s.Tx().Open {
		t.Fatalf("read opened a transaction: %v", err)
	}
	if _, err := s.Run(ctx, "UPDATE users SET name = 'tx' WHERE id = 2"); err != nil {
		t.Fatal(err)
	}
	if st := s.Tx(); !st.Open || len(st.Writes) != 1 || st.Writes[0].Affected != 1 {
		t.Fatalf("after write: %+v", st)
	}
	if name() != "bob" {
		t.Error("uncommitted write visible on the pool")
	}
	if err := s.Rollback(ctx); err != nil || s.Tx().Open || name() != "bob" {
		t.Errorf("rollback: %v %v %q", err, s.Tx().Open, name())
	}
	// DDL is transactional and joins the transaction.
	s.Run(ctx, "CREATE TABLE inside (a)")
	if !s.Tx().Open {
		t.Error("DDL didn't open a transaction")
	}
	s.Rollback(ctx)
	if ts, _ := s.Tables(ctx, "main"); len(ts) != 4 {
		t.Errorf("rolled-back CREATE TABLE survived: %v", ts)
	}
	// Typed BEGIN … COMMIT with manual off.
	s.SetManualCommit(false)
	for _, q := range []string{"BEGIN IMMEDIATE", "UPDATE users SET name = 'c' WHERE id = 2"} {
		if _, err := s.Run(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if !s.Tx().Open {
		t.Error("typed BEGIN not tracked")
	}
	if _, err := s.Run(ctx, "END"); err != nil || s.Tx().Open || name() != "c" {
		t.Errorf("END: %v %v %q", err, s.Tx().Open, name())
	}
	// Cancelling a long write inside a transaction: the badge follows what
	// SQLite actually did.
	s.SetManualCommit(true)
	s.Run(ctx, "UPDATE users SET name = 'w' WHERE id = 2")
	cctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	_, err := s.Run(cctx, "INSERT INTO logs SELECT 'x', x FROM (WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c) SELECT x FROM c)")
	cancel()
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("want cancelled, got %v", err)
	}
	if s.Tx().Open != !s.autocommit() {
		t.Errorf("badge open=%v, sqlite autocommit=%v", s.Tx().Open, s.autocommit())
	}
	s.Rollback(ctx)
	if _, err := s.Run(ctx, "SELECT 1"); err != nil {
		t.Errorf("connection unusable after cancel: %v", err)
	}
}

func TestSQLiteEffect(t *testing.T) {
	for stmt, want := range map[string]TxEffect{
		"VACUUM": EffNoTx, "ATTACH 'x.db' AS x": EffNoTx, "DETACH x": EffNoTx, "PRAGMA foreign_keys": EffSession,
		"CREATE TABLE a (b)": EffWrite, "DROP TABLE a": EffWrite, "END": EffEnd, "BEGIN IMMEDIATE": EffBegin,
		"SELECT 1": EffRead, "DELETE FROM a": EffWrite,
	} {
		if got := Effect(SQLite, stmt); got != want {
			t.Errorf("%s: %v, want %v", stmt, got, want)
		}
	}
	if commits, _ := TxPlan(SQLite, []string{"BEGIN"}, true, false); commits != -1 {
		t.Errorf("BEGIN inside a SQLite transaction errors, it doesn't commit (commitsAt %d)", commits)
	}
	if _, noTx := TxPlan(SQLite, []string{"UPDATE a SET b = 1", "VACUUM"}, false, true); noTx != 1 {
		t.Errorf("VACUUM after an auto-begun write: noTxAt %d", noTx)
	}
}

func TestSQLiteResultSourceAndTemp(t *testing.T) {
	s := openSQLiteTest(t, sqliteFile(t, fixtureSQLite), false)
	ctx := context.Background()
	cols, err := s.ResultColumns(ctx, "main", "logs", false)
	if err != nil {
		t.Fatal(err)
	}
	src, why := ParseSource(SQLite, `SELECT rowid, * FROM [logs]`)
	if why != "" {
		t.Fatal(why)
	}
	if m, why := src.Map(SQLite, cols, []string{"rowid", "msg", "n"}); why != "" || len(m) != 3 || m[0] != 0 {
		t.Errorf("rowid, *: %v %q", m, why)
	}
	src, _ = ParseSource(SQLite, `SELECT * FROM LOGS`)
	if _, why := src.Map(SQLite, cols, []string{"msg", "n"}); !strings.Contains(why, "primary key") {
		t.Errorf("* without rowid: %q", why)
	}
	s.Run(ctx, "CREATE TEMP TABLE logs (msg TEXT)")
	if _, err := s.ResultColumns(ctx, "main", "logs", false); err == nil || !strings.Contains(err.Error(), "temporary") {
		t.Errorf("temp table not noticed: %v", err)
	}
}

const fixtureSQLiteFK = `
CREATE TABLE parent (id INTEGER PRIMARY KEY AUTOINCREMENT, code TEXT UNIQUE, note TEXT DEFAULT 'x');
CREATE TABLE child (
  id INTEGER PRIMARY KEY,
  pid INTEGER REFERENCES parent ON DELETE CASCADE,
  code TEXT,
  FOREIGN KEY (code) REFERENCES parent(code)
);
CREATE INDEX child_pid ON child(pid);
CREATE TRIGGER child_touch AFTER INSERT ON child BEGIN UPDATE parent SET note = note; SELECT 1; END;
CREATE VIEW kids AS SELECT * FROM child;
`

func TestSQLiteStructure(t *testing.T) {
	s := openSQLiteTest(t, sqliteFile(t, fixtureSQLiteFK), false)
	ctx := context.Background()
	st, err := s.Structure(ctx, "main", "child")
	if err != nil {
		t.Fatal(err)
	}
	var cols []string
	for _, c := range st.Columns {
		cols = append(cols, c.Name+":"+c.Type+":"+c.Key)
	}
	if strings.Join(cols, ",") != "id:INTEGER:PRI,pid:INTEGER:MUL,code:TEXT:" || st.Columns[0].Nullable {
		t.Errorf("columns %v (id nullable %v)", cols, st.Columns[0].Nullable)
	}
	var idx []string
	for _, in := range st.Indexes {
		idx = append(idx, in.Name+"("+strings.Join(in.Columns, ",")+")")
	}
	if strings.Join(idx, " ") != "PRIMARY(id) child_pid(pid)" {
		t.Errorf("indexes %v", idx)
	}
	if len(st.ForeignKeys) != 2 {
		t.Fatalf("fks %+v", st.ForeignKeys)
	}
	byCol := map[string]ForeignKey{}
	for _, fk := range st.ForeignKeys {
		byCol[fk.Columns[0]] = fk
	}
	if fk := byCol["pid"]; fk.RefTable != "parent" || strings.Join(fk.RefColumns, ",") != "id" || fk.OnDelete != "CASCADE" || fk.RefSchema != "main" {
		t.Errorf("pid fk %+v", fk)
	}
	if fk := byCol["code"]; strings.Join(fk.RefColumns, ",") != "code" {
		t.Errorf("code fk %+v", fk)
	}
	if len(st.Triggers) != 1 || st.Triggers[0].Name != "child_touch" || st.Triggers[0].Timing != "AFTER" || st.Triggers[0].Event != "INSERT" {
		t.Errorf("triggers %+v", st.Triggers)
	}
	if !strings.HasPrefix(st.CreateSQL, "CREATE TABLE child") || st.IsView {
		t.Errorf("create %q", st.CreateSQL)
	}
	p, err := s.Structure(ctx, "main", "parent")
	if err != nil {
		t.Fatal(err)
	}
	if p.Columns[0].Extra != "autoincrement" || p.Columns[1].Key != "UNI" || p.Columns[2].Default == nil || *p.Columns[2].Default != "'x'" {
		t.Errorf("parent columns %+v", p.Columns)
	}
	if v, err := s.Structure(ctx, "main", "kids"); err != nil || !v.IsView || !strings.HasPrefix(v.CreateSQL, "CREATE VIEW kids") {
		t.Errorf("view %+v %v", v, err)
	}
	refs, err := s.ReferencedBy(ctx, "main", "parent")
	if err != nil || len(refs) != 2 || refs[0].Table != "child" {
		t.Fatalf("refs %+v %v", refs, err)
	}
	// The trigger body (with its own semicolons) was one statement.
	if r, err := s.Run(ctx, "INSERT INTO parent (code) VALUES ('p')"); err != nil || r.Affected != 1 {
		t.Errorf("insert %v %v", r, err)
	}
	if r, err := s.Run(ctx, "INSERT INTO child (pid, code) VALUES (1, 'p')"); err != nil || r.Affected != 1 {
		t.Errorf("insert child: %+v %v", r, err)
	}
}

// ---- review fixes ----

func TestSQLiteReadOnlyAttach(t *testing.T) {
	p := sqliteFile(t, fixtureSQLite)
	s := openSQLiteTest(t, p, true)
	ctx := context.Background()
	if _, err := s.Run(ctx, "ATTACH '"+p+"' AS w"); err == nil {
		s.Run(ctx, "INSERT INTO w.logs VALUES ('sneak', 9)")
	}
	var n int
	s.DB().QueryRow("SELECT count(*) FROM logs WHERE msg = 'sneak'").Scan(&n)
	if n != 0 {
		t.Error("read-only bypassed through ATTACH")
	}
	other := filepath.Join(t.TempDir(), "new.db")
	s.Run(ctx, "ATTACH '"+other+"' AS x")
	if _, err := os.Stat(other); err == nil {
		t.Error("ATTACH on a read-only connection created a file")
	}
}

func TestSQLiteSplitTriggerCase(t *testing.T) {
	src := "CREATE TRIGGER tr BEFORE INSERT ON x BEGIN SELECT CASE WHEN new.a<0 THEN RAISE(ABORT,'neg') END; END; SELECT 1;;"
	got := Split(SQLite, src)
	if len(got) != 2 || !strings.HasSuffix(got[0].Text, "END; END") {
		t.Errorf("split: %+v", got)
	}
	s := openSQLiteTest(t, sqliteFile(t, fixtureSQLite), false)
	if _, err := s.Run(context.Background(), "SELECT 1;;"); err != nil {
		t.Errorf("SELECT 1;; : %v", err)
	}
}

func TestSQLiteStructureEdges(t *testing.T) {
	s := openSQLiteTest(t, sqliteFile(t, `
CREATE TABLE Users (id INTEGER PRIMARY KEY, name TEXT);
CREATE INDEX users_lower ON Users(lower(name));
CREATE TABLE pk2 (b TEXT, a TEXT, PRIMARY KEY (a, b));
CREATE TABLE ref2 (x TEXT, y TEXT, FOREIGN KEY (x, y) REFERENCES PK2);
CREATE TABLE noKey (v TEXT);
CREATE TRIGGER noKey AFTER INSERT ON noKey BEGIN SELECT 1; END;
`), false)
	ctx := context.Background()
	st, err := s.Structure(ctx, "main", "Users")
	if err != nil {
		t.Fatalf("expression index: %v", err)
	}
	if len(st.Indexes) != 2 || st.Indexes[1].Columns[0] != "<expression>" {
		t.Errorf("indexes %+v", st.Indexes)
	}
	if cols, _ := s.Columns(ctx, "main", "users"); len(cols) != 2 {
		t.Errorf("table name matched case-sensitively: %+v", cols)
	}
	r, err := s.Structure(ctx, "main", "ref2")
	if err != nil || strings.Join(r.ForeignKeys[0].RefColumns, ",") != "a,b" {
		t.Errorf("fk to a composite key: %+v %v", r.ForeignKeys, err)
	}
	if cols, _ := s.Columns(ctx, "main", "noKey"); len(cols) != 2 || !cols[0].Rowid {
		t.Errorf("trigger named like its table hid the rowid key: %+v", cols)
	}
}

type failSink struct{ n int }

func (f *failSink) Columns([]string) error { return nil }
func (f *failSink) Row([]Value) error {
	f.n++
	if f.n > 1 {
		return errors.New("disk full")
	}
	return nil
}

func TestSQLiteSinkError(t *testing.T) {
	s := openSQLiteTest(t, sqliteFile(t, fixtureSQLite), false)
	_, err := s.Stream(context.Background(), "SELECT * FROM logs", &failSink{})
	if err == nil || errors.Is(err, ErrCancelled) || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("sink error reported as %v", err)
	}
}

func TestSQLiteInfLiteral(t *testing.T) {
	for v, want := range map[string]string{"+Inf": "9e999", "-Inf": "-9e999", "1.5": "1.5"} {
		if got := SQLite.QuoteLiteral(Value{Raw: []byte(v), Kind: 'f'}); got != want {
			t.Errorf("%s: %s", v, got)
		}
	}
}

func TestSQLiteTimeoutLostNotice(t *testing.T) {
	p := sqliteFile(t, fixtureSQLite)
	s := openSQLiteTest(t, p, false)
	ctx := context.Background()
	s.SetManualCommit(true)
	if _, err := s.Run(ctx, "UPDATE logs SET n = 5 WHERE rowid = 1"); err != nil {
		t.Fatal(err)
	}
	// An interrupted write makes SQLite roll the whole transaction back.
	big := Statement{SQL: "INSERT INTO logs SELECT 'x', x FROM (WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c) SELECT x FROM c)", Kind: ChangeInsert}
	cctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	err := s.ApplyInEditor(cctx, []Statement{big}, true)
	cancel()
	if err == nil {
		t.Fatal("no error")
	}
	if st := s.Tx(); st.Open || st.Lost == "" {
		t.Errorf("transaction rolled back by SQLite without a notice: %+v", st)
	}
}
