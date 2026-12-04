package ui

import (
	"errors"
	"strings"
	"testing"

	"github.com/mattlibera/omasql/internal/db"
)

// usersWithFK opens users (id, name) where name references orders.code.
func usersWithFK(t *testing.T, fks ...db.ForeignKey) (*driver, *fakeBackend) {
	t.Helper()
	d, be := openUsersLocal(t)
	if len(fks) == 0 {
		fks = []db.ForeignKey{{Name: "users_order", Columns: []string{"name"}, RefTable: "orders", RefColumns: []string{"code"}}}
	}
	be.sess.fks = map[string][]db.ForeignKey{"users": fks}
	return d, be
}

func TestFKJumpAndBack(t *testing.T) {
	d, be := usersWithFK(t)
	d.keys("j", "j", "l") // row 3, name
	d.keys("g", "d")
	g := d.m.grid
	if g.table != "orders" || g.where != "`code` = 'user 3'" || g.cur != 0 || len(d.m.jumps) != 1 {
		t.Fatalf("after gd: table=%q where=%q cur=%d jumps=%d flash=%q", g.table, g.where, g.cur, len(d.m.jumps), d.m.flash)
	}
	if last := be.sess.reqs[len(be.sess.reqs)-1]; last.Table != "orders" || last.Where != g.where {
		t.Fatalf("fetched %+v", last)
	}
	if sel, _ := d.m.selectedTable(); sel.Name != "orders" {
		t.Errorf("[2] still on %q", sel.Name)
	}
	d.keys("ctrl+o")
	g = d.m.grid
	if g.table != "users" || g.where != "" || g.cur != 2 || g.col != 1 || len(d.m.jumps) != 0 {
		t.Fatalf("after ctrl+o: table=%q where=%q cur=%d col=%d jumps=%d", g.table, g.where, g.cur, g.col, len(d.m.jumps))
	}
	// The structure is fetched once per table.
	n := be.sess.structs
	d.keys("g", "d", "ctrl+o")
	if be.sess.structs != n {
		t.Errorf("foreign keys fetched again")
	}
}

func TestFKJumpBackRestoresPage(t *testing.T) {
	d, _ := usersWithFK(t)
	d.keys(".", "j", "l") // second page (ids 201..), row 2
	d.keys("g", "d", "ctrl+o")
	g := d.m.grid
	if g.cur != 1 || len(g.rows) == 0 || string(g.rows[g.cur][0].Raw) != "202" || g.start != 200 {
		t.Fatalf("back on cur=%d start=%d first=%q", g.cur, g.start, g.rows[0][0].Raw)
	}
}

func TestFKJumpComposite(t *testing.T) {
	d, _ := usersWithFK(t, db.ForeignKey{Name: "c", Columns: []string{"id", "name"}, RefTable: "orders", RefColumns: []string{"uid", "code"}})
	d.keys("l", "g", "d")
	if w := d.m.grid.where; w != "`uid` = '1' AND `code` = 'user 1'" && w != "`uid` = 1 AND `code` = 'user 1'" {
		t.Fatalf("where %q", w)
	}
}

func TestFKJumpRefusals(t *testing.T) {
	d, _ := usersWithFK(t)
	d.keys("g", "d") // id isn't an fk column
	if d.m.grid.table != "users" || !strings.Contains(d.m.flash, "id is not part of a foreign key") {
		t.Fatalf("non-fk: table=%q flash=%q", d.m.grid.table, d.m.flash)
	}
	d.keys("ctrl+o")
	if !strings.Contains(d.m.flash, "no earlier jump") {
		t.Fatalf("empty stack flash %q", d.m.flash)
	}
	d.keys("l", "ctrl+n") // stage name = NULL
	d.keys("g", "d")
	if d.m.grid.table != "users" || !strings.Contains(d.m.flash, "staged changes") {
		t.Fatalf("staged: table=%q flash=%q", d.m.grid.table, d.m.flash)
	}
	d.keys("D", "y")
	d.m.grid.rows[0][1] = db.Value{Null: true}
	d.keys("g", "d")
	if d.m.grid.table != "users" || !strings.Contains(d.m.flash, "name is NULL") {
		t.Fatalf("null: table=%q flash=%q", d.m.grid.table, d.m.flash)
	}
}

func TestFKJumpStaleLookup(t *testing.T) {
	d, _ := usersWithFK(t)
	d.keys("l")
	cmd := d.holdKey("g")
	d.run(cmd)
	cmd = d.holdKey("d") // structure lookup in flight
	d.keys("j")          // cursor moves meanwhile
	d.run(cmd)
	if d.m.grid.table != "users" {
		t.Fatalf("jumped from a stale cursor to %q", d.m.grid.table)
	}
	if _, ok := d.m.fks[fkKey("app", "users")]; !ok {
		t.Errorf("lookup not cached")
	}
}

