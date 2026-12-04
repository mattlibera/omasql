// Package ui is the lazygit-style Bubble Tea interface.
package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/mattlibera/omasql/internal/config"
	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/docker"
	"github.com/mattlibera/omasql/internal/keymap"
	"github.com/mattlibera/omasql/internal/secrets"
	"github.com/mattlibera/omasql/internal/sshx"
	"github.com/mattlibera/omasql/internal/store"
	"github.com/mattlibera/omasql/internal/theme"
)

const (
	panelConns  = 1
	panelTables = 2
	panelQuery  = 3
	panelMain   = 0
)

// panelRing is the h/l cycle. The main view is not in it: like lazygit, it
// is entered with enter (or 0) and left with esc.
var panelRing = []int{panelConns, panelTables, panelQuery}

type modalKind int

const (
	modalNone modalKind = iota
	modalError
	modalPassword
	modalConfirmStart
	modalDBPicker
	modalHelp
	modalRecord
	modalCommand
	modalSaveName
	modalFilter
	modalPager
	modalConfirmWrites
	modalExportPath
	modalConfirmSQL
	modalConfirmDelete
	modalLog
	modalCellEdit
	modalCommit
	modalConfirmDiscard
	modalConfirmQuit
	modalMenu
	modalTxCommit
	modalTxRollback
	modalTxGuard
)

const previewDelay = 120 * time.Millisecond

type Options struct {
	Backend           Backend
	Keymap            keymap.Keymap
	Palette           theme.Palette
	ThemeUpdates      <-chan theme.Palette
	InitialConnection string
	// Extra connections that aren't in connections.toml (e.g. from `omasql .`).
	Extra []config.Connection
	// Notifier and NotifyAfter control long-query notifications (nil/0 = off).
	Notifier    Notifier
	NotifyAfter time.Duration
	// Mouse enables click and wheel support.
	Mouse bool
}

type Model struct {
	be     Backend
	km     keymap.Keymap
	st     theme.Styles
	themes <-chan theme.Palette

	w, h       int
	focus      int
	lastSide   int
	screenMode int // 0 normal, 1 half, 2 full

	conns      []config.Connection
	extra      []config.Connection
	discovered []config.Connection
	connList   listPanel
	active     *config.Connection
	sess       Session
	connecting string

	database   string
	tables     []db.Table
	tableList  listPanel
	previewSeq int

	// foreign-key jumps (fkjump.go)
	fks     map[string][]db.ForeignKey // per db\x00table, fetched on the first gd
	refs    map[string][]db.Reference  // per db\x00table, fetched on the first gr
	jumps   []jumpMark                 // ctrl+o stack
	landing *jumpMark                  // jump target waiting for its schema's tables

	grid grid

	mainTab    int // mainData | mainStructure | mainQuery
	sv         structureState
	pl         processState
	q          queryState
	q3Tab      int // q3Saved | q3History
	savedList  listPanel
	histList   listPanel
	saved      []store.SavedQuery
	history    []store.HistoryEntry
	input      textinput.Model // shared single-line input for : / save / confirm
	confirm    *pendingRun
	confirmDel *store.SavedQuery
	schema     *schemaInfo

	flash        string // one-shot footer message, cleared on the next key
	editTarget   cellTarget
	commitStmts  []db.Statement
	commitCancel context.CancelFunc // set while a commit runs: ctrl+c stops it
	commitResult bool               // commitStmts are query-result edits
	commitJoins  bool               // …that join the editor's transaction
	committing   bool
	menuTitle    string
	menuItems    []menuItem
	menuList     listPanel

	modal       modalKind
	modalText   string
	modalScroll int
	pwInput     textinput.Model
	pending     *pendingConnect
	dbPicker    listPanel
	initialConn string

	notifier    Notifier
	notifyAfter time.Duration
	termFocus   int // focusUnknown | focusIn | focusOut

	pg pagerState
	// roOverride is set when W flipped read-only away from the config.
	roOverride bool
	// switchingRO: a W toggle is in flight (its session isn't installed yet).
	switchingRO bool
	// exCancel stops the running export (nil when none runs).
	exCancel context.CancelFunc
	mouse    bool
	ex       exportState

	// The editor's transaction (tx.go).
	tx        db.TxState
	manual    bool // manual commit on for this session
	txTicking bool
	txTicks   int
	txBusy    bool                             // a commit/rollback is running
	txAfter   func(Model) (tea.Model, tea.Cmd) // continues a guarded action once the transaction is closed
}

type pendingConnect struct {
	conn        config.Connection
	pw          string
	fromPrompt  bool
	containerID string
}

func New(o Options) Model {
	ti := textinput.New()
	ti.EchoMode = textinput.EchoPassword
	ti.Prompt = "password: "
	tis := ti.Styles()
	tis.Cursor.Blink = false
	ti.SetStyles(tis)
	in := textinput.New()
	ins := in.Styles()
	ins.Cursor.Blink = false
	in.SetStyles(ins)
	m := Model{
		be: o.Backend, km: o.Keymap, st: theme.NewStyles(o.Palette), themes: o.ThemeUpdates,
		focus: panelConns, lastSide: panelConns, pwInput: ti, input: in, initialConn: o.InitialConnection, extra: o.Extra,
		notifier: o.Notifier, notifyAfter: o.NotifyAfter, mouse: o.Mouse,
		schema: &schemaInfo{columns: map[string][]string{}},
	}
	m.q = queryState{ed: newEditor("")}
	m.q.ed.schema = m.schema
	return m
}

// ---- messages ----

type PaletteMsg theme.Palette
type discoveredMsg struct{ conns []config.Connection }

type connSavedMsg struct {
	id  string
	err error
}

func (m Model) discover() tea.Cmd {
	saved := append(append([]config.Connection(nil), m.conns...), m.extra...)
	return func() tea.Msg {
		ctx, cancel := ctxT()
		defer cancel()
		cs, _ := m.be.Discover(ctx, saved)
		return discoveredMsg{cs}
	}
}

// allConns is the [1] list: saved connections, then discovered ones.
func (m Model) allConns() []config.Connection {
	out := append(append([]config.Connection(nil), m.conns...), m.extra...)
	return append(out, m.discovered...)
}

type connsLoadedMsg struct {
	conns []config.Connection
	err   error
}
type passwordMsg struct {
	conn config.Connection
	pw   string
	err  error
}
type connectedMsg struct {
	p    pendingConnect
	sess Session
	err  error
}
type startedMsg struct {
	p   pendingConnect
	err error
}
type tablesMsg struct {
	sess     Session // the session that listed them
	dbs      []string
	database string
	tables   []db.Table
	err      error
}
type previewMsg struct{ seq int }
type colsMsg struct {
	seq  int
	cols []db.Column
	err  error
}
type pageMsg struct {
	seq  int
	kind pageKind
	req  db.PageRequest
	page db.Page
	err  error
}
type editorDoneMsg struct{ err error }

// ---- commands ----

func (m Model) loadConns() tea.Cmd {
	return func() tea.Msg {
		cs, err := m.be.Connections()
		return connsLoadedMsg{cs, err}
	}
}

func waitTheme(ch <-chan theme.Palette) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		p, ok := <-ch
		if !ok {
			return nil
		}
		return PaletteMsg(p)
	}
}

func ctxT() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Second)
}

func (m Model) resolvePassword(c config.Connection) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := ctxT()
		defer cancel()
		pw, err := m.be.Password(ctx, c)
		return passwordMsg{c, pw, err}
	}
}

func (m Model) connect(p pendingConnect) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := ctxT()
		defer cancel()
		s, err := m.be.Connect(ctx, p.conn, p.pw)
		return connectedMsg{p, s, err}
	}
}

func (m Model) startContainer(p pendingConnect) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := ctxT()
		defer cancel()
		err := m.be.StartContainer(ctx, p.containerID)
		if err == nil {
			time.Sleep(2 * time.Second) // give mysqld a moment to accept connections
		}
		return startedMsg{p, err}
	}
}

func loadTables(s Session, want string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := ctxT()
		defer cancel()
		dbs, err := s.Databases(ctx)
		if err != nil {
			return tablesMsg{sess: s, err: err}
		}
		database := ""
		for _, d := range dbs {
			if d == want {
				database = d
			}
		}
		if database == "" && len(dbs) > 0 {
			database = dbs[0]
		}
		if database == "" {
			return tablesMsg{sess: s, dbs: dbs}
		}
		ts, err := s.Tables(ctx, database)
		return tablesMsg{s, dbs, database, ts, err}
	}
}

