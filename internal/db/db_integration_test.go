//go:build integration

package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mattlibera/omasql/internal/config"
)

type server struct {
	name    string
	port    int
	mariadb bool
}

var servers = []server{{"mysql", 33306, false}, {"mariadb", 33307, true}}

func open(t *testing.T, s server, env string) *Session {
	t.Helper()
	c := config.Connection{ID: s.name, Transport: config.TCP, Host: "127.0.0.1", Port: s.port, User: "root", Database: "fixture", SSL: "preferred", Env: env}
	tg, _ := ResolveTarget(context.Background(), c, Deps{})
	sess, err := Open(context.Background(), c, "omasql", tg)
	if err != nil {
		t.Fatalf("%s: %v", s.name, err)
	}
	t.Cleanup(func() { sess.Close() })
	return sess
}

func TestOpenAndReadOnly(t *testing.T) {
	for _, s := range servers {
		sess := open(t, s, "local")
		if sess.Info().IsMariaDB != s.mariadb {
			t.Errorf("%s: IsMariaDB=%v version=%s", s.name, sess.Info().IsMariaDB, sess.Info().ServerVersion)
		}
		ro := open(t, s, "production")
		if !ro.Info().ReadOnly {
			t.Errorf("%s: production not read-only", s.name)
		}
		if _, err := ro.DB().Exec("CREATE TABLE fixture.should_fail (i int)"); err == nil {
			ro.DB().Exec("DROP TABLE fixture.should_fail")
		}
		// DDL is not blocked by transaction_read_only; DML is.
		if _, err := ro.DB().Exec("UPDATE fixture.users SET name = name WHERE id = 1"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "read") {
			t.Errorf("%s: write on read-only session: %v", s.name, err)
		}
		// Toggling: writes work on the successor, and back again.
		rw, err := ro.WithReadOnly(context.Background(), false)
		if err != nil {
			t.Fatal(err)
		}
		ro.Release()
		if _, err := rw.DB().Exec("UPDATE fixture.users SET name = name WHERE id = 1"); err != nil || rw.Info().ReadOnly {
			t.Errorf("%s: writable successor: %v", s.name, err)
		}
		ro2, err := rw.WithReadOnly(context.Background(), true)
		if err != nil {
			t.Fatal(err)
		}
		rw.Release()
		if _, err := ro2.DB().Exec("UPDATE fixture.users SET name = name WHERE id = 1"); err == nil || !ro2.Info().ReadOnly {
			t.Errorf("%s: back to read-only should block writes", s.name)
		}
		ro2.Close()
	}
}

func TestSchema(t *testing.T) {
	ctx := context.Background()
	for _, s := range servers {
		sess := open(t, s, "local")
		dbs, _ := sess.Databases(ctx)
		if !contains(dbs, "fixture") || !contains(dbs, "fixture_b") || contains(dbs, "mysql") {
			t.Errorf("%s dbs: %v", s.name, dbs)
		}
		tables, _ := sess.Tables(ctx, "fixture")
		kinds := map[string]string{}
		for _, tb := range tables {
			kinds[tb.Name] = tb.Kind
		}
		if kinds["active_users"] != "view" || kinds["users"] != "table" || kinds["we`ird name"] != "table" {
			t.Errorf("%s tables: %v", s.name, kinds)
		}
		cols, _ := sess.Columns(ctx, "fixture", "order_items")
		if pk := PrimaryKey(cols); len(pk) != 2 || pk[0] != "order_id" {
			t.Errorf("%s pk: %v", s.name, pk)
		}
	}
}