func TestFKJumpOtherSchema(t *testing.T) {
	d, be := usersWithFK(t, db.ForeignKey{Name: "x", Columns: []string{"name"}, RefSchema: "other", RefTable: "orders", RefColumns: []string{"code"}})
	d.keys("l", "g", "d")
	if d.m.database != "other" || be.sess.used != "other" || d.m.grid.table != "orders" || d.m.grid.db != "other" {
		t.Fatalf("db=%q used=%q grid=%s.%s", d.m.database, be.sess.used, d.m.grid.db, d.m.grid.table)
	}
	d.keys("ctrl+o")
	if d.m.database != "app" || d.m.grid.table != "users" || d.m.grid.col != 1 {
		t.Fatalf("back: db=%q grid=%s col=%d", d.m.database, d.m.grid.table, d.m.grid.col)
	}
}

func TestFKJumpBackClampsCursor(t *testing.T) {
	d, be := usersWithFK(t)
	d.keys("G", "l", "g", "d") // last row of the first page (200)
	be.sess.rows = 5           // the table shrank
	d.keys("ctrl+o")
	if g := d.m.grid; g.table != "users" || g.cur >= len(g.rows) && len(g.rows) > 0 {
		t.Fatalf("cur=%d rows=%d", g.cur, len(g.rows))
	}
}

func TestFKJumpLandingDroppedOnError(t *testing.T) {
	d, be := usersWithFK(t, db.ForeignKey{Name: "x", Columns: []string{"name"}, RefSchema: "other", RefTable: "orders", RefColumns: []string{"code"}})
	d.keys("l")
	d.holdKey("g")
	_ = d.holdKey("d") // lookup
	d.hold(fkMsg{sess: d.m.sess, key: fkKey("app", "users"), seq: d.m.grid.seq, gen: d.m.grid.gen, cur: d.m.grid.cur, col: d.m.grid.col,
		fks: be.sess.fks["users"]})
	if d.m.landing == nil {
		t.Fatal("precondition: landing pending")
	}
	d.send(tablesMsg{sess: d.m.sess, err: errors.New("boom")})
	if d.m.landing != nil {
		t.Fatal("landing survived a failed table listing")
	}
}

func usersWithRefs(t *testing.T, refs ...db.Reference) (*driver, *fakeBackend) {
	t.Helper()
	d, be := openUsersLocal(t)
	be.sess.refs = map[string][]db.Reference{"users": refs}
	return d, be
}

var refOrders = db.Reference{Name: "orders_user", Schema: "app", Table: "orders", Columns: []string{"user_id"}, RefColumns: []string{"id"}}
var refOther = db.Reference{Name: "refs_user", Schema: "other", Table: "refs", Columns: []string{"user_id"}, RefColumns: []string{"id"}}

func TestFKRefsSingleJumpsDirectly(t *testing.T) {
	d, _ := usersWithRefs(t, refOrders)
	d.keys("j", "j", "g", "r")
	if g := d.m.grid; g.table != "orders" || g.where != "`user_id` = '3'" || d.m.modal != modalNone {
		t.Fatalf("table=%q where=%q modal=%d flash=%q", g.table, g.where, d.m.modal, d.m.flash)
	}
	d.keys("ctrl+o")
	if g := d.m.grid; g.table != "users" || g.cur != 2 {
		t.Fatalf("back: %q cur=%d", g.table, g.cur)
	}
}

func TestFKRefsMenu(t *testing.T) {
	d, be := usersWithRefs(t, refOrders, refOther)
	d.keys("g", "r")
	if d.m.modal != modalMenu || len(d.m.menuItems) != 2 ||
		d.m.menuItems[0].label != "orders.user_id" || d.m.menuItems[1].label != "other.refs.user_id" {
		t.Fatalf("modal=%d items=%+v", d.m.modal, d.m.menuItems)
	}
	d.keys("2")
	if d.m.database != "other" || be.sess.used != "other" || d.m.grid.table != "refs" || d.m.grid.where != "`user_id` = '1'" {
		t.Fatalf("db=%q table=%q where=%q", d.m.database, d.m.grid.table, d.m.grid.where)
	}
}

func TestFKRefsNone(t *testing.T) {
	d, _ := usersWithRefs(t)
	d.keys("g", "r")
	if d.m.grid.table != "users" || !strings.Contains(d.m.flash, "nothing references users") {
		t.Fatalf("flash %q", d.m.flash)
	}
}

func TestFKRefsStaleMenuChoice(t *testing.T) {
	d, _ := usersWithRefs(t, refOrders, refOther)
	d.keys("g", "r")
	d.m.grid.cur = 5 // the cursor moved (e.g. a reload) while the menu was open
	d.keys("1")
	if d.m.grid.table != "users" || !strings.Contains(d.m.flash, "the rows changed — press gr again") {
		t.Fatalf("table=%q flash=%q", d.m.grid.table, d.m.flash)
	}
}

func TestFKRefsComposite(t *testing.T) {
	d, _ := usersWithRefs(t, db.Reference{Name: "c", Schema: "app", Table: "orders", Columns: []string{"uid", "uname"}, RefColumns: []string{"id", "name"}})
	d.keys("g", "r")
	if w := d.m.grid.where; w != "`uid` = '1' AND `uname` = 'user 1'" {
		t.Fatalf("where %q", w)
	}
}