func loadCols(s Session, seq int, database, table string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := ctxT()
		defer cancel()
		cols, err := s.Columns(ctx, database, table)
		return colsMsg{seq, cols, err}
	}
}

func fetchPage(s Session, seq int, k pageKind, req db.PageRequest) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := ctxT()
		defer cancel()
		p, err := s.FetchPage(ctx, req)
		return pageMsg{seq, k, req, p, err}
	}
}

// ---- tea.Model ----

func (m Model) Init() tea.Cmd {
	return tea.Batch(m.loadConns(), waitTheme(m.themes))
}

func (m Model) showError(err error) Model {
	m.modal, m.modalText = modalError, err.Error()
	return m
}

// mainInner is the inner size of the main panel for the current layout.
func (m Model) mainInner() (int, int) {
	bodyH := m.h - 2
	if m.screenMode == 2 {
		return m.w - 2, bodyH - 2
	}
	return m.w - m.sideWidth() - 2, bodyH - 2
}

func (m Model) sideWidth() int {
	sw := min(max(m.w/3, 28), 60)
	if m.screenMode == 1 {
		if m.focus == panelMain {
			sw = max(20, m.w/6)
		} else {
			sw = m.w / 2
		}
	}
	return min(sw, m.w-10)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	nm := next.(Model)
	if nm.needStructure() {
		cmd = tea.Batch(cmd, nm.loadStructure())
	}
	if nm.needProcesses() {
		cmd = tea.Batch(cmd, nm.loadProcesses())
	}
	if nm.grid.cols != nil && nm.w > 0 {
		w, h := nm.mainInner()
		nm.grid.scrollTo(w, max(1, h-2))
	}
	return nm, cmd
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		return m, nil

	case readOnlyMsg:
		return m.onReadOnly(msg)

	case txTickMsg:
		return m.onTxTick()

	case txAliveMsg:
		return m.onTxAlive(msg)

	case txDoneMsg:
		return m.onTxDone(msg)

	case exportDoneMsg:
		return m.onExportDone(msg)

	case dumpDoneMsg:
		return m.onDumpDone(msg)

	case tea.MouseMsg:
		if !m.mouse {
			return m, nil
		}
		return m.onMouse(msg)

	case tea.FocusMsg:
		m.termFocus = focusIn
		return m, nil

	case tea.BlurMsg:
		m.termFocus = focusOut
		return m, nil

	case PaletteMsg:
		m.st = theme.NewStyles(theme.Palette(msg))
		return m, waitTheme(m.themes)

	case connsLoadedMsg:
		if msg.err != nil {
			return m.showError(msg.err), nil
		}
		m.conns = msg.conns
		m.rebuildConnList()
		discoverCmd := m.discover()
		if m.initialConn != "" {
			id := m.initialConn
			m.initialConn = ""
			c, ok := config.Find(m.allConns(), id)
			if !ok {
				return m.showError(fmt.Errorf("unknown connection %q", id)), nil
			}
			m.connecting = c.ID
			return m, tea.Batch(m.resolvePassword(c), discoverCmd)
		}
		return m, discoverCmd

	case discoveredMsg:
		m.discovered = msg.conns
		m.rebuildConnList()
		return m, nil

	case connSavedMsg:
		if msg.err != nil {
			return m.showError(msg.err), nil
		}
		m.flash = m.st.Ok.Render("saved " + msg.id + " to connections.toml")
		var keep []config.Connection
		for _, c := range m.extra {
			if c.ID != msg.id {
				keep = append(keep, c)
			}
		}
		m.extra = keep
		if m.active != nil && m.active.ID == msg.id {
			saved := SavableConnection(*m.active)
			saved.Ephemeral = false
			m.active = &saved
		}
		return m, m.loadConns()

	case passwordMsg:
		if errors.Is(msg.err, secrets.ErrNeedsPrompt) {
			m.pending = &pendingConnect{conn: msg.conn, fromPrompt: true}
			m.modal = modalPassword
			m.pwInput.SetValue("")
			return m, m.pwInput.Focus()
		}
		if msg.err != nil {
			m.connecting = ""
			return m.showError(msg.err), nil
		}
		return m, m.connect(pendingConnect{conn: msg.conn, pw: msg.pw})

	case connectedMsg:
		return m.onConnected(msg)

	case startedMsg:
		if msg.err != nil {
			m.connecting = ""
			return m.showError(msg.err), nil
		}
		return m, m.connect(msg.p)

	case tablesMsg:
		if msg.sess != m.sess {
			return m, nil // from a connection (or session) since replaced
		}
		if msg.err != nil {
			m.landing = nil
			return m.showError(msg.err), nil
		}
		m.database, m.tables = msg.database, msg.tables
		if m.sess != nil {
			m.sess.Use(msg.database)
		}
		m.schema.tables = nil
		for _, t := range msg.tables {
			m.schema.tables = append(m.schema.tables, t.Name)
		}
		var schemaCmd tea.Cmd
		if m.sess != nil && msg.database != "" {
			schemaCmd = loadSchema(m.sess, msg.database)
		}
		var dbItems []item
		for _, d := range msg.dbs {
			dbItems = append(dbItems, item{Title: d})
		}
		m.dbPicker.setItems(dbItems)
		m.rebuildTableList()
		if m.grid.pending() > 0 && m.grid.db == msg.database {
			return m, schemaCmd // keep the staged edits and their grid
		}
		if m.modal == modalCellEdit {
			m.modal = modalNone
			m.input.Blur()
		}
		if l := m.landing; l != nil {
			m.landing = nil
			if l.db == msg.database {
				m.grid = grid{seq: m.grid.seq + 1, prefs: m.grid.prefs}
				return m, tea.Batch(m.openMark(*l), schemaCmd)
			}
			m.flash = m.st.Error.Render(l.db + " isn't visible on this connection")
		}
		m.grid = grid{seq: m.grid.seq + 1}
		return m, tea.Batch(m.schedulePreview(), schemaCmd)

	case schemaMsg:
		if msg.database == m.database {
			m.schema.columns = msg.columns
		}
		return m, nil

	case previewMsg:
		if msg.seq != m.previewSeq {
			return m, nil
		}
		cmd := m.openSelectedTable()
		return m, cmd

	case colsMsg:
		if msg.seq != m.grid.seq {
			return m, nil
		}
		if msg.err != nil {
			m.grid.loading, m.grid.err = false, msg.err
			return m, nil
		}
		m.grid.cols = msg.cols
		req, kind := m.grid.restoreRequest()
		return m, fetchPage(m.sess, m.grid.seq, kind, req)

	case pageMsg:
		if msg.seq != m.grid.seq {
			return m, nil
		}
		if msg.err != nil {
			m.grid.loading, m.grid.err, m.grid.restore = false, msg.err, nil
			return m, nil
		}
		m.grid.apply(msg.kind, msg.req, msg.page)
		m.grid.finishRestore()
		return m, nil

	case fkMsg:
		return m.onFK(msg)

	case refsMsg:
		return m.onRefs(msg)

	case editorDoneMsg:
		if msg.err != nil {
			return m.showError(msg.err), nil
		}
		return m, m.loadConns()

	case queryDoneMsg:
		return m.onQueryDone(msg)

	case resultSourceMsg:
		return m.onResultSource(msg), nil
	case resultCommitDoneMsg:
		return m.onResultCommitDone(msg)
	case resultRefreshMsg:
		return m.onResultRefresh(msg)
	case commitDoneMsg:
		return m.onCommitDone(msg)

	case structureMsg:
		m.onStructure(msg)
		return m, nil

	case processesMsg:
		cmd := m.onProcesses(msg)
		return m, cmd

	case processTickMsg:
		cmd := m.onProcessTick(msg)
		return m, cmd

	case killDoneMsg:
		if msg.err != nil {
			return m.showError(msg.err), nil
		}
		what := "query"
		if msg.conn {
			what = "connection"
		}
		m.flash = m.st.Ok.Render(fmt.Sprintf("killed %s %d", what, msg.id))
		if !m.pl.loading {
			cmd := m.loadProcesses()
			return m, cmd
		}
		return m, nil

	case cellEditDoneMsg:
		return m.onCellEditDone(msg), nil

	case listsMsg:
		m.applyLists(msg)
		return m, nil

	case extEditDoneMsg:
		return m.onExtEditDone(msg), nil

	case savedMsg:
		if msg.err != nil {
			return m.showError(msg.err), nil
		}
		m.q.name, m.q.path, m.q.status = msg.name, msg.path, "saved "+msg.name
		m.q.ed.dirty = false
		return m, m.loadLists()

	case tea.PasteMsg:
		if m.modal == modalNone && m.focus == panelMain && m.mainTab == mainQuery && !m.q.focusResults {
			if !m.q.ed.insert {
				m.q.ed.snapshot()
			}
			// A paste is typing: leave visual mode and drop a half-typed
			// operator, or the next enter would run the selection.
			m.q.ed.visual, m.q.ed.pending = visualNone, ""
			m.q.ed.insert = true
			m.q.ed.insertText(msg.Content)
			return m, nil
		}

	case tea.KeyPressMsg:
		return m.onKey(msg)
	}
	if m.modal == modalPassword {
		var cmd tea.Cmd
		m.pwInput, cmd = m.pwInput.Update(msg)
		return m, cmd
	}
	if m.usesInput() {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m Model) usesInput() bool {
	switch m.modal {
	case modalCommand, modalSaveName, modalCellEdit, modalFilter, modalExportPath:
		return true
	case modalConfirmWrites:
		return m.writesTarget() != ""
	case modalCommit, modalTxCommit:
		return m.confirmTarget() != ""
	case modalConfirmSQL:
		return m.confirm != nil && m.confirm.target != ""
	}
	return false
}