func TestPaging(t *testing.T) {
	ctx := context.Background()
	for _, s := range servers {
		sess := open(t, s, "local")
		cols, _ := sess.Columns(ctx, "fixture", "users")
		req := PageRequest{DB: "fixture", Table: "users", Columns: cols, Limit: 100}
		var sizes []int
		for {
			p, err := sess.FetchPage(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			sizes = append(sizes, len(p.Rows))
			if p.Rows[0][2].Null != (len(sizes) == 1) && len(sizes) == 1 {
				t.Errorf("row 1 name should be NULL")
			}
			if len(sizes) == 1 {
				if string(p.Rows[1][2].Raw) != "NULL" || p.Rows[1][2].Null {
					t.Errorf("row 2 should be the string NULL")
				}
				if p.Rows[2][2].Null || len(p.Rows[2][2].Raw) != 0 {
					t.Errorf("row 3 should be empty string")
				}
				if !p.Rows[4][4].Binary || len(p.Rows[4][4].Raw) != 3072 {
					t.Errorf("row 5 avatar: binary=%v len=%d", p.Rows[4][4].Binary, len(p.Rows[4][4].Raw))
				}
			}
			if !p.HasMore {
				break
			}
			req.After = PKValues(cols, p.Rows[len(p.Rows)-1])
		}
		if len(sizes) != 3 || sizes[2] != 50 {
			t.Errorf("%s sizes %v", s.name, sizes)
		}
		last, _ := sess.FetchPage(ctx, PageRequest{DB: "fixture", Table: "users", Columns: cols, Limit: 100, Last: true})
		if string(last.Rows[len(last.Rows)-1][0].Raw) != "250" {
			t.Errorf("last page ends with %s", last.Rows[len(last.Rows)-1][0].Raw)
		}
		if !last.HasMore || string(last.Rows[0][0].Raw) != "151" {
			t.Errorf("last page should start at 151 and have rows before: %s %v", last.Rows[0][0].Raw, last.HasMore)
		}
		prev, _ := sess.FetchPage(ctx, PageRequest{DB: "fixture", Table: "users", Columns: cols, Limit: 100, Before: PKValues(cols, last.Rows[0])})
		if string(prev.Rows[0][0].Raw) != "51" || string(prev.Rows[99][0].Raw) != "150" || !prev.HasMore {
			t.Errorf("before page: %s..%s", prev.Rows[0][0].Raw, prev.Rows[99][0].Raw)
		}
		wc, _ := sess.Columns(ctx, "fixture", "we`ird name")
		if p, err := sess.FetchPage(ctx, PageRequest{DB: "fixture", Table: "we`ird name", Columns: wc, Limit: 10}); err != nil || len(p.Rows) != 3 {
			t.Errorf("odd identifiers: %v", err)
		}
		ac, _ := sess.Columns(ctx, "fixture", "audit_log")
		p1, _ := sess.FetchPage(ctx, PageRequest{DB: "fixture", Table: "audit_log", Columns: ac, Limit: 20})
		p2, _ := sess.FetchPage(ctx, PageRequest{DB: "fixture", Table: "audit_log", Columns: ac, Limit: 20, Offset: 20})
		if p1.Keyset || !p1.HasMore || len(p2.Rows) != 10 || p2.HasMore {
			t.Errorf("offset paging: %d %v %d", len(p1.Rows), p1.HasMore, len(p2.Rows))
		}
	}
}

func TestPagingSortAndFilter(t *testing.T) {
	ctx := context.Background()
	for _, s := range servers {
		sess := open(t, s, "local")
		cols, _ := sess.Columns(ctx, "fixture", "users")
		base := PageRequest{DB: "fixture", Table: "users", Columns: cols, Limit: 37,
			Where: "id > 10 -- comment must not eat the ORDER BY", Sort: "email", Desc: true}

		var want []string
		r, err := sess.Run(ctx, "SELECT id FROM fixture.users WHERE id > 10 ORDER BY email DESC, id DESC")
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range r.Rows {
			want = append(want, string(row[0].Raw))
		}

		// Forward from the first page.
		var got []string
		req := base
		for {
			p, err := sess.FetchPage(ctx, req)
			if err != nil {
				t.Fatalf("%s: %v", s.name, err)
			}
			if !p.Keyset {
				t.Fatal("email is NOT NULL: keyset expected")
			}
			for _, row := range p.Rows {
				got = append(got, string(row[0].Raw))
			}
			if !p.HasMore {
				break
			}
			req.After = KeyValues(req, p.Rows[len(p.Rows)-1])
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s forward: got %d rows, want %d", s.name, len(got), len(want))
		}

		// Backward from the last page.
		got = nil
		req = base
		req.Last = true
		for {
			p, err := sess.FetchPage(ctx, req)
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
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s backward: got %d rows, want %d", s.name, len(got), len(want))
		}

		// Nullable sort column: offset paging, NULLs first.
		p, err := sess.FetchPage(ctx, PageRequest{DB: "fixture", Table: "users", Columns: cols, Limit: 5, Sort: "name"})
		if err != nil || p.Keyset || !p.Rows[0][2].Null {
			t.Errorf("%s nullable sort: %v keyset=%v", s.name, err, p.Keyset)
		}
		// A bad filter is a normal error.
		if _, err := sess.FetchPage(ctx, PageRequest{DB: "fixture", Table: "users", Columns: cols, Limit: 5, Where: "nope = 1"}); err == nil {
			t.Errorf("%s: bad filter should error", s.name)
		}
	}
}

func TestUseDatabase(t *testing.T) {
	ctx := context.Background()
	for _, s := range servers {
		sess := open(t, s, "local")
		sess.Use("fixture_b")
		r, err := sess.Run(ctx, "SELECT count(*) FROM t")
		if err != nil || len(r.Rows) != 1 {
			t.Errorf("%s: USE fixture_b: %v", s.name, err)
		}
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func TestRunAndCancel(t *testing.T) {
	ctx := context.Background()
	for _, s := range servers {
		sess := open(t, s, "local")
		r, err := sess.Run(ctx, "select id, name from fixture.users where id <= 3 order by id")
		if err != nil || !r.HasRows || len(r.Rows) != 3 || r.Columns[1] != "name" {
			t.Fatalf("%s select: %+v %v", s.name, r, err)
		}
		r, err = sess.Run(ctx, "select * from fixture.users a join fixture.users b limit 5000")
		if err != nil || !r.Truncated || len(r.Rows) != MaxResultRows {
			t.Fatalf("%s truncation: %d %v %v", s.name, len(r.Rows), r.Truncated, err)
		}
		r, err = sess.Run(ctx, "update fixture.users set name = name where id = 1")
		if err != nil || r.HasRows {
			t.Fatalf("%s exec: %+v %v", s.name, r, err)
		}
		cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		start := time.Now()
		_, err = sess.Run(cctx, "select sleep(10)")
		cancel()
		if !errors.Is(err, ErrCancelled) {
			t.Errorf("%s: cancelled sleep should report ErrCancelled, got %v", s.name, err)
		}
		// SLEEP() returns 1 when killed rather than erroring on some servers.
		if time.Since(start) > 3*time.Second {
			t.Fatalf("%s cancel took %v (%v)", s.name, time.Since(start), err)
		}
		// session still usable afterwards
		if _, err := sess.Run(ctx, "select 1"); err != nil {
			t.Fatalf("%s after cancel: %v", s.name, err)
		}
		log := sess.Log()
		if len(log) == 0 || !strings.Contains(log[len(log)-1].SQL, "select 1") {
			t.Fatalf("%s log: %v", s.name, log)
		}
		found := false
		for _, e := range log {
			if strings.HasPrefix(e.SQL, "KILL QUERY") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: KILL QUERY not logged", s.name)
		}
		rs, err := sess.RunAll(ctx, "select 1; select 2; select nope_col from fixture.users")
		if err == nil || len(rs) != 2 || string(rs[1].Rows[0][0].Raw) != "2" {
			t.Errorf("%s RunAll: %d %v", s.name, len(rs), err)
		}
		cols, err := sess.SchemaColumns(ctx, "fixture")
		if err != nil || len(cols["order_items"]) != 3 || cols["users"][0] != "id" {
			t.Errorf("%s SchemaColumns: %v %v", s.name, cols, err)
		}
	}
}

func TestApplyChanges(t *testing.T) {
	ctx := context.Background()
	for _, s := range servers {
		sess := open(t, s, "local")
		sess.Run(ctx, "CREATE TABLE IF NOT EXISTS fixture.edit_t (id INT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(20), note VARCHAR(20) DEFAULT 'dflt')")
		sess.Run(ctx, "TRUNCATE fixture.edit_t")
		sess.Run(ctx, "INSERT INTO fixture.edit_t (id, name) VALUES (1,'a'),(2,'b'),(3,'c')")
		cols, _ := sess.Columns(ctx, "fixture", "edit_t")
		stmts, _ := BuildChanges(MySQL, "fixture", "edit_t", cols, []RowChange{
			{Kind: ChangeUpdate, PK: []Value{v("1")}, Set: map[int]Value{1: v("a")}}, // same value still matches
			{Kind: ChangeUpdate, PK: []Value{v("2")}, Set: map[int]Value{1: v("B2"), 2: {Null: true}}},
			{Kind: ChangeDelete, PK: []Value{v("3")}},
			{Kind: ChangeInsert, Set: map[int]Value{0: {Default: true}, 1: v("new"), 2: {Default: true}}},
		})
		if err := sess.ApplyChanges(ctx, stmts); err != nil {
			t.Fatalf("%s apply: %v", s.name, err)
		}
		r, _ := sess.Run(ctx, "SELECT id, name, COALESCE(note,'<null>') FROM fixture.edit_t ORDER BY id")
		var got []string
		for _, row := range r.Rows {
			got = append(got, string(row[0].Raw)+":"+string(row[1].Raw)+":"+string(row[2].Raw))
		}
		if strings.Join(got, " ") != "1:a:dflt 2:B2:<null> 4:new:dflt" {
			t.Errorf("%s after apply: %v", s.name, got)
		}
		// a vanished row rolls the whole batch back
		stmts, _ = BuildChanges(MySQL, "fixture", "edit_t", cols, []RowChange{
			{Kind: ChangeUpdate, PK: []Value{v("1")}, Set: map[int]Value{1: v("changed")}},
			{Kind: ChangeDelete, PK: []Value{v("99")}},
		})
		err := sess.ApplyChanges(ctx, stmts)
		if err == nil || !strings.Contains(err.Error(), "nothing was saved") {
			t.Errorf("%s missing row: %v", s.name, err)
		}
		r, _ = sess.Run(ctx, "SELECT name FROM fixture.edit_t WHERE id = 1")
		if string(r.Rows[0][0].Raw) != "a" {
			t.Errorf("%s rollback failed: %s", s.name, r.Rows[0][0].Raw)
		}
		sess.Run(ctx, "DROP TABLE fixture.edit_t")
	}
}

func TestStructure(t *testing.T) {
	ctx := context.Background()
	for _, s := range servers {
		sess := open(t, s, "local")
		st, err := sess.Structure(ctx, "fixture", "orders")
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if len(st.Columns) != 4 || st.Columns[2].Comment != "gross" || *st.Columns[3].Default != "new" && *st.Columns[3].Default != "'new'" {
			t.Errorf("%s columns: %+v", s.name, st.Columns)
		}
		if len(st.Indexes) < 2 || st.Indexes[0].Name != "PRIMARY" {
			t.Errorf("%s indexes: %+v", s.name, st.Indexes)
		}
		found := false
		for _, in := range st.Indexes {
			if in.Name == "orders_status_user" && in.Unique && len(in.Columns) == 2 {
				found = true
			}
		}
		if !found {
			t.Errorf("%s unique index missing: %+v", s.name, st.Indexes)
		}
		if len(st.ForeignKeys) != 1 || st.ForeignKeys[0].RefTable != "users" || st.ForeignKeys[0].RefSchema != "fixture" || st.ForeignKeys[0].OnDelete != "CASCADE" {
			t.Errorf("%s fks: %+v", s.name, st.ForeignKeys)
		}
		if x, err := sess.Structure(ctx, "fixture_b", "refs"); err != nil || len(x.ForeignKeys) != 1 ||
			x.ForeignKeys[0].RefSchema != "fixture" || x.ForeignKeys[0].RefTable != "users" {
			t.Errorf("%s cross-database fk: %+v %v", s.name, x, err)
		}
		if len(st.Triggers) != 1 || st.Triggers[0].Timing != "BEFORE" {
			t.Errorf("%s triggers: %+v", s.name, st.Triggers)
		}
		if !strings.HasPrefix(st.CreateSQL, "CREATE TABLE `orders`") {
			t.Errorf("%s create: %s", s.name, st.CreateSQL)
		}
		v, err := sess.Structure(ctx, "fixture", "active_users")
		if err != nil || !v.IsView || !strings.Contains(v.CreateSQL, "VIEW") {
			t.Errorf("%s view: %v %+v", s.name, err, v)
		}
	}
}

func TestProcessesAndKill(t *testing.T) {
	ctx := context.Background()
	for _, s := range servers {
		sess := open(t, s, "local")
		other := open(t, s, "local")
		done := make(chan error, 1)
		go func() { _, err := other.Run(ctx, "select sleep(5) as napping"); done <- err }()
		var id int64
		for i := 0; i < 50 && id == 0; i++ {
			time.Sleep(50 * time.Millisecond)
			r, err := sess.Processes(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range r.Rows {
				if strings.Contains(string(row[7].Raw), "napping") {
					fmt.Sscan(string(row[0].Raw), &id)
				}
			}
		}
		if id == 0 {
			t.Fatalf("%s: sleeping query not listed", s.name)
		}
		start := time.Now()
		if err := sess.Kill(ctx, id, false); err != nil {
			t.Fatalf("%s kill: %v", s.name, err)
		}
		<-done
		if time.Since(start) > 3*time.Second {
			t.Errorf("%s: kill did not stop the query", s.name)
		}
	}
}

type countSink struct {
	n, failAt int
}

func (c *countSink) Columns([]string) error { return nil }
func (c *countSink) Row([]Value) error {
	c.n++
	if c.failAt > 0 && c.n == c.failAt {
		return errors.New("pipe closed")
	}
	return nil
}

func TestStream(t *testing.T) {
	ctx := context.Background()
	sessions := map[string]*Session{"pg": openPGTest(t, "local")}
	for _, s := range servers {
		sessions[s.name] = open(t, s, "local")
	}
	for name, sess := range sessions {
		q := "SELECT a.id, b.id FROM users a CROSS JOIN users b" // 62,500 rows
		if name != "pg" {
			q = "SELECT a.id, b.id FROM fixture.users a CROSS JOIN fixture.users b"
		}
		c := &countSink{}
		if _, err := sess.Stream(ctx, q, c); err != nil || c.n != 62500 {
			t.Errorf("%s: streamed %d: %v", name, c.n, err)
		}
		c = &countSink{failAt: 10}
		if _, err := sess.Stream(ctx, q, c); err == nil || err.Error() != "pipe closed" || c.n != 10 {
			t.Errorf("%s: sink error: %d %v", name, c.n, err)
		}
		if r, err := sess.Run(ctx, "SELECT 1"); err != nil || len(r.Rows) != 1 {
			t.Errorf("%s: session unusable after a stopped stream: %v", name, err)
		}
	}
}

func TestReferencedBy(t *testing.T) {
	ctx := context.Background()
	for _, s := range servers {
		sess := open(t, s, "local")
		refs, err := sess.ReferencedBy(ctx, "fixture", "users")
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		got := fmt.Sprint(refs)
		if got != "[{orders_user_fk fixture orders [user_id] [id]} {refs_user_fk fixture_b refs [user_id] [id]}]" {
			t.Errorf("%s: %s", s.name, got)
		}
		if refs, err := sess.ReferencedBy(ctx, "fixture", "audit_log"); err != nil || len(refs) != 0 {
			t.Errorf("%s audit_log: %v %v", s.name, refs, err)
		}
	}
}
