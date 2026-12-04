//go:build integration

package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mattlibera/omasql/internal/config"
)

func openPGTest(t *testing.T, env string) *Session {
	t.Helper()
	c := config.Connection{ID: "pg", Engine: config.Postgres, Transport: config.TCP, Host: "127.0.0.1", Port: 35432,
		User: "postgres", Database: "fixture", SSL: "disabled", Env: env}
	tg, _ := ResolveTarget(context.Background(), c, Deps{})
	sess, err := Open(context.Background(), c, "omasql", tg)
	if err != nil {
		t.Fatalf("postgres: %v", err)
	}
	t.Cleanup(func() { sess.Close() })
	return sess
}

func TestPGBrowse(t *testing.T) {
	ctx := context.Background()
	s := openPGTest(t, "local")
	if s.Info().DialectOf() != Postgres || !strings.HasPrefix(s.Info().ServerVersion, "PostgreSQL 17") {
		t.Fatalf("%+v", s.Info())
	}
	schemas, err := s.Databases(ctx)
	if err != nil || len(schemas) != 2 || schemas[0] != "public" || schemas[1] != "other" {
		t.Fatalf("schemas %v %v", schemas, err)
	}
	tables, _ := s.Tables(ctx, "public")
	kinds := map[string]string{}
	for _, tb := range tables {
		kinds[tb.Name] = tb.Kind
	}
	if kinds["users"] != "table" || kinds["active_users"] != "view" || kinds[`we"ird name`] != "table" {
		t.Fatalf("%v", kinds)
	}
	cols, _ := s.Columns(ctx, "public", "order_items")
	if len(PrimaryKey(cols)) != 2 {
		t.Fatalf("composite pk: %+v", cols)
	}
	sc, _ := s.SchemaColumns(ctx, "public")
	if len(sc["users"]) != 8 {
		t.Fatalf("schema columns: %v", sc["users"])
	}
}