func (m Model) onConnected(msg connectedMsg) (tea.Model, tea.Cmd) {
	var stopped *docker.StoppedError
	if errors.As(msg.err, &stopped) {
		p := msg.p
		p.containerID = stopped.ID
		m.pending = &p
		m.modal = modalConfirmStart
		m.modalText = fmt.Sprintf("Container %s is stopped. Start it? (y/n)", stopped.Name)
		return m, nil
	}
	var hk *sshx.HostKeyUnknownError
	if errors.As(msg.err, &hk) {
		m.connecting = ""
		return m.showError(fmt.Errorf("Unknown host key for %s (%s).\nRun 'ssh %s' once to verify and accept it.", hk.Host, hk.Fingerprint, hk.Host)), nil
	}
	if msg.err != nil {
		m.connecting = ""
		return m.showError(fmt.Errorf("%s: %w", msg.p.conn.DisplayName(), msg.err)), nil
	}
	if msg.p.fromPrompt && msg.p.conn.Password == "keyring" {
		if err := m.be.SavePassword(msg.p.conn.ID, msg.p.pw); err != nil {
			m = m.showError(fmt.Errorf("connected, but saving the password to the keyring failed: %w", err))
		}
	}
	if why := m.busy(); why != "" || m.staged() != nil {
		// Staged edits or background work appeared while connecting.
		msg.sess.Close()
		m.connecting = ""
		if why == "" {
			why = "there are staged changes"
		}
		return m.flashErr("not switching connection: " + why), nil
	}
	if m.sess != nil && (m.tx.Open || m.sess.Tx().Open) {
		// A transaction was opened while connecting: closing the old
		// session would roll it back unasked.
		msg.sess.Close()
		m.connecting = ""
		return m.flashErr("not switching connection: a transaction was opened meanwhile — commit or roll it back first"), nil
	}
	if m.sess != nil {
		m.sess.Close()
	}
	c := msg.p.conn
	m.active, m.sess, m.connecting = &c, msg.sess, ""
	m.roOverride = false
	m.tx, m.txAfter, m.manual = db.TxState{}, nil, c.UsesManualCommit()
	m.sess.SetManualCommit(m.manual)
	m.fks, m.refs, m.jumps, m.landing = nil, nil, nil, nil
	m.database, m.tables = "", nil
	m.tableList.setItems(nil)
	m.grid = grid{seq: m.grid.seq + 1}
	if m.q.cancel != nil {
		m.q.cancel()
	}
	m.q = queryState{ed: newEditor(""), runSeq: m.q.runSeq + 1}
	m.q.ed.identQuote = rune(m.dialect().QuoteIdent("")[0])
	m.schema.tables, m.schema.columns = nil, map[string][]string{}
	m.pl = processState{seq: m.pl.seq + 1}
	m.sv = structureState{seq: m.sv.seq + 1}
	m.q.ed.schema = m.schema
	m.mainTab = mainData
	m.rebuildConnList()
	for i, ac := range m.allConns() {
		if ac.ID == c.ID {
			m.connList.selectIndex(i)
		}
	}
	m.focus, m.lastSide = panelTables, panelTables
	return m, tea.Batch(loadTables(m.sess, c.Database), m.loadLists())
}

func (m *Model) rebuildConnList() {
	sel := m.connList.selected()
	var items []item
	for _, c := range m.allConns() {
		glyph := map[config.Transport]string{config.Docker: "docker", config.SSH: "ssh", config.Socket: "sock"}[c.Transport]
		switch {
		case c.IsPostgres():
			glyph = strings.TrimSpace("pg " + glyph)
		case c.IsSQLite():
			glyph = "sqlite"
		}
		right := strings.TrimSpace(c.Group + " " + glyph)
		if c.Ephemeral {
			right = "unsaved " + glyph
		}
		title := c.DisplayName()
		if m.active != nil && m.active.ID == c.ID {
			title = "● " + title
		} else {
			title = "  " + title
		}
		items = append(items, item{Title: title, Right: right, Dim: c.Ephemeral && !(m.active != nil && m.active.ID == c.ID)})
	}
	m.connList.items = items
	if sel >= 0 {
		m.connList.selectIndex(sel)
	}
}

func (m *Model) rebuildTableList() {
	var items []item
	for _, t := range m.tables {
		if t.Kind == "table" {
			items = append(items, item{Title: t.Name, Right: humanRows(t.ApproxRows)})
		}
	}
	for _, t := range m.tables {
		if t.Kind == "view" {
			items = append(items, item{Title: t.Name, Right: "view", Dim: true})
		}
	}
	m.tableList.setItems(items)
}

func (m *Model) selectedTable() (db.Table, bool) {
	i := m.tableList.selected()
	if i < 0 {
		return db.Table{}, false
	}
	name := m.tableList.items[i].Title
	for _, t := range m.tables {
		if t.Name == name {
			return t, true
		}
	}
	return db.Table{}, false
}

func (m *Model) schedulePreview() tea.Cmd {
	m.previewSeq++
	seq := m.previewSeq
	return tea.Tick(previewDelay, func(time.Time) tea.Msg { return previewMsg{seq} })
}

func (m *Model) openSelectedTable() tea.Cmd {
	t, ok := m.selectedTable()
	if !ok || m.sess == nil {
		return nil
	}
	if m.grid.table == t.Name && m.grid.db == m.database && m.grid.err == nil {
		return nil
	}
	if n := m.grid.pending(); n > 0 {
		m.flash = m.st.Error.Render(fmt.Sprintf("%d staged changes on %s — commit (%s) or discard (%s) before switching tables",
			n, m.grid.table, m.km.Key(keymap.Grid, "commit"), m.km.Key(keymap.Grid, "discard")))
		return nil
	}
	m.grid.reset(m.database, t.Name, t.ApproxRows)
	m.grid.kind = t.Kind
	return loadCols(m.sess, m.grid.seq, m.database, t.Name)
}

// ---- keys ----

func (m Model) context() keymap.Context {
	switch m.focus {
	case panelConns:
		return keymap.Connections
	case panelTables:
		return keymap.Tables
	case panelQuery:
		return keymap.Queries
	case panelMain:
		if m.mainTab == mainQuery && !m.q.focusResults {
			return keymap.Query
		}
		return keymap.Grid
	}
	return keymap.Universal
}

// activeGrid is the grid shown in the main view.
func (m *Model) activeGrid() *grid {
	if m.mainTab == mainQuery {
		return &m.q.res
	}
	if m.mainTab == mainProcesses {
		return &m.pl.g
	}
	return &m.grid
}

func (m *Model) focusedList() *listPanel {
	switch m.focus {
	case panelConns:
		return &m.connList
	case panelTables:
		return &m.tableList
	case panelQuery:
		if m.q3Tab == q3History {
			return &m.histList
		}
		return &m.savedList
	}
	return nil
}

