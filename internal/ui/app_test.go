package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mattlibera/omasql/internal/config"
	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/docker"
	"github.com/mattlibera/omasql/internal/keymap"
	"github.com/mattlibera/omasql/internal/notify"
	"github.com/mattlibera/omasql/internal/secrets"
	"github.com/mattlibera/omasql/internal/theme"
)

// ---- fakes ----

type fakeSession struct {
	rows      int
	ran       []string
	applied   []db.Statement
	procCalls int
	killed    []string
	reqs      []db.PageRequest
	released  bool
	readOnly  bool
	used      string
	streamed  []string
	fks       map[string][]db.ForeignKey // per table; nil = the default fk_x
	refs      map[string][]db.Reference  // per table
	structs   int

	manual    bool
	manualSet []bool
	tx        db.TxState
	commits   int
	commitErr error
	rollbacks int
	alive     int
	dropTx    bool // the next TxAlive finds the connection gone
	pg        bool
	lite      bool
	closed    bool

	selects   map[string]db.Result // SELECT results by statement text
	inEditor  []db.Statement       // ApplyInEditor batches
	applyErr  error
	colsAsked []string
}

func (f *fakeSession) ResultColumns(ctx context.Context, database, table string, qualified bool) ([]db.Column, error) {
	f.colsAsked = append(f.colsAsked, database+"."+table)
	return f.Columns(ctx, database, table)
}

func (f *fakeSession) ApplyInEditor(_ context.Context, stmts []db.Statement, join bool) error {
	if f.applyErr != nil {
		return f.applyErr
	}
	if !join {
		f.applied = append(f.applied, stmts...)
		return nil
	}
	if !f.tx.Open {
		f.tx = db.TxState{Open: true, Since: time.Now()}
	}
	for _, st := range stmts {
		f.inEditor = append(f.inEditor, st)
		f.tx.Writes = append(f.tx.Writes, db.TxWrite{SQL: st.Display, Affected: 1})
	}
	return nil
}

func (f *fakeSession) SetManualCommit(on bool) { f.manual = on; f.manualSet = append(f.manualSet, on) }
func (f *fakeSession) Tx() db.TxState {
	st := f.tx
	f.tx.Lost = ""
	return st
}
func (f *fakeSession) Commit(context.Context) (bool, error) {
	f.commits++
	rb := f.tx.Failed
	f.tx = db.TxState{}
	return rb, f.commitErr
}
func (f *fakeSession) Rollback(context.Context) error {
	f.rollbacks++
	f.tx = db.TxState{}
	return nil
}
func (f *fakeSession) TxAlive(context.Context) error {
	f.alive++
	if f.dropTx && f.tx.Open {
		f.tx = db.TxState{Lost: "the transaction was lost (connection closed by the server)"}
	}
	return nil
}

// trackTx mimics db.Session's transaction tracking for a statement that ran.
func (f *fakeSession) trackTx(stmt string, affected int64, err error) {
	switch eff := db.Effect(db.MySQL, stmt); {
	case err != nil:
	case eff == db.EffBegin:
		f.tx = db.TxState{Open: true, Since: time.Now()}
	case eff == db.EffEnd || eff == db.EffImplicitCommit:
		f.tx = db.TxState{}
	case eff == db.EffWrite:
		if f.manual && !f.tx.Open {
			f.tx = db.TxState{Open: true, Since: time.Now()}
		}
		if f.tx.Open {
			f.tx.Writes = append(f.tx.Writes, db.TxWrite{SQL: stmt, Affected: affected})
		}
	}
}

func (f *fakeSession) Structure(_ context.Context, database, table string) (*db.Structure, error) {
	f.structs++
	if f.fks != nil {
		return &db.Structure{ForeignKeys: f.fks[table]}, nil
	}
	d := "0"
	return &db.Structure{
		Columns:     []db.ColumnInfo{{Name: "id", Type: "int", Key: "PRI", Extra: "auto_increment"}, {Name: "name", Type: "varchar(255)", Nullable: true, Default: &d}},
		Indexes:     []db.Index{{Name: "PRIMARY", Unique: true, Type: "BTREE", Columns: []string{"id"}}},
		ForeignKeys: []db.ForeignKey{{Name: "fk_x", Columns: []string{"name"}, RefTable: "other", RefColumns: []string{"n"}, OnUpdate: "RESTRICT", OnDelete: "CASCADE"}},
		CreateSQL:   "CREATE TABLE `" + table + "` (\n  `id` int NOT NULL\n)",
	}, nil
}

func (f *fakeSession) ReferencedBy(_ context.Context, database, table string) ([]db.Reference, error) {
	f.structs++
	return f.refs[table], nil
}

func (f *fakeSession) Processes(context.Context) (db.Result, error) {
	f.procCalls++
	return db.Result{HasRows: true, Columns: []string{"ID", "USER", "HOST", "DB", "COMMAND", "TIME", "STATE", "INFO"},
		Rows: [][]db.Value{
			{{Raw: []byte("7")}, {Raw: []byte("app")}, {Raw: []byte("h")}, {Raw: []byte("app")}, {Raw: []byte("Query")}, {Raw: []byte("42")}, {Raw: []byte("User sleep")}, {Raw: []byte("select sleep(100)")}},
			{{Raw: []byte("9")}, {Raw: []byte("root")}, {Raw: []byte("h")}, {Null: true}, {Raw: []byte("Sleep")}, {Raw: []byte("3")}, {Raw: []byte("")}, {Null: true}},
		}}, nil
}

func (f *fakeSession) Kill(_ context.Context, id int64, conn bool) error {
	f.killed = append(f.killed, fmt.Sprintf("%d:%v", id, conn))
	return nil
}

func (f *fakeSession) ApplyChanges(ctx context.Context, stmts []db.Statement) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.applied = append(f.applied, stmts...)
	return nil
}

func (f *fakeSession) Run(ctx context.Context, stmt string) (db.Result, error) {
	r, err := f.run(ctx, stmt)
	f.trackTx(stmt, r.Affected, err)
	return r, err
}

func (f *fakeSession) run(_ context.Context, stmt string) (db.Result, error) {
	f.ran = append(f.ran, stmt)
	if r, ok := f.selects[strings.TrimSpace(stmt)]; ok {
		r.SQL, r.Database = stmt, f.used
		return r, nil
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(stmt)), "select") {
		return db.Result{SQL: stmt, HasRows: true, Columns: []string{"n"}, Rows: [][]db.Value{{{Raw: []byte("42")}}}}, nil
	}
	if strings.Contains(stmt, "boom") {
		return db.Result{}, errors.New("syntax error near boom")
	}
	return db.Result{SQL: stmt, Affected: 3}, nil
}