func TestPGPagingAndValues(t *testing.T) {
	ctx := context.Background()
	s := openPGTest(t, "local")
	cols, _ := s.Columns(ctx, "public", "users")
	p, err := s.FetchPage(ctx, PageRequest{DB: "public", Table: "users", Columns: cols, Limit: 100})
	if err != nil || !p.Keyset || !p.HasMore || len(p.Rows) != 100 {
		t.Fatalf("%v %+v", err, p.HasMore)
	}
	r := p.Rows
	if !r[0][2].Null || string(r[1][2].Raw) != "NULL" || r[1][2].Null || r[2][2].Null || len(r[2][2].Raw) != 0 {
		t.Error("NULL / 'NULL' / '' must stay distinct")
	}
	if string(r[3][2].Raw) != "山田 太郎 🍣" {
		t.Errorf("unicode: %q", r[3][2].Raw)
	}
	if !r[4][4].Binary || len(r[4][4].Raw) != 3072 {
		t.Errorf("bytea: binary=%v len=%d", r[4][4].Binary, len(r[4][4].Raw))
	}
	if string(r[0][6].Raw) != "t" || string(r[0][7].Raw) != "2026-01-01 00:00:00+00" {
		t.Errorf("bool/timestamptz: %q %q", r[0][6].Raw, r[0][7].Raw)
	}
	if !strings.Contains(string(r[1][5].Raw), `"k": 1`) {
		t.Errorf("jsonb: %q", r[1][5].Raw)
	}

	// Sorted, filtered keyset walk both ways matches a plain query.
	base := PageRequest{DB: "public", Table: "users", Columns: cols, Limit: 37, Where: "id > 10 -- trailing", Sort: "email", Desc: true}
	want, _ := s.Run(ctx, "SELECT id FROM users WHERE id > 10 ORDER BY email DESC, id DESC")
	var wantIDs []string
	for _, row := range want.Rows {
		wantIDs = append(wantIDs, string(row[0].Raw))
	}
	var got []string
	req := base
	for {
		p, err := s.FetchPage(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range p.Rows {
			got = append(got, string(row[0].Raw))
		}
		if !p.HasMore {
			break
		}
		req.After = KeyValues(req, p.Rows[len(p.Rows)-1])
	}
	if strings.Join(got, ",") != strings.Join(wantIDs, ",") {
		t.Errorf("forward walk: %d vs %d", len(got), len(wantIDs))
	}
	got, req = nil, base
	req.Last = true
	for {
		p, err := s.FetchPage(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		var page []string
		for _, row := range p.Rows {
			page = append(page, string(row[0].Raw))
		}
		got = append(page, got...)
		if !p.HasMore {
			break
		}
		req = base
		req.Before = KeyValues(req, p.Rows[0])
	}
	if strings.Join(got, ",") != strings.Join(wantIDs, ",") {
		t.Errorf("backward walk: %d vs %d", len(got), len(wantIDs))
	}
	// Odd identifiers and a table without a primary key.
	wc, _ := s.Columns(ctx, "public", `we"ird name`)
	if p, err := s.FetchPage(ctx, PageRequest{DB: "public", Table: `we"ird name`, Columns: wc, Limit: 10}); err != nil || len(p.Rows) != 3 {
		t.Errorf("odd identifiers: %v", err)
	}
	ac, _ := s.Columns(ctx, "public", "audit_log")
	if p, _ := s.FetchPage(ctx, PageRequest{DB: "public", Table: "audit_log", Columns: ac, Limit: 20, Offset: 20}); p.Keyset || len(p.Rows) != 10 {
		t.Errorf("offset paging: %d", len(p.Rows))
	}
}

func TestPGRunCancelAndReadOnly(t *testing.T) {
	ctx := context.Background()
	s := openPGTest(t, "local")
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := s.Run(cctx, "SELECT pg_sleep(10)")
	if !errors.Is(err, ErrCancelled) || time.Since(start) > 3*time.Second {
		t.Fatalf("cancel: %v after %s", err, time.Since(start))
	}
	if r, err := s.Run(ctx, "SELECT 1 AS one"); err != nil || string(r.Rows[0][0].Raw) != "1" {
		t.Fatalf("session unusable after cancel: %v", err)
	}
	res, err := s.RunAll(ctx, "CREATE TEMP TABLE x (i int); INSERT INTO x VALUES (1), (2); SELECT count(*) FROM x")
	if err != nil || len(res) != 3 || res[1].Affected != 2 || string(res[2].Rows[0][0].Raw) != "2" {
		t.Fatalf("run all: %v %+v", err, res)
	}

	ro := openPGTest(t, "production")
	if _, err := ro.Run(ctx, "UPDATE users SET name = name WHERE id = 1"); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("read-only: %v", err)
	}
	rw, err := ro.WithReadOnly(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	ro.Release()
	if _, err := rw.Run(ctx, "UPDATE users SET name = name WHERE id = 1"); err != nil {
		t.Fatalf("writable successor: %v", err)
	}
	rw.Close()
}

func TestPGUseSchema(t *testing.T) {
	ctx := context.Background()
	s := openPGTest(t, "local")
	s.Use("other")
	r, err := s.Run(ctx, "SELECT v FROM t")
	if err != nil || string(r.Rows[0][0].Raw) != "x" {
		t.Fatalf("search_path: %v", err)
	}
	s.Use("public")
	if _, err := s.Run(ctx, "SELECT count(*) FROM users"); err != nil {
		t.Fatal(err)
	}
}

func TestPGApplyChanges(t *testing.T) {
	ctx := context.Background()
	s := openPGTest(t, "local")
	s.Run(ctx, "DROP TABLE IF EXISTS public.edit_t")
	s.Run(ctx, "CREATE TABLE public.edit_t (id SERIAL PRIMARY KEY, name TEXT, note TEXT DEFAULT 'dflt', n INT, b BYTEA)")
	s.Run(ctx, "INSERT INTO public.edit_t (id, name, n) VALUES (1,'a',1),(2,'b',2),(3,'c',3)")
	s.Run(ctx, "SELECT setval('edit_t_id_seq', 3)")
	defer s.Run(ctx, "DROP TABLE public.edit_t")
	cols, _ := s.Columns(ctx, "public", "edit_t")
	stmts, err := BuildChanges(Postgres, "public", "edit_t", cols, []RowChange{
		{Kind: ChangeUpdate, PK: []Value{v("1")}, Set: map[int]Value{1: v("a")}},
		{Kind: ChangeUpdate, PK: []Value{v("2")}, Set: map[int]Value{1: v("it's"), 2: {Null: true}, 3: v("42"), 4: {Raw: []byte{0, 1}, Binary: true}}},
		{Kind: ChangeDelete, PK: []Value{v("3")}},
		{Kind: ChangeInsert, Set: map[int]Value{0: {Default: true}, 1: v("new"), 2: {Default: true}, 3: v("7")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stmts[1].SQL, `"name" = $1`) || strings.Contains(stmts[1].SQL, "LIMIT") {
		t.Fatalf("pg SQL: %s", stmts[1].SQL)
	}
	if err := s.ApplyChanges(ctx, stmts); err != nil {
		t.Fatalf("apply: %v", err)
	}
	r, _ := s.Run(ctx, "SELECT id, name, COALESCE(note, '<null>'), n, encode(COALESCE(b, ''), 'hex') FROM edit_t ORDER BY id")
	var got []string
	for _, row := range r.Rows {
		var f []string
		for _, c := range row {
			f = append(f, string(c.Raw))
		}
		got = append(got, strings.Join(f, ":"))
	}
	if strings.Join(got, " ") != "1:a:dflt:1: 2:it's:<null>:42:0001 4:new:dflt:7:" {
		t.Errorf("after apply: %v", got)
	}
	stmts, _ = BuildChanges(Postgres, "public", "edit_t", cols, []RowChange{
		{Kind: ChangeUpdate, PK: []Value{v("1")}, Set: map[int]Value{1: v("changed")}},
		{Kind: ChangeDelete, PK: []Value{v("99")}},
	})
	if err := s.ApplyChanges(ctx, stmts); err == nil || !strings.Contains(err.Error(), "nothing was saved") {
		t.Errorf("missing row: %v", err)
	}
	if r, _ := s.Run(ctx, "SELECT name FROM edit_t WHERE id = 1"); string(r.Rows[0][0].Raw) != "a" {
		t.Error("rollback failed")
	}
}

func TestPGProcessesAndKill(t *testing.T) {
	ctx := context.Background()
	s := openPGTest(t, "local")
	other := openPGTest(t, "local")
	done := make(chan error, 1)
	go func() {
		_, err := other.Run(ctx, "SELECT pg_sleep(20) /* omasql-kill-me */")
		done <- err
	}()
	var pid string
	for i := 0; i < 50 && pid == ""; i++ {
		time.Sleep(100 * time.Millisecond)
		r, err := s.Processes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range r.Rows {
			if strings.Contains(string(row[7].Raw), "omasql-kill-me") {
				pid = string(row[0].Raw)
			}
		}
	}
	if pid == "" {
		t.Fatal("sleeping query not listed")
	}
	var id int64
	for _, ch := range pid {
		id = id*10 + int64(ch-'0')
	}
	if err := s.Kill(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("killed query should fail")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("kill didn't stop the query")
	}
}

func TestPGStructure(t *testing.T) {
	ctx := context.Background()
	s := openPGTest(t, "local")
	st, err := s.Structure(ctx, "public", "orders")
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for _, c := range st.Columns {
		keys[c.Name] = c.Key
	}
	if keys["id"] != "PRI" || keys["code"] != "UNI" || keys["user_id"] != "MUL" {
		t.Errorf("keys: %v", keys)
	}
	if len(st.Indexes) != 3 || !st.Indexes[0].Primary || st.Indexes[0].Type != "BTREE" {
		t.Errorf("indexes: %+v", st.Indexes)
	}
	if len(st.ForeignKeys) != 1 || st.ForeignKeys[0].RefTable != "users" || st.ForeignKeys[0].RefSchema != "public" || st.ForeignKeys[0].OnDelete != "CASCADE" {
		t.Errorf("fks: %+v", st.ForeignKeys)
	}
	x, err := s.Structure(ctx, "other", "refs")
	if err != nil || len(x.ForeignKeys) != 2 {
		t.Fatalf("cross-schema fks: %+v %v", x, err)
	}
	for _, fk := range x.ForeignKeys {
		if fk.RefSchema != "public" || (fk.RefTable != "users" && fk.RefTable != `we"ird name`) {
			t.Errorf("cross-schema fk: %+v", fk)
		}
	}
	if len(st.Triggers) != 1 || st.Triggers[0].Timing != "BEFORE" || st.Triggers[0].Event != "INSERT" {
		t.Errorf("triggers: %+v", st.Triggers)
	}
	for _, want := range []string{`CREATE TABLE "public"."orders"`, `"total" numeric(10,2) NOT NULL DEFAULT 0`,
		"PRIMARY KEY (id)", "REFERENCES users(id) ON DELETE CASCADE", "CREATE INDEX orders_user_idx", "CREATE TRIGGER orders_bi",
		`COMMENT ON COLUMN "public"."orders"."code" IS 'external order code'`} {
		if !strings.Contains(st.CreateSQL, want) {
			t.Errorf("CREATE missing %q:\n%s", want, st.CreateSQL)
		}
	}
	// Run the generated DDL into a scratch schema: it must be valid.
	s.Run(ctx, "DROP SCHEMA IF EXISTS ddl_check CASCADE")
	s.Run(ctx, "CREATE SCHEMA ddl_check")
	defer s.Run(ctx, "DROP SCHEMA ddl_check CASCADE")
	us, _ := s.Structure(ctx, "public", "users")
	ddl := strings.ReplaceAll(us.CreateSQL, `"public".`, `"ddl_check".`)
	if _, err := s.RunAll(ctx, ddl); err != nil {
		t.Errorf("generated DDL doesn't run: %v\n%s", err, ddl)
	}
	v, err := s.Structure(ctx, "public", "active_users")
	if err != nil || !v.IsView || !strings.HasPrefix(v.CreateSQL, `CREATE VIEW "public"."active_users" AS`) {
		t.Errorf("view: %v %s", err, v.CreateSQL)
	}
}

func TestPGReferencedBy(t *testing.T) {
	ctx := context.Background()
	s := openPGTest(t, "local")
	refs, err := s.ReferencedBy(ctx, "public", "users")
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || refs[0].Schema != "other" || refs[0].Table != "refs" || refs[0].Columns[0] != "user_id" ||
		refs[1].Schema != "public" || refs[1].Table != "orders" || refs[1].RefColumns[0] != "id" {
		t.Errorf("users: %+v", refs)
	}
	refs, err = s.ReferencedBy(ctx, "public", `we"ird name`)
	if err != nil || len(refs) != 1 || refs[0].Table != "refs" || refs[0].Columns[0] != "w_id" {
		t.Errorf("weird: %+v %v", refs, err)
	}
}