func (m Model) onKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := k.String()
	m.flash = ""
	if key == "ctrl+c" && m.q.running && m.q.cancel != nil {
		m.q.cancel()
		return m, nil
	}
	if key == "ctrl+c" && m.commitCancel != nil {
		m.commitCancel()
		m.flash = m.st.Muted.Render("cancelling the commit…")
		return m, nil
	}
	if key == "ctrl+c" && m.exCancel != nil {
		m.exCancel()
		return m, nil
	}
	if m.modal != modalNone {
		return m.onModalKey(k)
	}
	if l := m.focusedList(); l != nil && l.filtering {
		switch key {
		case "esc":
			l.filter, l.filtering = "", false
		case "enter":
			l.filtering = false
		case "backspace":
			if r := []rune(l.filter); len(r) > 0 {
				l.filter = string(r[:len(r)-1])
			}
		default:
			if k.Text != "" {
				l.filter += k.Text
			}
		}
		l.cursor = 0
		if m.focus == panelTables {
			cmd := m.schedulePreview()
			return m, cmd
		}
		return m, nil
	}

	if m.focus == panelMain && m.mainTab == mainQuery && !m.q.focusResults {
		return m.onEditorKey(k)
	}

	if m.focus == panelMain && m.mainTab == mainData && m.grid.pendingG {
		if a, ok := m.km.Match(keymap.Grid, "g"+key); ok { // gd and friends
			m.grid.pendingG = false
			return m.act(string(a))
		}
	}
	action, ok := m.km.Match(m.context(), key)
	if !ok {
		return m, nil
	}
	return m.act(string(action))
}

// act runs a keymap action in the current context; keys and the mouse both
// come through here.
func (m Model) act(a string) (tea.Model, tea.Cmd) {

	if m.focus == panelMain && m.mainTab == mainStructure {
		if mm, cmd, ok := m.structureAction(a); ok {
			return mm, cmd
		}
		if a == "refresh" {
			m.sv.db, m.sv.table = "", ""
			return m, nil
		}
		return m.universalAction(a)
	}
	if m.focus == panelMain && m.mainTab == mainProcesses {
		if mm, cmd, ok := m.processAction(a); ok {
			return mm, cmd
		}
		if a == "copy" {
			return m.openMenu("Copy", m.copyItems()), nil
		}
	}
	if m.focus == panelMain && m.mainTab == mainQuery && (a == "commit" || a == "discard") && m.q.res.pending() == 0 {
		return m.txAction(a)
	}
	if m.focus == panelMain && a == "view_cell" && (m.mainTab == mainData || m.mainTab == mainQuery) {
		return m.openPager()
	}
	if m.focus == panelMain && m.mainTab == mainData && a == "follow_fk" {
		return m.followFK()
	}
	if m.focus == panelMain && m.mainTab == mainData && a == "follow_refs" {
		return m.followRefs()
	}
	if m.focus == panelMain && m.mainTab == mainData && a == "jump_back" {
		return m.jumpBack()
	}
	if m.focus == panelMain && m.mainTab == mainData && (a == "filter_rows" || a == "sort") {
		return m.filterSortAction(a)
	}
	if m.focus == panelMain {
		g := m.activeGrid()
		if mm, cmd, ok := m.gridEdit(a); ok {
			return mm, cmd
		}
		g = m.activeGrid()
		if kind, fetch := g.action(a); fetch {
			if g.pending() > 0 {
				return m.flashErr(fmt.Sprintf("%d staged changes — commit (%s) or discard (%s) before paging",
					g.pending(), m.km.Key(keymap.Grid, "commit"), m.km.Key(keymap.Grid, "discard"))), nil
			}
			if g.static && m.mainTab == mainQuery && len(m.q.results) > 1 {
				switch kind {
				case pageNext:
					m.showResult(m.q.resIdx + 1)
				case pagePrev:
					m.showResult(m.q.resIdx - 1)
				case pageFirst:
					m.showResult(0)
				case pageLast:
					m.showResult(len(m.q.results) - 1)
				}
				return m, m.sourceCmd()
			}
			if m.sess == nil || g.static {
				return m, nil
			}
			req, ok := g.request(kind)
			if !ok {
				return m, nil
			}
			g.loading = true
			return m, fetchPage(m.sess, g.seq, kind, req)
		}
		switch a {
		case "record":
			if len(g.rows) > 0 {
				m.modal, m.modalScroll = modalRecord, 0
			}
			return m, nil
		case "switch_pane":
			if m.mainTab == mainQuery {
				m.q.focusResults = false
			}
			return m, nil
		}
	}
	return m.universalAction(a)
}

// guarded actions would throw away staged grid edits.
var guarded = map[string]bool{"switch_db": true, "refresh": true}