func (f *fakeSession) RunAll(ctx context.Context, src string) ([]db.Result, error) {
	var out []db.Result
	for _, st := range db.SplitStatements(src) {
		r, err := f.Run(ctx, st.Text)
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (f *fakeSession) SchemaColumns(context.Context, string) (map[string][]string, error) {
	return map[string][]string{"users": {"id", "name"}, "orders": {"id", "total"}}, nil
}

func (f *fakeSession) Log() []db.LogEntry {
	var out []db.LogEntry
	for _, s := range f.ran {
		out = append(out, db.LogEntry{SQL: s})
	}
	return out
}

func (f *fakeSession) Info() db.Info {
	i := db.Info{ServerVersion: "8.4.0", Target: "tcp fake"}
	if f.pg {
		i.Dialect = db.Postgres
	}
	if f.lite {
		i.Dialect, i.ServerVersion, i.Target = db.SQLite, "SQLite 3.54.1", "file /data/app.sqlite"
	}
	return i
}
func (f *fakeSession) Databases(context.Context) ([]string, error) {
	return []string{"app", "other"}, nil
}
func (f *fakeSession) Tables(_ context.Context, d string) ([]db.Table, error) {
	if f.rows == 0 {
		f.rows = 250
	}
	return []db.Table{{Name: "users", Kind: "table", ApproxRows: 250}, {Name: "v_active", Kind: "view"}, {Name: "orders", Kind: "table", ApproxRows: 12000}}, nil
}
func (f *fakeSession) Columns(context.Context, string, string) ([]db.Column, error) {
	return []db.Column{{Name: "id", PK: true, Type: "int"}, {Name: "name", Nullable: true, Type: "varchar(255)"}}, nil
}

// FetchPage simulates keyset paging over ids 1..f.rows.
func (f *fakeSession) FetchPage(_ context.Context, r db.PageRequest) (db.Page, error) {
	f.reqs = append(f.reqs, r)
	lo, hi, desc := 1, f.rows, false
	if r.After != nil {
		fmt.Sscan(string(r.After[0].Raw), &lo)
		lo++
	}
	if r.Before != nil {
		fmt.Sscan(string(r.Before[0].Raw), &hi)
		hi--
		desc = true
	}
	if r.Last {
		desc = true
	}
	var ids []int
	if desc {
		for i := hi; i >= lo && len(ids) <= r.Limit; i-- {
			ids = append([]int{i}, ids...)
		}
	} else {
		for i := lo; i <= hi && len(ids) <= r.Limit; i++ {
			ids = append(ids, i)
		}
	}
	p := db.Page{Keyset: true}
	if len(ids) > r.Limit {
		p.HasMore = true
		if desc {
			ids = ids[1:]
		} else {
			ids = ids[:r.Limit]
		}
	}
	for _, id := range ids {
		p.Rows = append(p.Rows, []db.Value{{Raw: []byte(fmt.Sprint(id))}, {Raw: []byte(fmt.Sprintf("user %d", id))}})
	}
	return p, nil
}
func (f *fakeSession) Close() error   { f.closed = true; return nil }
func (f *fakeSession) Release() error { f.released = true; return nil }
func (f *fakeSession) Use(db string)  { f.used = db }
func (f *fakeSession) Stream(ctx context.Context, stmt string, sink db.RowSink) (db.Result, error) {
	f.streamed = append(f.streamed, stmt)
	sink.Columns([]string{"id", "name"})
	for i := 1; i <= f.rows; i++ {
		if err := sink.Row([]db.Value{{Raw: []byte(fmt.Sprint(i))}, {Raw: []byte(fmt.Sprintf("user %d", i))}}); err != nil {
			return db.Result{}, err
		}
	}
	return db.Result{HasRows: true}, nil
}

type fakeBackend struct {
	containers []docker.Container
	savedConns []config.Connection
	sess       *fakeSession
	conns      []config.Connection
	pwErr      error
	connectErr []error
	connects   []string
	saved      map[string]string
	started    []string
}

func (b *fakeBackend) Connections() ([]config.Connection, error) { return b.conns, nil }
func (b *fakeBackend) Password(context.Context, config.Connection) (string, error) {
	return "", b.pwErr
}
func (b *fakeBackend) SavePassword(id, pw string) error {
	if b.saved == nil {
		b.saved = map[string]string{}
	}
	b.saved[id] = pw
	return nil
}
func (b *fakeBackend) Connect(_ context.Context, c config.Connection, pw string) (Session, error) {
	b.connects = append(b.connects, pw)
	if len(b.connectErr) > 0 {
		err := b.connectErr[0]
		b.connectErr = b.connectErr[1:]
		if err != nil {
			return nil, err
		}
	}
	b.sess = &fakeSession{rows: 250, lite: c.IsSQLite()}
	return b.sess, nil
}
func (b *fakeBackend) SetReadOnly(_ context.Context, s Session, ro bool) (Session, error) {
	n := &fakeSession{rows: s.(*fakeSession).rows, readOnly: ro}
	b.sess = n
	return n, nil
}
func (b *fakeBackend) StartContainer(_ context.Context, id string) error {
	b.started = append(b.started, id)
	return nil
}
func (b *fakeBackend) Discover(_ context.Context, saved []config.Connection) ([]config.Connection, error) {
	return discovered(b.containers, saved), nil
}
func (b *fakeBackend) SaveConnection(c config.Connection) error {
	c = SavableConnection(c)
	c.Ephemeral = false
	b.savedConns = append(b.savedConns, c)
	b.conns = append(b.conns, c)
	return nil
}
func (b *fakeBackend) ConnectionsPath() string      { return "/dev/null" }
func (b *fakeBackend) EnsureConnectionsFile() error { return nil }

// ---- driver ----

type driver struct {
	t *testing.T
	m Model
}

func init() {
	processTick = func(int) tea.Cmd { return nil }
	txTick = func() tea.Cmd { return nil }
}

func newDriver(t *testing.T, be *fakeBackend) *driver {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := New(Options{Backend: be, Keymap: keymap.Defaults(), Palette: theme.ANSI()})
	d := &driver{t: t, m: m}
	d.send(tea.WindowSizeMsg{Width: 120, Height: 40})
	d.run(m.loadConns())
	return d
}

// run executes a command and feeds the resulting messages back, recursively,
// skipping ticks' delays.
func (d *driver) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	switch msg := msg.(type) {
	case nil:
	case tea.BatchMsg:
		for _, c := range msg {
			d.run(c)
		}
	default:
		d.send(msg)
	}
}

func (d *driver) send(msg tea.Msg) {
	m, cmd := d.m.Update(msg)
	d.m = m.(Model)
	if cmd != nil {
		if _, isTick := msg.(tea.WindowSizeMsg); !isTick {
			d.run(cmd)
		}
	}
}

func key(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "space":
		return tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	}
	if strings.HasPrefix(s, "ctrl+") {
		return tea.KeyPressMsg{Code: []rune(s[5:])[0], Mod: tea.ModCtrl}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

func (d *driver) keys(ks ...string) {
	for _, k := range ks {
		d.send(key(k))
	}
}

func (d *driver) view() string { return ansi.Strip(d.m.render()) }

func conns() []config.Connection {
	return []config.Connection{
		{ID: "local", Name: "Local", Transport: config.TCP, Password: "keyring", Env: "local", Database: "app"},
		{ID: "prod", Name: "Prod", Transport: config.Docker, Password: "none", Env: "production", Color: "red"},
	}
}

// ---- tests ----

func TestFocusCycling(t *testing.T) {
	d := newDriver(t, &fakeBackend{conns: conns()})
	order := []int{}
	for i := 0; i < 3; i++ {
		d.keys("l")
		order = append(order, d.m.focus)
	}
	if fmt.Sprint(order) != "[2 3 1]" {
		t.Fatalf("l ring should skip the main view: %v", order)
	}
	d.keys("h")
	if d.m.focus != panelQuery {
		t.Fatalf("h from 1 should wrap to 3, got %d", d.m.focus)
	}
	d.keys("2")
	if d.m.focus != panelTables {
		t.Fatal("2")
	}
	d.keys("0", "esc")
	if d.m.focus != panelTables {
		t.Fatal("esc from main should return to last side panel")
	}
}

func TestMainViewKeepsHJKL(t *testing.T) {
	d := newDriver(t, &fakeBackend{conns: conns()})
	d.keys("j", "space", "enter") // connect prod, enter first table
	if d.m.focus != panelMain {
		t.Fatal("enter on a table should focus the main view")
	}
	d.keys("l", "h", "l")
	if d.m.focus != panelMain || d.m.grid.col != 1 {
		t.Fatalf("h/l should move cells in the grid: focus=%d col=%d", d.m.focus, d.m.grid.col)
	}
	d.keys("esc")
	if d.m.focus != panelTables {
		t.Fatal("esc leaves the grid")
	}
}

func TestConnectKeyringMissPromptsThenSaves(t *testing.T) {
	be := &fakeBackend{conns: conns(), pwErr: secrets.ErrNeedsPrompt}
	d := newDriver(t, be)
	d.keys("space")
	if d.m.modal != modalPassword {
		t.Fatal("expected password prompt")
	}
	d.keys("h", "u", "n", "t", "e", "r", "2", "enter")
	if len(be.connects) != 1 || be.connects[0] != "hunter2" {
		t.Fatalf("connects: %v", be.connects)
	}
	if be.saved["local"] != "hunter2" {
		t.Fatal("password not saved after successful connect")
	}
	if !strings.Contains(d.view(), "Local") || d.m.focus != panelTables {
		t.Fatal("should be connected with tables focused")
	}
}

func TestConnectFailureDoesNotSavePassword(t *testing.T) {
	be := &fakeBackend{conns: conns(), pwErr: secrets.ErrNeedsPrompt, connectErr: []error{errors.New("access denied")}}
	d := newDriver(t, be)
	d.keys("space", "x", "enter")
	if len(be.saved) != 0 {
		t.Fatal("saved a failing password")
	}
	if d.m.modal != modalError || !strings.Contains(d.view(), "access denied") {
		t.Fatal("expected error modal")
	}
}

func TestConnectDockerStoppedOffersStart(t *testing.T) {
	be := &fakeBackend{conns: conns(), connectErr: []error{&docker.StoppedError{ID: "abc", Name: "db"}}}
	d := newDriver(t, be)
	d.keys("j", "space")
	if d.m.modal != modalConfirmStart || !strings.Contains(d.view(), "db is stopped") {
		t.Fatal("expected start prompt")
	}
	d.keys("y")
	if len(be.started) != 1 || be.started[0] != "abc" || len(be.connects) != 2 {
		t.Fatalf("started=%v connects=%d", be.started, len(be.connects))
	}
	if !strings.Contains(d.view(), "PRODUCTION · RO") {
		t.Fatal("production badge missing")
	}
}

func TestTablesAndPaging(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space") // prod, password none
	v := d.view()
	if !strings.Contains(v, "Tables: app") || !strings.Contains(v, "v_active") {
		t.Fatalf("tables not shown:\n%s", v)
	}
	// views listed after tables
	if strings.Index(v, "v_active") < strings.Index(v, "orders") {
		t.Fatal("views should come after tables")
	}
	d.keys("space") // open users
	if d.m.focus != panelMain {
		t.Fatal("space should focus main")
	}
	d.m.grid.limit = 100
	d.keys("R")
	if !strings.Contains(d.view(), "rows 1–100") {
		t.Fatalf("first page:\n%s", d.view())
	}
	d.keys(".", ".")
	if !strings.Contains(d.view(), "rows 201–250") || d.m.grid.hasNext {
		t.Fatalf("third page:\n%s", d.m.grid.status(d.m.st))
	}
	d.keys(",")
	if !strings.Contains(d.view(), "rows 101–200") {
		t.Fatal("prev page: " + ansi.Strip(d.m.grid.status(d.m.st)))
	}
	d.keys(">")
	if string(d.m.grid.rows[len(d.m.grid.rows)-1][0].Raw) != "250" || d.m.grid.cur != 99 {
		t.Fatal("last page")
	}
	d.keys(",")
	if string(d.m.grid.rows[0][0].Raw) != "51" {
		t.Fatalf("prev from last starts at %s", d.m.grid.rows[0][0].Raw)
	}
	d.keys("<")
	if !strings.Contains(d.view(), "rows 1–100") {
		t.Fatal("first page again")
	}
	d.keys("G")
	if d.m.grid.cur != 99 {
		t.Fatal("G")
	}
	d.keys("g", "g")
	if d.m.grid.cur != 0 {
		t.Fatal("gg")
	}
	d.keys("enter")
	if d.m.modal != modalRecord || !strings.Contains(d.view(), "user 1") {
		t.Fatal("record view")
	}
}

func TestStaleResponseIgnored(t *testing.T) {
	d := newDriver(t, &fakeBackend{conns: conns()})
	d.keys("j", "space")
	d.m.grid.reset("app", "users", 0)
	old := d.m.grid.seq
	d.m.grid.reset("app", "orders", 0)
	d.send(colsMsg{seq: old, cols: []db.Column{{Name: "stale"}}})
	if d.m.grid.cols != nil {
		t.Fatal("stale columns applied")
	}
}

func TestHelpShowsReboundKey(t *testing.T) {
	km := keymap.Defaults()
	km.Merge(map[string]map[string]string{"universal": {"quit": "ctrl+q"}})
	m := New(Options{Backend: &fakeBackend{}, Keymap: km, Palette: theme.ANSI()})
	d := &driver{t: t, m: m}
	d.send(tea.WindowSizeMsg{Width: 120, Height: 40})
	d.keys("?")
	if !strings.Contains(d.view(), "ctrl+q") {
		t.Fatal("help should list rebound key")
	}
	if !strings.Contains(d.view(), "ctrl+q quit") {
		t.Fatal("footer should show rebound key")
	}
}

func TestScreenModes(t *testing.T) {
	d := newDriver(t, &fakeBackend{conns: conns()})
	d.keys("0", "+", "+")
	if strings.Contains(d.view(), "[1] Connections") {
		t.Fatal("full screen should hide side panels")
	}
	d.keys("+")
	if !strings.Contains(d.view(), "[1] Connections") {
		t.Fatal("back to normal")
	}
}

func TestFilter(t *testing.T) {
	d := newDriver(t, &fakeBackend{conns: conns()})
	d.keys("/", "p", "r", "enter")
	if i := d.m.connList.selected(); i != 1 {
		t.Fatalf("filter selected %d", i)
	}
}

func TestEveryLineFitsWidth(t *testing.T) {
	d := newDriver(t, &fakeBackend{conns: conns()})
	d.keys("j", "space", "space")
	for i, l := range strings.Split(d.m.render(), "\n") {
		if w := ansi.StringWidth(l); w != 120 {
			t.Fatalf("line %d width %d: %q", i, w, ansi.Strip(l))
		}
	}
}

func TestCellRendering(t *testing.T) {
	st := theme.NewStyles(theme.ANSI())
	cases := []struct {
		v    db.Value
		want string
	}{
		{db.Value{Null: true}, "NULL"},
		{db.Value{Raw: []byte("NULL")}, "NULL"},
		{db.Value{Raw: []byte("")}, ""},
		{db.Value{Raw: make([]byte, 3072), Binary: true}, "<blob 3 KB>"},
		{db.Value{Raw: []byte{0xde, 0xad}, Binary: true}, "0xdead"},
		{db.Value{Raw: []byte("a\nb\tc")}, "a↵b→c"},
	}
	for _, c := range cases {
		if got := CellText(c.v); got != c.want {
			t.Errorf("CellText = %q want %q", got, c.want)
		}
	}
	if RenderCell(st, db.Value{Null: true}, 6) == RenderCell(st, db.Value{Raw: []byte("NULL")}, 6) {
		t.Error("NULL and 'NULL' must render differently")
	}
	wide := RenderCell(st, db.Value{Raw: []byte("山田 太郎 🍣")}, 6)
	if w := ansi.StringWidth(wide); w != 6 || !strings.HasSuffix(ansi.Strip(wide), "…") {
		t.Errorf("wide: %q width %d", ansi.Strip(wide), w)
	}
}

func (d *driver) typeText(s string) {
	for _, r := range s {
		if r == ' ' {
			d.send(key("space"))
			continue
		}
		d.send(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func TestNewQueryRunsStatementUnderCursor(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("space") // connect local
	d.keys("n")     // new query for selected table
	if d.m.focus != panelMain || d.m.mainTab != mainQuery {
		t.Fatal("n should open the query editor")
	}
	if !strings.Contains(d.m.q.ed.Text(), "FROM `users`") {
		t.Fatalf("prefill: %q", d.m.q.ed.Text())
	}
	d.keys("enter")
	if len(be.sess.ran) != 1 || !strings.Contains(be.sess.ran[0], "FROM `users`") {
		t.Fatalf("ran: %v", be.sess.ran)
	}
	if !strings.Contains(d.view(), "42") || !strings.Contains(d.view(), "1 rows") {
		t.Fatalf("result not shown:\n%s", d.view())
	}
	// history recorded and listed in panel [3]
	d.keys("3", "]")
	if d.m.q3Tab != q3History || len(d.m.histList.items) != 1 {
		t.Fatalf("history: tab=%d items=%d", d.m.q3Tab, len(d.m.histList.items))
	}
}

func TestEditorKeysDoNotTriggerGlobals(t *testing.T) {
	d := newDriver(t, &fakeBackend{conns: conns()})
	d.keys("j", "space", "3", "n") // empty buffer, starts in insert mode
	d.keys("esc")
	_, cmd := d.m.Update(key("q"))
	if cmd != nil {
		if _, quit := cmd().(tea.QuitMsg); quit {
			t.Fatal("q in the editor must not quit")
		}
	}
	d.keys("i")
	d.typeText("select 1")
	d.keys("esc")
	if d.m.q.ed.Text() != "select 1" || d.m.focus != panelMain {
		t.Fatalf("editor text %q focus %d", d.m.q.ed.Text(), d.m.focus)
	}
	d.keys("esc")
	if d.m.focus == panelMain {
		t.Fatal("esc in normal mode should leave the editor")
	}
}

func TestDestructiveConfirmLocal(t *testing.T) {
	be := &fakeBackend{conns: conns(), pwErr: secrets.ErrNeedsPrompt}
	d := newDriver(t, be)
	d.keys("space", "enter", ":")
	d.typeText("delete from users")
	d.keys("enter")
	if d.m.modal != modalConfirmSQL || !strings.Contains(d.view(), "DELETE without WHERE") {
		t.Fatalf("expected confirm:\n%s", d.view())
	}
	d.keys("n")
	if len(be.sess.ran) != 0 {
		t.Fatal("ran after n")
	}
	d.keys(":")
	d.typeText("delete from users")
	d.keys("enter", "y")
	if len(be.sess.ran) != 1 || !strings.Contains(d.view(), "3 rows affected") {
		t.Fatalf("ran %v\n%s", be.sess.ran, d.view())
	}
}

func TestDestructiveConfirmProductionNeedsName(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space", ":") // prod, database "app" chosen by fake
	d.typeText("drop table users")
	d.keys("enter")
	if d.m.modal != modalConfirmSQL || !strings.Contains(d.view(), "Type app") {
		t.Fatalf("expected typed confirmation:\n%s", d.view())
	}
	d.typeText("ap")
	d.keys("enter")
	if len(be.sess.ran) != 0 {
		t.Fatal("ran with wrong confirmation")
	}
	d.keys(":")
	d.typeText("drop table users")
	d.keys("enter")
	d.typeText("app")
	d.keys("enter")
	if len(be.sess.ran) != 1 {
		t.Fatal("did not run with correct confirmation")
	}
}

func TestSaveQueryAndCommandLog(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space", "n", "ctrl+s")
	if d.m.modal != modalSaveName {
		t.Fatal("ctrl+s on an unsaved buffer should ask for a name")
	}
	d.typeText("daily")
	d.keys("enter")
	if d.m.q.name != "daily" || len(d.m.savedList.items) != 1 {
		t.Fatalf("saved: %q %d", d.m.q.name, len(d.m.savedList.items))
	}
	d.keys("enter", "@")
	if d.m.modal != modalLog || !strings.Contains(d.view(), "FROM `users`") {
		t.Fatalf("log:\n%s", d.view())
	}
}

func TestRunAllAndErrors(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space", "n", "d", "G", "d", "d", "i")
	d.typeText("update t set a=1 where id=1;")
	d.keys("enter")
	d.typeText("select 1")
	d.keys("esc", "ctrl+x")
	if len(be.sess.ran) != 2 || !strings.Contains(d.view(), "42") {
		t.Fatalf("run all: %v", be.sess.ran)
	}
	d.keys(":")
	d.typeText("update boom set x=1 where 1")
	d.keys("enter")
	if !strings.Contains(d.view(), "syntax error near boom") {
		t.Fatalf("error not shown:\n%s", d.view())
	}
}

func TestMultipleResultsAndExplain(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space", "3", "n")
	d.typeText("select 1;")
	d.keys("enter")
	d.typeText("update t set a=1 where id=1;")
	d.keys("enter")
	d.typeText("select 2")
	d.keys("esc", "ctrl+x")
	if len(d.m.q.results) != 3 || d.m.q.resIdx != 2 || !strings.Contains(d.view(), "result 3/3") {
		t.Fatalf("results %d idx %d\n%s", len(d.m.q.results), d.m.q.resIdx, d.view())
	}
	d.keys("tab", ",")
	if d.m.q.resIdx != 1 || !strings.Contains(d.view(), "3 rows affected") {
		t.Fatalf("prev result: %d\n%s", d.m.q.resIdx, d.view())
	}
	d.keys("tab", "ctrl+e")
	if last := be.sess.ran[len(be.sess.ran)-1]; last != "EXPLAIN select 2" {
		t.Fatalf("explain ran %q", last)
	}
	// visual selection runs only the selection
	d.keys("g", "g", "V", "enter")
	if last := be.sess.ran[len(be.sess.ran)-1]; last != "select 1" {
		t.Fatalf("visual run ran %q", last)
	}
	// completion uses loaded schema
	if len(d.m.schema.columns["orders"]) != 2 {
		t.Fatal("schema columns not loaded")
	}
}

func TestScreenPagingFlowsAcrossPages(t *testing.T) {
	d := newDriver(t, &fakeBackend{conns: conns()})
	d.keys("j", "space", "space") // connect prod, open users
	d.m.grid.limit = 100
	d.keys("R")
	h := d.m.grid.viewH
	if h == 0 {
		t.Fatal("viewH not set")
	}
	d.keys("ctrl+f")
	if d.m.grid.cur != h {
		t.Fatalf("ctrl+f moved to %d, want %d", d.m.grid.cur, h)
	}
	for i := 0; i < 20 && d.m.grid.start == 0; i++ {
		d.keys("ctrl+f")
	}
	if d.m.grid.start != 100 || d.m.grid.cur != 0 {
		t.Fatalf("ctrl+f at the last row should load the next page: start=%d cur=%d", d.m.grid.start, d.m.grid.cur)
	}
	d.keys("ctrl+b")
	if d.m.grid.start != 0 || d.m.grid.cur != 99 {
		t.Fatalf("ctrl+b at the first row should load the previous page: start=%d cur=%d", d.m.grid.start, d.m.grid.cur)
	}
	d.keys("ctrl+b")
	if d.m.grid.cur != 99-h {
		t.Fatalf("ctrl+b scrolls a screen: cur=%d", d.m.grid.cur)
	}
}

func (d *driver) clearInput() {
	for i := 0; i < 40; i++ {
		d.send(key("backspace"))
	}
}

func openUsersLocal(t *testing.T) (*driver, *fakeBackend) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("space", "space") // connect local, open users (first table)
	if d.m.grid.table != "users" || d.m.focus != panelMain {
		t.Fatalf("expected users grid, got %q focus %d", d.m.grid.table, d.m.focus)
	}
	return d, be
}

func TestEditStageAndCommit(t *testing.T) {
	d, be := openUsersLocal(t)
	d.keys("l", "i")
	if d.m.modal != modalCellEdit {
		t.Fatal("i should open the cell editor")
	}
	d.clearInput()
	d.typeText("Ada")
	d.keys("enter")
	if d.m.grid.pending() != 1 || string(d.m.grid.cell(0, 1).Raw) != "Ada" {
		t.Fatalf("edit not staged: %d", d.m.grid.pending())
	}
	d.keys("j", "d", "d") // delete row 2
	d.keys("o")           // new row at the end
	if d.m.grid.pending() != 3 || !d.m.grid.newRow[len(d.m.grid.rows)-1] {
		t.Fatalf("pending %d", d.m.grid.pending())
	}
	d.keys(".")
	if d.m.grid.start != 0 || !strings.Contains(d.view(), "before paging") {
		t.Fatal("paging must be blocked while changes are staged")
	}
	d.keys("z")
	if d.m.grid.pending() != 2 {
		t.Fatalf("undo: %d", d.m.grid.pending())
	}
	d.keys("ctrl+z")
	if d.m.grid.pending() != 3 {
		t.Fatalf("redo: %d", d.m.grid.pending())
	}
	d.keys("c")
	v := d.view()
	if d.m.modal != modalCommit || !strings.Contains(v, "UPDATE `app`.`users` SET `name` = 'Ada' WHERE `id` = '1'") ||
		!strings.Contains(v, "DELETE FROM `app`.`users` WHERE `id` = '2'") || !strings.Contains(v, "INSERT INTO `app`.`users` () VALUES ();") {
		t.Fatalf("review:\n%s", v)
	}
	d.keys("y")
	if len(be.sess.applied) != 3 || d.m.grid.pending() != 0 {
		t.Fatalf("applied %d, pending %d", len(be.sess.applied), d.m.grid.pending())
	}
}

func TestDiscardRemovesNewRows(t *testing.T) {
	d, _ := openUsersLocal(t)
	n := len(d.m.grid.rows)
	d.keys("o", "O", "D", "y")
	if len(d.m.grid.rows) != n || d.m.grid.pending() != 0 {
		t.Fatalf("rows %d (want %d) pending %d", len(d.m.grid.rows), n, d.m.grid.pending())
	}
}

func TestEditingBlocked(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space", "space") // prod: read-only
	d.keys("i")
	if d.m.modal == modalCellEdit || !strings.Contains(d.view(), "read-only") {
		t.Fatalf("prod edit should be blocked:\n%s", d.view())
	}
	// views are read-only
	d2, _ := openUsersLocal(t)
	d2.keys("esc", "j", "j", "space") // third item is the view v_active
	d2.keys("o")
	if d2.m.grid.pending() != 0 || !strings.Contains(d2.view(), "views are read-only") {
		t.Fatalf("view edit should be blocked:\n%s", d2.view())
	}
}

func TestQuitAndSwitchGuarded(t *testing.T) {
	d, _ := openUsersLocal(t)
	d.keys("o", "esc", "j")
	if d.m.grid.table != "users" || !strings.Contains(d.view(), "before switching tables") {
		t.Fatal("moving to another table must not drop staged changes")
	}
	d.keys("q")
	if d.m.modal != modalConfirmQuit {
		t.Fatal("quit with staged changes should ask")
	}
	d.keys("n")
	if d.m.modal != modalNone || d.m.grid.pending() != 1 {
		t.Fatal("n keeps changes")
	}
}

func TestSelectionDeleteAndCopyFormats(t *testing.T) {
	d, _ := openUsersLocal(t)
	d.keys("v", "j", "j", "d")
	if d.m.grid.pending() != 3 {
		t.Fatalf("range delete: %d", d.m.grid.pending())
	}
	g := &d.m.grid
	g.rows[0][1] = db.Value{Null: true}
	if got := rowsJSON(g, []int{0}); !strings.Contains(got, `"name": null`) || !strings.Contains(got, `"id": "1"`) {
		t.Fatalf("json: %s", got)
	}
	if got := rowsInsert(db.MySQL, g, []int{0, 1}); !strings.HasPrefix(got, "INSERT INTO `users` (`id`, `name`) VALUES\n  ('1', NULL),") {
		t.Fatalf("insert: %s", got)
	}
	if got := rowsMarkdown(g, []int{1}); !strings.Contains(got, "| id | name |") {
		t.Fatalf("md: %s", got)
	}
	d.keys("x")
	if d.m.modal != modalMenu || !strings.Contains(d.view(), "Set NULL") {
		t.Fatalf("menu:\n%s", d.view())
	}
}

func TestStructureTab(t *testing.T) {
	d, _ := openUsersLocal(t)
	d.keys("]")
	if d.m.mainTab != mainStructure {
		t.Fatalf("] should go to Structure, got %d", d.m.mainTab)
	}
	v := d.view()
	for _, want := range []string{"Columns", "auto_increment", "Indexes", "PRIMARY", "Foreign keys", "→ other(n)", "on delete cascade", "CREATE TABLE `users`"} {
		if !strings.Contains(v, want) {
			t.Fatalf("missing %q:\n%s", want, v)
		}
	}
	// switching tables while on Structure reloads it for the new table
	d.keys("esc", "j", "space")
	if d.m.mainTab != mainStructure || !strings.Contains(d.view(), "CREATE TABLE `orders`") {
		t.Fatalf("structure did not follow the table:\n%s", d.view())
	}
	d.keys("]", "]", "]")
	if d.m.mainTab != mainData {
		t.Fatalf("tabs should cycle back to Data, got %d", d.m.mainTab)
	}
}

func TestProcessesTab(t *testing.T) {
	d, be := openUsersLocal(t)
	d.keys("[") // Data → Processes (wraps backwards)
	if d.m.mainTab != mainProcesses {
		t.Fatalf("[ from Data should wrap to Processes, got %d", d.m.mainTab)
	}
	if len(d.m.pl.g.rows) != 2 || !strings.Contains(d.view(), "2 threads") {
		t.Fatalf("process list:\n%s", d.view())
	}
	calls := be.sess.procCalls
	d.send(processTickMsg{seq: d.m.pl.seq})
	if be.sess.procCalls != calls+1 {
		t.Fatal("tick should refresh the list")
	}
	d.keys("d")
	if d.m.modal != modalMenu || !strings.Contains(d.view(), "KILL QUERY 7") {
		t.Fatalf("kill menu:\n%s", d.view())
	}
	d.keys("q")
	if len(be.sess.killed) != 1 || be.sess.killed[0] != "7:false" {
		t.Fatalf("killed %v", be.sess.killed)
	}
	// leaving the tab stops the refresh loop
	d.keys("]")
	calls = be.sess.procCalls
	d.send(processTickMsg{seq: d.m.pl.seq})
	if be.sess.procCalls != calls {
		t.Fatal("refresh should stop when the tab is hidden")
	}
}

func TestDockerDiscovery(t *testing.T) {
	be := &fakeBackend{conns: conns(), containers: []docker.Container{
		{ID: "c1", Name: "sockeye-db-1", Image: "mysql:8.0", State: "running",
			Labels: map[string]string{"com.docker.compose.project": "sockeye", "com.docker.compose.service": "db"},
			Env:    []string{"MYSQL_ROOT_PASSWORD=s3cret", "MYSQL_DATABASE=homestead"}},
	}}
	d := newDriver(t, be)
	d.run(d.m.discover())
	all := d.m.allConns()
	if len(all) != 3 || !all[2].Ephemeral || all[2].ID != "sockeye-db" || all[2].Secret != "s3cret" {
		t.Fatalf("discovered: %+v", all)
	}
	if !strings.Contains(d.view(), "sockeye-db-1") || !strings.Contains(d.view(), "unsaved docker") {
		t.Fatalf("not listed:\n%s", d.view())
	}
	d.keys("j", "j")
	if !strings.Contains(d.view(), "s save") {
		t.Fatal("save hint missing for a discovered connection")
	}
	d.keys("s")
	if len(be.savedConns) != 1 || be.savedConns[0].SavePassword != "cmd:docker exec sockeye-db-1 printenv MYSQL_ROOT_PASSWORD" {
		t.Fatalf("saved: %+v", be.savedConns)
	}
	// a saved tcp connection to the published port also covers a container
	pub := []docker.Container{{ID: "m", Name: "maria", Image: "mariadb:11", State: "running",
		Ports: []docker.PortBinding{{ContainerPort: 3306, HostIP: "0.0.0.0", HostPort: 33307}}}}
	if got := discovered(pub, []config.Connection{{ID: "x", Transport: config.TCP, Host: "127.0.0.1", Port: 33307}}); len(got) != 0 {
		t.Fatalf("published-port tcp connection should cover the container: %+v", got)
	}
	// once saved, it is no longer offered as discovered
	d.run(d.m.discover())
	if n := len(d.m.discovered); n != 0 {
		t.Fatalf("still discovered after save: %d", n)
	}
	// connecting to a discovered entry uses the inline password, no prompt
	be2 := &fakeBackend{containers: be.containers}
	d2 := newDriver(t, be2)
	d2.run(d2.m.discover())
	d2.keys("space")
	if d2.m.modal == modalPassword || be2.sess == nil {
		t.Fatal("discovered connection should connect without prompting")
	}
}

func TestProjectConnection(t *testing.T) {
	be := &fakeBackend{}
	proj := config.Connection{ID: "project:shop", Name: "shop (.env)", Group: "Project", Transport: config.TCP,
		Host: "127.0.0.1", Port: 3306, User: "sail", Password: "inline", Secret: "pw", SavePassword: "keyring", Ephemeral: true, Env: "local"}
	m := New(Options{Backend: be, Keymap: keymap.Defaults(), Palette: theme.ANSI(), Extra: []config.Connection{proj}, InitialConnection: "project:shop"})
	d := &driver{t: t, m: m}
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	d.send(tea.WindowSizeMsg{Width: 120, Height: 40})
	d.run(m.loadConns())
	if d.m.active == nil || d.m.active.ID != "project:shop" || be.sess == nil {
		t.Fatal("omasql . should connect to the project connection straight away")
	}
	d.keys("1", "s")
	if len(be.savedConns) != 1 || be.savedConns[0].ID != "shop" || be.savedConns[0].Name != "shop" {
		t.Fatalf("saved %+v", be.savedConns)
	}
	if len(d.m.extra) != 0 || d.m.active.ID != "shop" {
		t.Fatalf("after save: extra=%d active=%s", len(d.m.extra), d.m.active.ID)
	}
}

type fakeNotifier struct {
	addr       string
	active, ok bool
	sent       []notify.Note
}

func (f *fakeNotifier) Window(context.Context) (string, bool, bool) { return f.addr, f.active, f.ok }
func (f *fakeNotifier) Send(_ context.Context, n notify.Note) error {
	f.sent = append(f.sent, n)
	return nil
}

func notifyDriver(t *testing.T, nf *fakeNotifier, after time.Duration) *driver {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	be := &fakeBackend{conns: conns()}
	m := New(Options{Backend: be, Keymap: keymap.Defaults(), Palette: theme.ANSI(), Notifier: nf, NotifyAfter: after})
	d := &driver{t: t, m: m}
	d.send(tea.WindowSizeMsg{Width: 120, Height: 40})
	d.run(m.loadConns())
	d.keys("space") // connect local
	return d
}

func runOneLiner(d *driver, sql string) {
	d.keys(":")
	d.typeText(sql)
	d.keys("enter")
}

func TestNotifyWhenUnfocused(t *testing.T) {
	nf := &fakeNotifier{addr: "0xw", ok: true}
	d := notifyDriver(t, nf, time.Nanosecond)
	d.send(tea.BlurMsg{})
	runOneLiner(d, "select 1")
	if len(nf.sent) != 1 {
		t.Fatalf("sent %d", len(nf.sent))
	}
	n := nf.sent[0]
	if n.Title != "Query finished" || n.Failed || n.Window != "0xw" || !strings.Contains(n.Body, "1 rows") || !strings.Contains(n.Body, "select 1") {
		t.Fatalf("%+v", n)
	}
	runOneLiner(d, "update boom set x=1 where 1")
	if n := nf.sent[1]; n.Title != "Query failed" || !n.Failed || !strings.Contains(n.Body, "syntax error") {
		t.Fatalf("%+v", n)
	}
}

func TestNoNotifyWhenFocusedOrFast(t *testing.T) {
	// Terminal focus events win over Hyprland's view.
	nf := &fakeNotifier{ok: true, active: false}
	d := notifyDriver(t, nf, time.Nanosecond)
	d.send(tea.FocusMsg{})
	runOneLiner(d, "select 1")
	// No focus events: fall back to Hyprland's active window.
	nf2 := &fakeNotifier{ok: true, active: true}
	d2 := notifyDriver(t, nf2, time.Nanosecond)
	runOneLiner(d2, "select 1")
	// Can't tell at all: stay quiet.
	nf3 := &fakeNotifier{}
	d3 := notifyDriver(t, nf3, time.Nanosecond)
	runOneLiner(d3, "select 1")
	// Under the threshold.
	nf4 := &fakeNotifier{ok: true}
	d4 := notifyDriver(t, nf4, time.Hour)
	d4.send(tea.BlurMsg{})
	runOneLiner(d4, "select 1")
	if len(nf.sent)+len(nf2.sent)+len(nf3.sent)+len(nf4.sent) != 0 {
		t.Fatal(len(nf.sent), len(nf2.sent), len(nf3.sent), len(nf4.sent))
	}
	// Unknown focus but Hyprland says inactive: notify.
	nf5 := &fakeNotifier{ok: true, active: false}
	runOneLiner(notifyDriver(t, nf5, time.Nanosecond), "select 1")
	if len(nf5.sent) != 1 {
		t.Fatal("hyprland fallback should notify")
	}
}

func TestFilterAndSort(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("space", "space") // local, open users
	last := func() db.PageRequest { return be.sess.reqs[len(be.sess.reqs)-1] }

	// f prefills from the cell under the cursor.
	d.keys("j", "f")
	if d.m.modal != modalFilter || d.m.input.Value() != "`id` = '2'" {
		t.Fatalf("prefill %q", d.m.input.Value())
	}
	d.keys("esc")
	if d.m.modal != modalNone || last().Where != "" {
		t.Fatal("esc should cancel")
	}
	d.keys("f")
	d.m.input.SetValue("")
	d.typeText("name like 'user 1%'")
	d.keys("enter")
	if last().Where != "name like 'user 1%'" || !strings.Contains(d.view(), "filter: name like") {
		t.Fatalf("where %q\n%s", last().Where, d.view())
	}
	// A refresh keeps it; f again shows it for editing; empty clears.
	d.keys("R")
	if last().Where == "" {
		t.Fatal("refresh dropped the filter")
	}
	d.keys("f")
	if d.m.input.Value() != "name like 'user 1%'" {
		t.Fatal(d.m.input.Value())
	}
	d.m.input.SetValue("")
	d.keys("enter")
	if last().Where != "" {
		t.Fatal("empty should clear")
	}

	// s cycles asc → desc → off on the current column.
	d.keys("l", "s")
	if last().Sort != "name" || last().Desc || !strings.Contains(d.view(), "name ▲") {
		t.Fatalf("%+v", last())
	}
	d.keys("s")
	if !last().Desc || !strings.Contains(d.view(), "name ▼") {
		t.Fatalf("%+v", last())
	}
	d.keys("s")
	if last().Sort != "" {
		t.Fatalf("%+v", last())
	}

	// Blocked while edits are staged.
	d.keys("ctrl+n", "s")
	if last().Sort != "" || !strings.Contains(d.view(), "staged") {
		t.Fatal("sort should be blocked with staged edits")
	}
}

func TestPagerContent(t *testing.T) {
	text, kind := pagerContent(db.Value{Raw: []byte(`{"a":[1,2],"b":"x"}`)}, "json")
	if kind != "json" || text != "{\n  \"a\": [\n    1,\n    2\n  ],\n  \"b\": \"x\"\n}" {
		t.Fatalf("%s %q", kind, text)
	}
	if _, kind := pagerContent(db.Value{Raw: []byte(`{not json`)}, "text"); !strings.HasPrefix(kind, "text") {
		t.Fatal(kind)
	}
	if text, kind := pagerContent(db.Value{Raw: []byte("ab\x00"), Binary: true}, "blob"); kind != "binary · 3 B" ||
		text != "00000000  61 62 00                                          ab." {
		t.Fatalf("%s %q", kind, text)
	}
	if _, kind := pagerContent(db.Value{Null: true}, ""); kind != "null" {
		t.Fatal(kind)
	}
}

func TestPagerOpensScrollsAndCloses(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("space", "space", "l") // local, users, name column
	long := strings.Repeat("line\n", 100)
	d.m.grid.rows[0][1] = db.Value{Raw: []byte(long)}
	d.keys("K")
	if d.m.modal != modalPager || !strings.Contains(d.view(), "users.name · row 1") || !strings.Contains(d.view(), "of 101") {
		t.Fatalf("pager:\n%s", d.view())
	}
	d.keys("G")
	if d.m.pg.scroll == 0 {
		t.Fatal("G should scroll to the end")
	}
	d.keys("g", "j", "j")
	if d.m.pg.scroll != 2 {
		t.Fatal(d.m.pg.scroll)
	}
	d.keys("esc")
	if d.m.modal != modalNone {
		t.Fatal("esc should close")
	}
	// From the x menu too.
	d.keys("x", "K")
	if d.m.modal != modalPager {
		t.Fatal("menu item should open the pager")
	}
	d.keys("q")
	// K in the query editor is the editor's, not the pager's.
	d.keys("3", "n")
	d.keys("esc", "K")
	if d.m.modal == modalPager {
		t.Fatal("K in the editor must not open the pager")
	}
}

func TestToggleReadOnly(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("j", "space", "space") // prod (read-only), open users
	if !strings.Contains(d.view(), "PRODUCTION · RO") {
		t.Fatal("badge")
	}
	d.keys("i")
	if !strings.Contains(d.view(), "W allows writes") {
		t.Fatalf("edit should point at W:\n%s", d.view())
	}
	first := be.sess
	// Production needs the database name typed.
	d.keys("W")
	if d.m.modal != modalConfirmWrites || !strings.Contains(d.view(), "Type app") {
		t.Fatalf("confirm:\n%s", d.view())
	}
	d.typeText("nope")
	d.keys("enter")
	if !d.m.active.IsReadOnly() || be.sess != first {
		t.Fatal("wrong confirmation must not switch")
	}
	d.keys("W")
	d.typeText("app")
	d.keys("enter")
	if d.m.active.IsReadOnly() || !first.released || d.m.sess != Session(be.sess) || be.sess.readOnly {
		t.Fatal("should be writable on a successor session")
	}
	if !strings.Contains(d.view(), "WRITES ON") {
		t.Fatalf("badge:\n%s", d.view())
	}
	d.keys("i")
	if d.m.modal != modalCellEdit {
		t.Fatal("editing should work now")
	}
	d.keys("esc")
	// Back to read-only without asking.
	d.keys("W")
	if !d.m.active.IsReadOnly() || !be.sess.readOnly || !strings.Contains(d.view(), "PRODUCTION · RO") || strings.Contains(d.view(), "WRITES ON") {
		t.Fatalf("back to RO:\n%s", d.view())
	}
}

func TestHideAndFreezeColumns(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("space", "space") // local, users (id, name)
	g := &d.m.grid
	// Freeze id, then hide name: id stays, the divider shows, h/l skip hidden.
	d.keys("x", "|")
	if g.pref().frozen != 1 || !strings.Contains(d.view(), "│") {
		t.Fatalf("freeze:\n%s", d.view())
	}
	d.keys("l", "x", "-")
	if g.hiddenCount() != 1 || g.col != 0 || strings.Contains(d.view(), "user 1") || !strings.Contains(d.view(), "1 hidden") {
		t.Fatalf("hide:\n%s", d.view())
	}
	d.keys("l")
	if g.col != 0 {
		t.Fatal("l should not land on a hidden column")
	}
	// The last visible column can't be hidden.
	d.keys("x", "-")
	if g.hiddenCount() != 1 {
		t.Fatal("hid the last column")
	}
	// Settings survive switching tables and coming back.
	d.keys("esc", "2", "j", "space", "esc", "2", "k", "space")
	if d.m.grid.hiddenCount() != 1 || d.m.grid.pref().frozen != 1 {
		t.Fatal("prefs lost across table switch")
	}
	d.keys("x", "=")
	if d.m.grid.hiddenCount() != 0 || !strings.Contains(d.view(), "user 1") {
		t.Fatal("show all")
	}
	d.keys("x", "|")
	if d.m.grid.pref().frozen != 0 {
		t.Fatal("second | should unfreeze")
	}
}

func click(x, y int) tea.MouseClickMsg {
	return tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}
}

func TestMouse(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.m.mouse = true
	d.keys("space") // connect local; focus moves to [2]
	r := d.m.panelRects()[panelTables]
	// Click the third table: selects it.
	d.send(click(r.x+5, r.y+3))
	if d.m.focus != panelTables || d.m.tableList.cursor != 2 {
		t.Fatalf("focus %d cursor %d", d.m.focus, d.m.tableList.cursor)
	}
	// Click it again: opens it in [0].
	d.send(click(r.x+5, r.y+3))
	if d.m.focus != panelMain || d.m.grid.table == "" {
		t.Fatal("second click should open the table")
	}
	// Click a cell in the grid: row 4 (y = border + header + 3), column 2.
	mr := d.m.panelRects()[panelMain]
	g := &d.m.grid
	x := mr.x + 1 + 1 + g.widths[0] + 1 + 1 // past column 0 and into column 1
	d.send(click(x, mr.y+1+1+3))
	if g.cur != 3 || g.col != 1 {
		t.Fatalf("cell: cur=%d col=%d", g.cur, g.col)
	}
	// Wheel over the grid scrolls it.
	d.send(tea.MouseWheelMsg{X: x, Y: mr.y + 5, Button: tea.MouseWheelDown})
	if g.cur != 3+wheelStep {
		t.Fatalf("wheel: cur=%d", g.cur)
	}
	// Clicking [1] focuses it.
	cr := d.m.panelRects()[panelConns]
	d.send(click(cr.x+3, cr.y))
	if d.m.focus != panelConns {
		t.Fatal("click on [1] border should focus it")
	}
	// Disabled: ignored.
	d.m.mouse = false
	d.send(click(mr.x+5, mr.y+5))
	if d.m.focus != panelConns {
		t.Fatal("mouse off should ignore clicks")
	}
}

func TestImportedConnectionsDedupAndSave(t *testing.T) {
	cnf := []config.Connection{
		{ID: "mycnf", Transport: config.TCP, Host: "127.0.0.1", Port: 3306, User: "root"},
		{ID: "mycnf-prod", Transport: config.TCP, Host: "db.prod", Port: 3306, User: "ro"},
	}
	saved := []config.Connection{{ID: "local", Transport: config.TCP, Host: "127.0.0.1", Port: 3306, User: "root"}}
	got := uncovered(cnf, saved)
	if len(got) != 1 || got[0].ID != "mycnf-prod" {
		t.Fatalf("%+v", got)
	}
	u, _ := config.ParseURL("mysql://app@db.example.com:3307/shop")
	if s := SavableConnection(u); s.ID != "app-db-example-com-3307-shop" {
		t.Fatal(s.ID)
	}
}

func TestWidthsDontShrinkWhilePaging(t *testing.T) {
	g := &grid{cols: []db.Column{{Name: "v"}}, limit: 2}
	g.apply(pageFirst, db.PageRequest{}, db.Page{Rows: [][]db.Value{{{Raw: []byte("a long value here")}}}, Keyset: true})
	w := g.widths[0]
	g.apply(pageNext, db.PageRequest{}, db.Page{Rows: [][]db.Value{{{Raw: []byte("x")}}}, Keyset: true})
	if g.widths[0] != w {
		t.Fatalf("shrank %d -> %d", w, g.widths[0])
	}
}

func TestExportTable(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("space", "space") // local, users
	d.m.grid.where = "id > 1"
	d.keys("x", "E")
	if d.m.modal != modalMenu || d.m.menuTitle != "Export as" {
		t.Fatal("export should offer formats")
	}
	d.keys("c")
	if d.m.modal != modalExportPath || !strings.HasSuffix(d.m.input.Value(), ".csv") || !strings.Contains(d.m.input.Value(), "users-") {
		t.Fatalf("path: %q", d.m.input.Value())
	}
	path := filepath.Join(t.TempDir(), "out", "users.csv")
	d.m.input.SetValue(path)
	d.keys("enter")
	b, err := os.ReadFile(path)
	if err != nil || strings.Count(string(b), "\n") != 251 || !strings.HasPrefix(string(b), "id,name\n1,user 1\n") {
		t.Fatalf("file: %v %q", err, string(b)[:min(40, len(b))])
	}
	q := be.sess.streamed[len(be.sess.streamed)-1]
	if !strings.Contains(q, "id > 1") || strings.Contains(q, "LIMIT") {
		t.Fatalf("query: %s", q)
	}
	if !strings.Contains(d.view(), "exported 250 rows") {
		t.Fatalf("flash:\n%s", d.view())
	}
	// The same path again: refused, file untouched.
	d.keys("x", "E", "c")
	d.m.input.SetValue(path)
	d.keys("enter")
	if d.m.modal != modalError {
		t.Fatal("existing file should be an error")
	}
}

func TestExportQueryResult(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("space")
	runOneLiner(d, "select 1")
	d.keys("x", "E", "J")
	path := filepath.Join(t.TempDir(), "r.json")
	d.m.input.SetValue(path)
	d.keys("enter")
	b, _ := os.ReadFile(path)
	if string(b) != "[\n  {\"n\": \"42\"}\n]\n" || len(be.sess.streamed) != 0 {
		t.Fatalf("%q streamed=%v", b, be.sess.streamed)
	}
}

func TestDumpRestoreArgs(t *testing.T) {
	be := &fakeBackend{conns: conns()}
	d := newDriver(t, be)
	d.keys("space", "space") // local, users in database app
	d.keys("x", "T")
	if d.m.modal != modalExportPath || !strings.Contains(d.m.input.Value(), "app-users-") || !strings.HasSuffix(d.m.input.Value(), ".sql") {
		t.Fatalf("%d %q", d.m.modal, d.m.input.Value())
	}
	got := strings.Join(d.m.dumpArgs("/x.sql"), " ")
	if got != "dump local -d app users -o /x.sql --pause" {
		t.Fatal(got)
	}
	d.keys("esc")
	d.m.ex.kind = "restore"
	if got := strings.Join(d.m.dumpArgs("/x.sql"), " "); got != "restore local /x.sql -d app --pause" {
		t.Fatal(got)
	}
	d.m.ex.kind = "dump-db"
	if got := strings.Join(d.m.dumpArgs("/x.sql"), " "); got != "dump local -d app -o /x.sql --pause" {
		t.Fatal(got)
	}
	d.m.ex = exportState{kind: "import", table: "users"}
	if got := strings.Join(d.m.dumpArgs("/u.csv"), " "); got != "import local users /u.csv -d app --pause" {
		t.Fatal(got)
	}
	d.m.ex = exportState{}
	// Restoring a missing file is refused before leaving the TUI.
	d.keys("x", "R")
	d.m.input.SetValue("/nonexistent/dump.sql")
	d.keys("enter")
	if !strings.Contains(d.view(), "no such file") {
		t.Fatalf("%s", d.view())
	}
}