func (m Model) universalAction(a string) (tea.Model, tea.Cmd) {
	if (a == "connect" || a == "enter") && m.focus == panelConns {
		if why := m.busy(); why != "" {
			return m.flashErr(why + " — wait for it before switching connection"), nil
		}
	}
	if a == "quit" && m.exCancel != nil {
		return m.flashErr("an export is running — ctrl+c cancels it"), nil
	}
	if g := m.staged(); g != nil && (a == "connect" || a == "enter") && m.focus == panelConns {
		return m.flashErr(fmt.Sprintf("%d staged changes on %s — commit or discard them before switching connection", g.pending(), g.table)), nil
	}
	if a == "switch_db" && (m.q.res.pending() > 0 || m.q.running) {
		if m.q.running {
			return m.flashErr("a statement is running — wait for it before switching database"), nil
		}
		return m.flashErr(fmt.Sprintf("%d staged changes in the results — commit (%s) or discard (%s) first",
			m.q.res.pending(), m.km.Key(keymap.Grid, "commit"), m.km.Key(keymap.Grid, "discard"))), nil
	}
	if guarded[a] && m.grid.pending() > 0 && !(a == "refresh" && m.focus != panelTables && m.focus != panelMain) {
		return m.flashErr(fmt.Sprintf("%d staged changes on %s — commit (%s) or discard (%s) first",
			m.grid.pending(), m.grid.table, m.km.Key(keymap.Grid, "commit"), m.km.Key(keymap.Grid, "discard"))), nil
	}
	if a == "quit" && m.tx.Open {
		return m.txGuard(func(m Model) (tea.Model, tea.Cmd) { return m.universalAction("quit") })
	}
	switch a {
	case "quit":
		if m.staged() != nil {
			m.modal = modalConfirmQuit
			return m, nil
		}
		if m.q.cancel != nil {
			m.q.cancel()
		}
		if m.sess != nil {
			m.sess.Close()
		}
		return m, tea.Quit
	case "focus_1":
		m.setFocus(panelConns)
	case "focus_2":
		m.setFocus(panelTables)
	case "focus_3":
		m.setFocus(panelQuery)
	case "focus_main":
		m.setFocus(panelMain)
	case "next_panel", "prev_panel":
		d := 1
		if a == "prev_panel" {
			d = len(panelRing) - 1
		}
		for i, p := range panelRing {
			if p == m.focus {
				m.setFocus(panelRing[(i+d)%len(panelRing)])
				break
			}
		}
	case "prev_tab", "next_tab":
		switch m.focus {
		case panelMain:
			d := 1
			if a == "prev_tab" {
				d = len(mainTabNames) - 1
			}
			m.mainTab = (m.mainTab + d) % len(mainTabNames)
		case panelQuery:
			m.q3Tab = 1 - m.q3Tab
		}
	case "back":
		if m.focus == panelMain {
			m.setFocus(m.lastSide)
		} else if l := m.focusedList(); l != nil {
			l.filter = ""
		}
	case "toggle_readonly":
		return m.toggleReadOnly()
	case "toggle_manual_commit":
		return m.toggleManualCommit()
	case "help":
		m.modal, m.modalScroll = modalHelp, 0
	case "log":
		if m.sess != nil {
			m.modal, m.modalScroll = modalLog, 1<<30
		}
	case "command":
		if m.sess != nil {
			m.modal = modalCommand
			m.input.SetValue("")
			m.input.Prompt = ": "
			m.input.EchoMode = 0
			m.input.Focus()
		}
	case "screen_next":
		m.screenMode = (m.screenMode + 1) % 3
	case "screen_prev":
		m.screenMode = (m.screenMode + 2) % 3
	case "filter":
		if l := m.focusedList(); l != nil {
			l.filtering = true
		}
	case "down", "up":
		if l := m.focusedList(); l != nil {
			d := 1
			if a == "up" {
				d = -1
			}
			if l.move(d) && m.focus == panelTables {
				cmd := m.schedulePreview()
				return m, cmd
			}
		}
	case "connect", "enter", "open_query":
		switch m.focus {
		case panelConns:
			i := m.connList.selected()
			if i < 0 || m.connecting != "" {
				return m, nil
			}
			c := m.allConns()[i]
			if m.tx.Open {
				return m.txGuard(func(m Model) (tea.Model, tea.Cmd) {
					m.connecting = c.ID
					return m, m.resolvePassword(c)
				})
			}
			m.connecting = c.ID
			return m, m.resolvePassword(c)
		case panelTables:
			cmd := m.openSelectedTable()
			if m.mainTab == mainQuery {
				m.mainTab = mainData
			}
			m.setFocus(panelMain)
			return m, cmd
		case panelQuery:
			if m.q3Tab == q3Saved {
				if i := m.savedList.selected(); i >= 0 {
					q := m.saved[i]
					b, err := os.ReadFile(q.Path)
					if err != nil {
						return m.showError(err), nil
					}
					m.openQuery(strings.TrimSuffix(string(b), "\n"), q.Name, q.Path)
				}
			} else if i := m.histList.selected(); i >= 0 {
				m.openQuery(m.history[i].SQL, "", "")
			}
		case panelMain:
			if m.mainTab == mainQuery {
				m.q.focusResults = false
			}
		}
	case "open":
		cmd := m.openSelectedTable()
		if m.mainTab == mainQuery {
			m.mainTab = mainData
		}
		m.setFocus(panelMain)
		return m, cmd
	case "new_query":
		if m.sess == nil {
			return m, nil
		}
		text := ""
		if m.focus == panelTables {
			if t, ok := m.selectedTable(); ok {
				text = "SELECT *\nFROM " + m.dialect().QuoteIdent(t.Name) + "\nLIMIT 100;"
			}
		}
		m.openQuery(text, "", "")
		if text == "" {
			m.q.ed.insert = true
		}
	case "delete_query":
		if m.q3Tab == q3Saved {
			if i := m.savedList.selected(); i >= 0 {
				q := m.saved[i]
				m.confirmDel = &q
				m.modal = modalConfirmDelete
			}
		}
	case "switch_db":
		if m.sess != nil && len(m.dbPicker.items) > 0 {
			m.dbPicker.filter, m.dbPicker.filtering = "", false
			for i, it := range m.dbPicker.items {
				if it.Title == m.database {
					m.dbPicker.selectIndex(i)
				}
			}
			m.modal = modalDBPicker
		}
	case "save_connection":
		if m.focus == panelConns {
			if i := m.connList.selected(); i >= 0 {
				c := m.allConns()[i]
				if !c.Ephemeral {
					return m.flashErr(c.DisplayName() + " is already saved"), nil
				}
				be := m.be
				return m, func() tea.Msg { return connSavedMsg{c.ID, be.SaveConnection(c)} }
			}
		}
	case "edit_config":
		if err := m.be.EnsureConnectionsFile(); err != nil {
			return m.showError(err), nil
		}
		return m, m.editConfig()
	case "refresh":
		switch m.focus {
		case panelConns:
			return m, m.loadConns() // reloading also rediscovers containers
		case panelTables:
			if m.sess != nil {
				return m, loadTables(m.sess, m.database)
			}
		case panelQuery:
			return m, m.loadLists()
		case panelMain:
			if t := m.grid.table; m.mainTab == mainData && t != "" && m.sess != nil {
				m.grid.reset(m.grid.db, t, m.grid.approxRows)
				return m, loadCols(m.sess, m.grid.seq, m.grid.db, t)
			}
		}
	}
	return m, nil
}

func (m *Model) setFocus(p int) {
	m.focus = p
	if p != panelMain {
		m.lastSide = p
	}
}

func (m Model) editConfig() tea.Cmd {
	editor := os.Getenv("EDITOR")
	if editor == "" {
		editor = "nvim"
		if _, err := exec.LookPath(editor); err != nil {
			editor = "vi"
		}
	}
	parts := strings.Fields(editor)
	cmd := exec.Command(parts[0], append(parts[1:], m.be.ConnectionsPath())...)
	return tea.ExecProcess(cmd, func(err error) tea.Msg { return editorDoneMsg{err} })
}

func (m Model) onModalKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := k.String()
	switch m.modal {
	case modalMenu:
		l := &m.menuList
		switch key {
		case "j", "down":
			l.move(1)
		case "k", "up":
			l.move(-1)
		case "esc":
			m.modal = modalNone
		case "enter":
			m.modal = modalNone
			if i := l.selected(); i >= 0 {
				return m.menuItems[i].act(m)
			}
		default:
			for _, it := range m.menuItems {
				if it.key == key {
					m.modal = modalNone
					return it.act(m)
				}
			}
		}
		return m, nil
	case modalCellEdit:
		switch key {
		case "esc":
			m.modal = modalNone
			m.input.Blur()
		case "enter", "ctrl+n":
			m.modal = modalNone
			m.input.Blur()
			t := m.editTarget
			g := m.targetGrid(t)
			if t.seq != g.seq || t.gen != g.gen || t.col >= len(g.cols) {
				return m.flashErr("the table reloaded while editing; nothing was staged"), nil
			}
			v := db.Value{Raw: []byte(m.input.Value())}
			if key == "ctrl+n" {
				if !g.cols[t.col].Nullable && !g.newRow[t.row] {
					return m.flashErr(g.cols[t.col].Name + " is NOT NULL"), nil
				}
				v = db.Value{Null: true}
			}
			g.setCell(t.row, t.col, v)
		default:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(k)
			return m, cmd
		}
		return m, nil
	case modalCommit:
		if t := m.commitTarget(); t != "" {
			switch key {
			case "esc":
				m.modal, m.commitStmts, m.commitResult = modalNone, nil, false
				m.input.Blur()
			case "enter":
				m.modal = modalNone
				m.input.Blur()
				if m.input.Value() != t {
					m.commitStmts, m.commitResult = nil, false
					return m.flashErr("not committed: confirmation did not match " + t), nil
				}
				return m.applyCommit()
			case "j", "k":
				var cmd tea.Cmd
				m.input, cmd = m.input.Update(k)
				return m, cmd
			default:
				var cmd tea.Cmd
				m.input, cmd = m.input.Update(k)
				return m, cmd
			}
			return m, nil
		}
		switch key {
		case "y", "enter", "c":
			m.modal = modalNone
			return m.applyCommit()
		case "j", "down":
			m.modalScroll++
		case "k", "up":
			m.modalScroll = max(0, m.modalScroll-1)
		default:
			m.modal, m.commitStmts, m.commitResult = modalNone, nil, false
		}
		return m, nil
	case modalConfirmDiscard:
		m.modal = modalNone
		if key == "y" {
			g := m.activeGrid()
			n := g.originalLen()
			g.clearStage()
			g.rows = g.rows[:n]
			g.cur = min(g.cur, max(0, len(g.rows)-1))
			m.flash = m.st.Muted.Render("discarded staged changes")
		}
		return m, nil
	case modalConfirmQuit:
		m.modal = modalNone
		if key == "y" {
			m.grid.clearStage()
			m.q.res.clearStage()
			return m.universalAction("quit")
		}
		return m, nil
	case modalLog:
		switch key {
		case "j", "down":
			m.modalScroll++
		case "k", "up":
			m.modalScroll = max(0, min(m.modalScroll, len(m.logLines())))
			m.modalScroll = max(0, m.modalScroll-1)
		default:
			m.modal = modalNone
		}
	case modalCommand, modalSaveName:
		switch key {
		case "esc":
			m.modal = modalNone
			m.input.Blur()
		case "enter":
			v := strings.TrimSpace(m.input.Value())
			kind := m.modal
			m.modal = modalNone
			m.input.Blur()
			if v == "" {
				return m, nil
			}
			if kind == modalSaveName {
				return m, m.saveQuery(v)
			}
			m.mainTab = mainQuery
			m.q.focusResults = true
			m.setFocus(panelMain)
			return m.startRun(v, false)
		default:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(k)
			return m, cmd
		}
	case modalFilter:
		switch key {
		case "esc":
			m.modal = modalNone
			m.input.Blur()
		case "enter":
			m.modal = modalNone
			m.input.Blur()
			return m.applyFilter(strings.TrimSpace(m.input.Value()))
		default:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(k)
			return m, cmd
		}
	case modalConfirmSQL:
		c := m.confirm
		if c == nil {
			m.modal = modalNone
			return m, nil
		}
		if c.target == "" {
			m.modal, m.confirm = modalNone, nil
			if key == "y" {
				return m.execRun(c.sql, c.all)
			}
			return m, nil
		}
		switch key {
		case "esc":
			m.modal, m.confirm = modalNone, nil
			m.input.Blur()
		case "enter":
			ok := m.input.Value() == c.target
			m.modal, m.confirm = modalNone, nil
			m.input.Blur()
			if ok {
				return m.execRun(c.sql, c.all)
			}
			m.q.res.setMessage(m.st.Error.Render("not run: confirmation did not match " + c.target))
		default:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(k)
			return m, cmd
		}
	case modalConfirmDelete:
		q := m.confirmDel
		m.modal, m.confirmDel = modalNone, nil
		if key == "y" && q != nil {
			if err := store.DeleteQuery(q.Path); err != nil {
				return m.showError(err), nil
			}
			if m.q.path == q.Path {
				m.q.path, m.q.name = "", ""
			}
			return m, m.loadLists()
		}
	case modalError:
		m.modal = modalNone
	case modalHelp:
		switch key {
		case "j", "down":
			m.modalScroll++
		case "k", "up":
			m.modalScroll = max(0, m.modalScroll-1)
		default:
			m.modal = modalNone
		}
	case modalPager:
		return m.pagerKey(key)
	case modalConfirmWrites:
		return m.confirmWritesKey(k)
	case modalTxCommit:
		return m.txCommitKey(k)
	case modalTxRollback:
		return m.txRollbackKey(key)
	case modalTxGuard:
		return m.txGuardKey(key)
	case modalExportPath:
		return m.exportPathKey(k)
	case modalRecord:
		switch key {
		case "j", "down":
			m.modalScroll++
		case "k", "up":
			m.modalScroll = max(0, m.modalScroll-1)
		case "esc", "q", "enter":
			m.modal = modalNone
		}
	case modalPassword:
		switch key {
		case "esc":
			m.modal, m.pending, m.connecting = modalNone, nil, ""
			m.pwInput.Blur()
			return m, nil
		case "enter":
			p := *m.pending
			p.pw = m.pwInput.Value()
			m.modal, m.pending = modalNone, nil
			m.pwInput.Blur()
			return m, m.connect(p)
		}
		var cmd tea.Cmd
		m.pwInput, cmd = m.pwInput.Update(k)
		return m, cmd
	case modalConfirmStart:
		p := m.pending
		m.modal, m.pending = modalNone, nil
		if key == "y" && p != nil {
			return m, m.startContainer(*p)
		}
		m.connecting = ""
	case modalDBPicker:
		l := &m.dbPicker
		if l.filtering {
			switch key {
			case "esc":
				l.filter, l.filtering = "", false
			case "enter":
				l.filtering = false
			case "backspace":
				if r := []rune(l.filter); len(r) > 0 {
					l.filter = string(r[:len(r)-1])
				}
			default:
				if k.Text != "" {
					l.filter += k.Text
				}
			}
			l.cursor = 0
			return m, nil
		}
		switch key {
		case "j", "down":
			l.move(1)
		case "k", "up":
			l.move(-1)
		case "/":
			l.filtering = true
		case "esc", "q":
			m.modal = modalNone
		case "enter", "space":
			m.modal = modalNone
			if i := l.selected(); i >= 0 && m.sess != nil {
				return m, loadTables(m.sess, l.items[i].Title)
			}
		}
	}
	return m, nil
}

// ---- view ----

func (m Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.ReportFocus = true
	if m.mouse {
		v.MouseMode = tea.MouseModeCellMotion
	}
	v.WindowTitle = "omasql"
	if m.sess != nil {
		v.WindowTitle = windowTitle(m.active, m.database)
	}
	return v
}

func (m Model) render() string {
	if m.w == 0 || m.h == 0 {
		return ""
	}
	bodyH := m.h - 2
	header := m.headerLine()
	footer := m.footerLine()

	var body string
	switch {
	case m.screenMode == 2:
		body = m.panelView(m.focus, m.w, bodyH)
	default:
		sw := m.sideWidth()
		side := m.sideView(sw, bodyH)
		main := m.panelView(panelMain, m.w-sw, bodyH)
		body = lipgloss.JoinHorizontal(lipgloss.Top, side, main)
	}
	screen := lipgloss.JoinVertical(lipgloss.Left, header, body, footer)
	if m.modal != modalNone {
		screen = m.overlay(screen)
	}
	return screen
}

func (m Model) headerLine() string {
	s := " " + m.st.TitleFocused.Render("omasql")
	if m.active != nil {
		c := m.active
		badge := strings.ToUpper(c.Env)
		color := c.Color
		switch {
		case m.roOverride && !c.IsReadOnly():
			badge += " · WRITES ON"
			color = "red"
		case m.roOverride:
			badge += " · RO (session)"
		case c.IsReadOnly():
			badge += " · RO"
		}
		s += m.st.Muted.Render(" ─ ") + m.st.Badge(color, "● "+c.DisplayName()+" ["+badge+"]")
		if tx := m.txBadge(); tx != "" {
			s += " " + tx
		}
		if m.sess != nil {
			info := m.sess.Info()
			s += m.st.Muted.Render(" · " + info.Target + " · " + info.ServerVersion)
		}
	} else if m.connecting != "" {
		s += m.st.Muted.Render(" ─ connecting to " + m.connecting + "…")
	}
	return fit(s, m.w)
}

func (m Model) footerLine() string {
	ctx := m.context()
	type hint struct {
		action keymap.Action
		label  string
	}
	var hints []hint
	switch m.focus {
	case panelConns:
		hints = []hint{{"connect", "connect"}, {"edit_config", "edit"}, {"filter", "filter"}}
		if i := m.connList.selected(); i >= 0 && i < len(m.allConns()) && m.allConns()[i].Ephemeral {
			hints = append([]hint{{"save_connection", "save"}}, hints...)
		}
	case panelTables:
		hints = []hint{{"open", "open"}, {"switch_db", "database"}, {"filter", "filter"}}
	case panelQuery:
		hints = []hint{{"open_query", "open"}, {"new_query", "new"}, {"next_tab", "queries/history"}}
		if m.q3Tab == q3Saved {
			hints = append(hints, hint{"delete_query", "delete"})
		}
	case panelMain:
		switch {
		case m.mainTab == mainQuery && !m.q.focusResults:
			if m.q.ed.insert {
				hints = []hint{{"run_all", "run all"}, {"save", "save"}}
			} else {
				hints = []hint{{"run", "run"}, {"run_all", "run all"}, {"external_editor", "$EDITOR"}, {"save", "save"}, {"switch_pane", "results"}, {"back", "back"}}
			}
		case m.mainTab == mainQuery:
			hints = []hint{{"record", "record"}, {"edit_cell", "edit"}, {"switch_pane", "editor"}, {"back", "back"}}
			if n := m.q.res.pending(); n > 0 {
				hints = append([]hint{{"commit", fmt.Sprintf("commit %d", n)}, {"undo_change", "undo"}, {"discard", "discard"}}, hints...)
			}
		case m.mainTab == mainStructure:
			hints = []hint{{"down", "scroll"}, {"screen_down", "page"}, {"copy", "copy CREATE"}, {"back", "back"}}
		case m.mainTab == mainProcesses:
			hints = []hint{{"delete_row", "kill"}, {"record", "full query"}, {"refresh", "refresh"}, {"back", "back"}}
		default:
			hints = []hint{{"filter_rows", "filter"}, {"sort", "sort"}, {"edit_cell", "edit"}, {"new_row", "new row"}, {"delete_row", "delete"}, {"copy", "copy"}, {"menu", "menu"}}
			if n := m.grid.pending(); n > 0 {
				hints = append([]hint{{"commit", fmt.Sprintf("commit %d", n)}, {"undo_change", "undo"}, {"discard", "discard"}}, hints...)
			}
			hints = append(hints, hint{"back", "back"})
		}
		hints = append(hints, hint{"next_tab", "tabs"})
	}
	if m.focus != panelMain {
		hints = append(hints, hint{"next_panel", "panel"}, hint{"enter", "enter"})
	}
	if m.focus == panelMain {
		hints = append(hints, hint{"help", "keys"})
	} else {
		hints = append(hints, hint{"command", "sql"}, hint{"log", "log"}, hint{"help", "keys"}, hint{"quit", "quit"})
	}
	var parts []string
	for _, h := range hints {
		k := m.km.Key(ctx, h.action)
		if k == "?" && ctx == keymap.Query {
			k = m.km.Key(keymap.Query, h.action)
		}
		parts = append(parts, m.st.FooterKey.Render(k)+" "+m.st.Footer.Render(h.label))
	}
	if m.q.running {
		parts = append([]string{m.st.Error.Render("● running — ctrl+c cancels")}, parts...)
	}
	if m.committing {
		parts = append([]string{m.st.Muted.Render("committing…")}, parts...)
	}
	if m.flash != "" {
		parts = []string{m.flash}
	}
	if l := m.focusedList(); l != nil && (l.filtering || l.filter != "") {
		parts = append([]string{m.st.FooterKey.Render("/") + m.st.Text.Render(l.filter+"▏")}, parts...)
	}
	return fit(" "+strings.Join(parts, "  "), m.w)
}

// sideHeights splits the sidebar height h between [1], [2] and [3].
func (m Model) sideHeights(h int) (connH, tablesH, queryH int) {
	connH = 3
	if m.focus == panelConns {
		connH = min(max(len(m.connList.items)+2, 3), max(3, h/2))
	}
	queryH = 3
	if m.focus == panelQuery {
		queryH = max(5, h/3)
	}
	return connH, max(3, h-connH-queryH), queryH
}

func (m Model) sideView(w, h int) string {
	connH, tablesH, queryH := m.sideHeights(h)
	return lipgloss.JoinVertical(lipgloss.Left,
		m.panelViewH(panelConns, w, connH),
		m.panelViewH(panelTables, w, tablesH),
		m.panelViewH(panelQuery, w, queryH),
	)
}

func (m Model) panelView(p, w, h int) string { return m.panelViewH(p, w, h) }

func (m Model) panelViewH(p, w, h int) string {
	focused := m.focus == p
	inner := w - 2
	ih := h - 2
	switch p {
	case panelConns:
		title := "[1] Connections"
		if m.connecting != "" {
			title += " — connecting…"
		}
		var lines []string
		if len(m.allConns()) == 0 {
			lines = []string{m.st.Muted.Render(fmt.Sprintf(" No connections — press %s", m.km.Key(keymap.Connections, "edit_config")))}
		} else if !focused && ih == 1 {
			name := "not connected"
			if m.active != nil {
				name = "● " + m.active.DisplayName()
			}
			lines = []string{" " + name}
		} else {
			lines = m.connList.lines(m.st, inner, ih, focused)
		}
		return box(m.st, title, lines, w, h, focused)
	case panelTables:
		title := "[2] Tables"
		if m.database != "" {
			title += ": " + m.database
		}
		var lines []string
		if m.sess == nil {
			lines = []string{m.st.Muted.Render(" not connected")}
		} else {
			lines = m.tableList.lines(m.st, inner, ih, focused)
		}
		return box(m.st, title, lines, w, h, focused)
	case panelQuery:
		title := "[3] " + m.tabTitle([]string{"Queries", "History"}, m.q3Tab, focused)
		var lines []string
		switch {
		case m.sess == nil:
			lines = []string{m.st.Muted.Render(" not connected")}
		case m.q3Tab == q3Saved && len(m.savedList.items) == 0:
			lines = []string{m.st.Muted.Render(fmt.Sprintf(" no saved queries — %s new, %s save", m.km.Key(keymap.Queries, "new_query"), m.km.Key(keymap.Query, "save")))}
		case m.q3Tab == q3History && len(m.histList.items) == 0:
			lines = []string{m.st.Muted.Render(" no history yet")}
		case !focused && ih == 1:
			l := m.focusedListFor(panelQuery)
			lines = []string{m.st.Muted.Render(fmt.Sprintf(" %d items", len(l.items)))}
		default:
			lines = m.focusedListFor(panelQuery).lines(m.st, inner, ih, focused)
		}
		return box(m.st, title, lines, w, h, focused)
	case panelMain:
		names := append([]string(nil), mainTabNames...)
		if m.manual {
			names[mainQuery] += " · manual"
		}
		title := "[0] " + m.tabTitle(names, m.mainTab, focused)
		if m.mainTab == mainProcesses {
			title += m.processTitleSuffix()
			return box(m.st, title, m.pl.g.lines(m.st, inner, ih, focused), w, h, focused)
		}
		if m.mainTab == mainStructure {
			if m.grid.table != "" {
				title += " ─ " + m.grid.db + "." + m.grid.table
			}
			return box(m.st, title, m.structureLines(inner, ih), w, h, focused)
		}
		if m.mainTab == mainData {
			g := m.grid
			if g.table != "" {
				title += " ─ " + g.db + "." + g.table
			}
			return box(m.st, title, g.lines(m.st, inner, ih, focused), w, h, focused)
		}
		if m.q.name != "" {
			title += " ─ " + m.q.name
			if m.q.ed.dirty {
				title += " ●"
			}
		}
		return box(m.st, title, m.queryLines(inner, ih, focused), w, h, focused)
	}
	return ""
}

func (m Model) tabTitle(names []string, active int, focused bool) string {
	parts := make([]string, len(names))
	for i, n := range names {
		if i == active {
			parts[i] = n
		} else {
			parts[i] = m.st.Muted.Render(n)
		}
	}
	return strings.Join(parts, m.st.Muted.Render(" ─ "))
}

func (m *Model) focusedListFor(p int) *listPanel {
	if p == panelQuery && m.q3Tab == q3History {
		return &m.histList
	}
	return &m.savedList
}

// queryLines renders the editor above its results.
func (m Model) queryLines(w, h int, focused bool) []string {
	edH := max(3, h*2/5)
	resH := max(1, h-edH-1)
	edFocused := focused && !m.q.focusResults
	out := m.q.ed.render(m.st, w, edH, edFocused)
	mode := m.q.ed.modeName()
	if edFocused {
		mode = m.st.FooterKey.Render(mode)
	} else {
		mode = m.st.Muted.Render(mode)
	}
	sep := "─ " + mode + " "
	if m.q.running {
		sep += m.st.Muted.Render("running… ")
	} else if m.q.status != "" {
		sep += m.st.Muted.Render(m.q.status + " ")
	}
	out = append(out, m.st.Border.Render(sep+strings.Repeat("─", max(0, w-lipgloss.Width(sep)))))
	g := m.q.res
	if g.table == "" {
		g.setMessage(m.st.Muted.Render(fmt.Sprintf("%s runs the statement under the cursor · %s runs everything",
			m.km.Key(keymap.Query, "run"), m.km.Key(keymap.Query, "run_all"))))
	}
	out = append(out, g.lines(m.st, w, resH, focused && m.q.focusResults)...)
	return out
}

func (m Model) logLines() []string {
	if m.sess == nil {
		return nil
	}
	var out []string
	for _, e := range m.sess.Log() {
		line := m.st.Muted.Render(e.At.Format("15:04:05")+fmt.Sprintf(" %5dms ", e.Took.Milliseconds())) + oneLine(e.SQL)
		out = append(out, line)
		if e.Err != "" {
			out = append(out, "         "+m.st.Error.Render(oneLine(e.Err)))
		}
	}
	if len(out) == 0 {
		out = []string{m.st.Muted.Render("no queries yet")}
	}
	return out
}

func (m Model) overlay(screen string) string {
	if m.modal == modalPager {
		return m.pagerView(screen)
	}
	var title string
	var lines []string
	mw := min(m.w-4, 80)
	switch m.modal {
	case modalError:
		title = "Error"
		for _, l := range strings.Split(m.modalText, "\n") {
			lines = append(lines, strings.Split(lipgloss.Wrap(l, mw-4, " "), "\n")...)
		}
		for i := range lines {
			lines[i] = m.st.Error.Render(lines[i])
		}
		lines = append(lines, "", m.st.Muted.Render("press any key"))
	case modalConfirmStart:
		title = "Docker"
		lines = []string{m.modalText}
	case modalPassword:
		title = "Connect"
		name := ""
		if m.pending != nil {
			name = m.pending.conn.DisplayName()
		}
		lines = []string{name, "", m.pwInput.View(), "", m.st.Muted.Render("enter connect · esc cancel")}
		if m.pending != nil && m.pending.conn.Password == "keyring" {
			lines = append(lines, m.st.Muted.Render("saved to keyring after a successful connect"))
		}
	case modalDBPicker:
		title = "Database"
		h := min(len(m.dbPicker.items), m.h-8)
		lines = m.dbPicker.lines(m.st, mw-4, max(h, 1), true)
		if m.dbPicker.filtering || m.dbPicker.filter != "" {
			lines = append([]string{"/" + m.dbPicker.filter + "▏"}, lines...)
		}
	case modalHelp:
		title = "Keybindings"
		lines = m.helpLines()
	case modalRecord:
		title = "Record"
		lines = m.activeGrid().record(m.st, mw-4)
	case modalCommand:
		title = "Run SQL"
		lines = []string{m.input.View(), "", m.st.Muted.Render("enter run · esc cancel")}
	case modalFilter:
		title = "Filter " + m.grid.table
		lines = []string{m.input.View(), "", m.st.Muted.Render("a WHERE condition · enter apply (empty clears) · esc cancel")}
	case modalConfirmWrites:
		title = "Allow writes"
		lines = m.confirmWritesLines()
	case modalExportPath:
		title = m.ex.title()
		lines = []string{m.input.View(), "", m.st.Muted.Render("enter export · esc cancel · existing files are never overwritten")}
	case modalSaveName:
		title = "Save query"
		lines = []string{m.input.View(), "", m.st.Muted.Render("saved as .sql under ~/.config/omasql/queries/" + m.connID())}
	case modalConfirmDelete:
		title = "Delete"
		if m.confirmDel != nil {
			lines = []string{"Delete saved query " + m.confirmDel.Name + "? (y/n)"}
		}
	case modalConfirmSQL:
		title = "Confirm"
		if c := m.confirm; c != nil {
			for _, r := range c.reasons {
				lines = append(lines, m.st.Error.Render("⚠ "+r))
			}
			lines = append(lines, "", m.st.Muted.Render(oneLine(c.sql)), "")
			if c.target == "" {
				lines = append(lines, "Run it? (y/n)")
			} else {
				lines = append(lines, "Type "+m.st.FooterKey.Render(c.target)+" to run it on "+m.active.DisplayName()+":", m.input.View())
			}
		}
	case modalMenu:
		title = m.menuTitle
		lines = m.menuList.lines(m.st, mw-4, len(m.menuItems), true)
		lines = append(lines, "", m.st.Muted.Render("key or enter to choose · esc close"))
	case modalCellEdit:
		g := m.grid
		t := m.editTarget
		name, typ := "?", "the table reloaded"
		if t.seq == g.seq && t.col < len(g.cols) {
			name, typ = g.cols[t.col].Name, g.cols[t.col].Type
		}
		title = "Edit " + g.table + "." + name
		lines = []string{m.st.Muted.Render(typ), m.input.View(), "",
			m.st.Muted.Render("enter stage · ctrl+n NULL · esc cancel · e in the grid opens $EDITOR")}
	case modalCommit:
		title = fmt.Sprintf("Commit %d statements", len(m.commitStmts))
		for _, st := range m.commitStmts {
			lines = append(lines, st.Display)
		}
		lines = append(lines, "")
		if m.commitResult && m.commitJoins {
			lines = append(lines, "This joins the editor's transaction; if a row no longer matches, this whole batch is undone.",
				m.km.Key(keymap.Grid, "commit")+" in the results commits the transaction later. "+m.st.FooterKey.Render("y")+" apply · any other key cancels")
			break
		}
		if m.tx.Open {
			lines = append(lines, m.st.Error.Render("⚠ the editor has an open transaction — this commit may wait on its locks"), "")
		}
		if t := m.commitTarget(); t != "" {
			lines = append(lines, "Runs in one transaction. Type "+m.st.FooterKey.Render(t)+" to commit on "+m.active.DisplayName()+":", m.input.View())
		} else {
			lines = append(lines, "Runs in one transaction. "+m.st.FooterKey.Render("y")+" commit · any other key cancels")
		}
	case modalTxCommit:
		title = fmt.Sprintf("Commit transaction (%d writes)", len(m.tx.Writes))
		lines = m.txCommitLines()
	case modalTxGuard:
		title = "Open transaction"
		lines = m.txGuardLines()
	case modalTxRollback:
		title = "Roll back"
		lines = []string{fmt.Sprintf("roll back %d writes? (y/n)", len(m.tx.Writes))}
	case modalConfirmDiscard:
		title = "Discard"
		g := m.activeGrid()
		lines = []string{fmt.Sprintf("Discard %d staged changes on %s? (y/n)", g.pending(), g.table)}
	case modalConfirmQuit:
		title = "Quit"
		if g := m.staged(); g != nil {
			lines = []string{fmt.Sprintf("%d staged changes on %s haven't been committed. Quit anyway? (y/n)", g.pending(), g.table)}
		}
	case modalLog:
		title = "Command log"
		mw = m.w - 8
		lines = m.logLines()
	}
	maxH := max(1, m.h-6)
	if (m.modal == modalHelp || m.modal == modalRecord || m.modal == modalLog || m.modal == modalCommit || m.modal == modalTxCommit) && len(lines) > maxH {
		s := min(m.modalScroll, len(lines)-maxH)
		lines = lines[s : s+maxH]
	}
	w := mw
	for _, l := range lines {
		w = max(w, min(lipgloss.Width(l)+4, m.w-4))
	}
	if m.modal == modalLog {
		w = m.w - 4
		lines2 := make([]string, len(lines))
		for i, l := range lines {
			lines2[i] = fit(l, w-2)
		}
		lines = lines2
	}
	if m.modal == modalCommit {
		w = m.w - 4
		for i, l := range lines {
			lines[i] = fit(l, w-2)
		}
	} else if m.modal != modalRecord && m.modal != modalHelp && m.modal != modalDBPicker && m.modal != modalLog && m.modal != modalMenu {
		w = 0
		for _, l := range lines {
			w = max(w, lipgloss.Width(l))
		}
		w = min(max(w+4, 40), m.w-4)
	}
	b := box(m.st, title, lines, w, len(lines)+2, true)
	return placeOver(screen, b, m.w, m.h)
}

func (m Model) helpLines() []string {
	var out []string
	add := func(ctx keymap.Context, label string) {
		out = append(out, m.st.TitleFocused.Render(label))
		for _, e := range m.km.Help(ctx) {
			out = append(out, "  "+m.st.FooterKey.Render(fit(strings.Join(e.Keys, " "), 18))+" "+e.Desc)
		}
		out = append(out, "")
	}
	switch m.focus {
	case panelConns:
		add(keymap.Connections, "Connections")
	case panelTables:
		add(keymap.Tables, "Tables")
	case panelQuery:
		add(keymap.Queries, "Queries / History")
	case panelMain:
		if m.mainTab == mainQuery && !m.q.focusResults {
			add(keymap.Query, "Query editor (normal mode)")
			out = append(out, m.st.Muted.Render("  vim: h j k l w b e 0 ^ $ gg G · i a I A o O · x D C J · dd yy cc dw cw p P · u ctrl+r"), "")
		} else {
			add(keymap.Grid, "Grid")
			out = append(out, m.st.Muted.Render("  g g = first row · d d = delete row · edits are staged until c"), "")
		}
	}
	add(keymap.Universal, "Global")
	return out
}

// placeOver centres fg on top of bg.
func placeOver(bg, fg string, w, h int) string {
	fgLines := strings.Split(fg, "\n")
	bgLines := strings.Split(bg, "\n")
	fw := lipgloss.Width(fg)
	x := max(0, (w-fw)/2)
	y := max(0, (h-len(fgLines))/2)
	for i, l := range fgLines {
		row := y + i
		if row >= len(bgLines) {
			break
		}
		bl := bgLines[row]
		left := ansiCut(bl, 0, x)
		right := ansiCut(bl, x+fw, w)
		bgLines[row] = left + l + right
	}
	return strings.Join(bgLines, "\n")
}

// dialect is the connected server's SQL flavour (MySQL when not connected).
func (m Model) dialect() db.Dialect {
	if m.sess == nil {
		return db.MySQL
	}
	return m.sess.Info().DialectOf()
}
