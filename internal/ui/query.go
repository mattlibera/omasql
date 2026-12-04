package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/keymap"
	"github.com/mattlibera/omasql/internal/store"
)

const (
	mainData  = 0
	mainQuery = 2 // mainStructure = 1 lives in structure.go

	q3Saved   = 0
	q3History = 1
)

// queryState is the Query tab in the main view: a vim editor over a result grid.
type queryState struct {
	ed           vimEditor
	res          grid
	focusResults bool
	running      bool
	cancel       context.CancelFunc
	name, path   string // set when the buffer came from (or was saved to) a file
	status       string
	runSeq       int
	startedAt    time.Time
	results      []db.Result // one per statement from the last run
	resIdx       int
	srcs         map[int]*resultEdit // per result: can it be edited
	joined       bool                // result edits went into the editor's transaction
}

type pendingRun struct {
	sql     string
	all     bool
	reasons []string
	target  string // what the user must type to confirm ("" = y/n)
}

type queryDoneMsg struct {
	sess    Session
	seq     int
	sql     string
	results []db.Result
	err     error
	tx      db.TxState
}

type schemaMsg struct {
	database string
	columns  map[string][]string
}

func loadSchema(s Session, database string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := ctxT()
		defer cancel()
		cols, err := s.SchemaColumns(ctx, database)
		if err != nil {
			return nil
		}
		return schemaMsg{database, cols}
	}
}

type listsMsg struct {
	saved []store.SavedQuery
	hist  []store.HistoryEntry
}

type extEditDoneMsg struct {
	path string
	err  error
}

type savedMsg struct {
	name, path string
	err        error
}

func (m Model) connID() string {
	if m.active == nil {
		return ""
	}
	return m.active.ID
}

func (m Model) loadLists() tea.Cmd {
	id := m.connID()
	if id == "" {
		return nil
	}
	return func() tea.Msg {
		saved, _ := store.Queries(id)
		hist, _ := store.History(id, 200)
		return listsMsg{saved, hist}
	}
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func relTime(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func (m *Model) applyLists(msg listsMsg) {
	m.saved, m.history = msg.saved, msg.hist
	var si []item
	for _, q := range msg.saved {
		si = append(si, item{Title: q.Name, Right: relTime(q.ModTime)})
	}
	cur := m.savedList.cursor
	m.savedList.items = si
	m.savedList.cursor = min(cur, max(0, len(si)-1))
	var hi []item
	for _, h := range msg.hist {
		right := relTime(h.At)
		if h.Err != "" {
			right = "err " + right
		}
		hi = append(hi, item{Title: oneLine(h.SQL), Right: right, Dim: h.Err != ""})
	}
	m.histList.setItems(hi)
}

// openQuery loads text into the editor and focuses it.
func (m *Model) openQuery(text, name, path string) {
	m.q.ed = newEditor(text)
	m.q.ed.schema = m.schema
	m.q.ed.identQuote = rune(m.dialect().QuoteIdent("")[0])
	m.q.name, m.q.path, m.q.status = name, path, ""
	m.q.focusResults = false
	m.mainTab = mainQuery
	m.setFocus(panelMain)
}

// confirmTarget is what must be typed to confirm destructive SQL on a
// non-local connection.
func (m Model) confirmTarget() string {
	if m.active == nil || m.active.Env == "local" {
		return ""
	}
	if m.active.IsSQLite() {
		return filepath.Base(m.active.Path) // every SQLite file has a "main"
	}
	if m.database != "" {
		return m.database
	}
	if m.active.Database != "" {
		return m.active.Database
	}
	return m.active.ID
}

// startRun guards destructive statements, then runs.
func (m Model) startRun(sql string, all bool) (Model, tea.Cmd) {
	if m.sess == nil {
		return m.showError(errors.New("not connected")), nil
	}
	if m.q.running {
		return m, nil
	}
	if n := m.q.res.pending(); n > 0 {
		return m.flashErr(fmt.Sprintf("%d staged changes in the results — commit (%s) or discard (%s) first",
			n, m.km.Key(keymap.Grid, "commit"), m.km.Key(keymap.Grid, "discard"))), nil
	}
	if m.connecting != "" || m.switchingRO {
		// The session is about to be replaced, which would roll back
		// whatever this opens.
		return m.flashErr("switching connection — wait for it before running"), nil
	}
	var stmts []string
	for _, s := range db.Split(m.dialect(), sql) {
		stmts = append(stmts, s.Text)
	}
	if !all && len(stmts) > 1 {
		// Postgres would run them all while only one was checked.
		return m.flashErr(fmt.Sprintf("that's %d statements — run one at a time, or %s to run them all",
			len(stmts), m.km.Key(keymap.Query, "run_all"))), nil
	}
	if !all && len(stmts) == 1 {
		stmts = []string{sql}
	}
	if len(stmts) == 0 || strings.TrimSpace(stmts[0]) == "" {
		return m, nil
	}
	refuse, reasons, typed := m.runGuard(stmts)
	if refuse != "" {
		return m.flashErr(refuse), nil
	}
	if len(reasons) > 0 {
		target := ""
		if typed {
			target = m.confirmTarget()
		}
		m.confirm = &pendingRun{sql: sql, all: all, reasons: reasons, target: target}
		m.modal = modalConfirmSQL
		m.input.SetValue("")
		m.input.Prompt = "> "
		m.input.EchoMode = 0
		m.input.Focus()
		return m, nil
	}
	return m.execRun(sql, all)
}

func (m Model) execRun(sql string, all bool) (Model, tea.Cmd) {
	ctx, cancel := context.WithCancel(context.Background())
	m.q.running, m.q.cancel = true, cancel
	m.q.startedAt = time.Now()
	m.q.runSeq++
	m.q.srcs = nil
	m.q.res.setMessage(m.st.Muted.Render("running… (ctrl+c to cancel)"))
	seq, sess, connID := m.q.runSeq, m.sess, m.connID()
	return m, func() tea.Msg {
		defer cancel()
		var results []db.Result
		var err error
		if all {
			results, err = sess.RunAll(ctx, sql)
		} else {
			var r db.Result
			r, err = sess.Run(ctx, sql)
			if err == nil {
				results = []db.Result{r}
			}
		}
		e := store.HistoryEntry{At: time.Now(), SQL: strings.TrimSpace(sql)}
		for _, r := range results {
			e.TookMs += r.Took.Milliseconds()
			e.Rows += int64(len(r.Rows)) + r.Affected
		}
		if err != nil {
			e.Err = err.Error()
		}
		_ = store.AppendHistory(connID, e)
		return queryDoneMsg{sess: sess, seq: seq, sql: sql, results: results, err: err, tx: sess.Tx()}
	}
}

func (m Model) onQueryDone(msg queryDoneMsg) (Model, tea.Cmd) {
	var txCmd tea.Cmd
	if msg.sess != nil && msg.sess == m.sess {
		m, txCmd = m.applyTx(msg.tx)
	}
	if msg.seq != m.q.runSeq {
		return m, txCmd
	}
	m.q.running, m.q.cancel = false, nil
	notifyCmd := m.notifyDone(msg, time.Since(m.q.startedAt))
	m.q.results = msg.results
	m.q.status = ""
	switch {
	case errors.Is(msg.err, db.ErrCancelled):
		m.q.res.setMessage(m.st.Error.Render("cancelled"))
	case msg.err != nil:
		e := oneLine(msg.err.Error())
		if n := len(msg.results); n > 0 {
			e += fmt.Sprintf(" (%d earlier statements ran)", n)
		}
		m.q.res.setMessage(m.st.Error.Render(e))
	default:
		m.showResult(len(msg.results) - 1)
	}
	return m, tea.Batch(m.loadLists(), notifyCmd, txCmd, m.sourceCmd())
}

// showResult displays result i of the last run.
func (m *Model) showResult(i int) {
	if len(m.q.results) == 0 {
		m.q.res.setMessage(m.st.Muted.Render("no statements ran"))
		return
	}
	i = min(max(i, 0), len(m.q.results)-1)
	m.q.resIdx = i
	r := m.q.results[i]
	if r.HasRows {
		m.q.res.setResult(r.Columns, r.Rows, r.Truncated, r.Took)
	} else {
		s := fmt.Sprintf("%d rows affected · %dms", r.Affected, r.Took.Milliseconds())
		if r.LastInsertID > 0 {
			s += fmt.Sprintf(" · last insert id %d", r.LastInsertID)
		}
		m.q.res.setMessage(m.st.Ok.Render(s) + m.st.Muted.Render("  "+oneLine(r.SQL)))
	}
	if n := len(m.q.results); n > 1 {
		m.q.status = fmt.Sprintf("result %d/%d (%s/%s in results)", i+1, n,
			m.km.Key(keymap.Grid, "page_prev"), m.km.Key(keymap.Grid, "page_next"))
	}
}

func (m Model) runUnderCursor() (Model, tea.Cmd) {
	st, ok := db.StatementAtFor(m.dialect(), m.q.ed.Text(), m.q.ed.Offset())
	if !ok {
		return m, nil
	}
	return m.startRun(st.Text, false)
}

func editorCommand() []string {
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "nvim"
		if _, err := exec.LookPath(editor); err != nil {
			editor = "vi"
		}
	}
	return strings.Fields(editor)
}

// externalEdit hands the buffer to $EDITOR and reads it back afterwards.
func (m Model) externalEdit() tea.Cmd {
	f, err := os.CreateTemp("", "omasql-*.sql")
	if err != nil {
		return func() tea.Msg { return extEditDoneMsg{err: err} }
	}
	f.WriteString(m.q.ed.Text())
	f.Close()
	parts := editorCommand()
	cmd := exec.Command(parts[0], append(parts[1:], f.Name())...)
	return tea.ExecProcess(cmd, func(err error) tea.Msg { return extEditDoneMsg{path: f.Name(), err: err} })
}

func (m Model) onExtEditDone(msg extEditDoneMsg) Model {
	if msg.path != "" {
		defer os.Remove(msg.path)
	}
	if msg.err != nil {
		return m.showError(msg.err)
	}
	b, err := os.ReadFile(msg.path)
	if err != nil {
		return m.showError(err)
	}
	text := strings.TrimSuffix(string(b), "\n")
	if text != m.q.ed.Text() {
		m.q.ed.snapshot()
		row := m.q.ed.row
		m.q.ed.restore(edSnap{text: text, row: row})
	}
	return m
}

func (m Model) saveQuery(name string) tea.Cmd {
	id, text, path := m.connID(), m.q.ed.Text(), m.q.path
	return func() tea.Msg {
		if path != "" && name == "" {
			if !strings.HasSuffix(text, "\n") {
				text += "\n"
			}
			err := os.WriteFile(path, []byte(text), 0o600)
			return savedMsg{name: strings.TrimSuffix(path[strings.LastIndex(path, "/")+1:], ".sql"), path: path, err: err}
		}
		p, err := store.SaveQuery(id, name, text)
		return savedMsg{name: strings.TrimSuffix(p[strings.LastIndex(p, "/")+1:], ".sql"), path: p, err: err}
	}
}

// universal actions still available while typing commands in the editor
var editorUniversal = map[string]bool{
	"help": true, "prev_tab": true, "next_tab": true, "command": true, "log": true,
	"screen_next": true, "screen_prev": true, "focus_1": true, "focus_2": true, "focus_3": true,
	"toggle_readonly": true, "toggle_manual_commit": true,
}

func (m Model) onEditorKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := k.String()
	ed := &m.q.ed
	if ed.visual != visualNone {
		if a, ok := m.km.MatchOnly(keymap.Query, key); ok && (a == "run" || a == "run_all" || a == "explain") {
			text := ed.selectedText()
			ed.visual = visualNone
			if a == "explain" {
				return m.startRun("EXPLAIN "+strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), ";")), false)
			}
			return m.startRun(text, true)
		}
		if ed.handleKey(k) {
			return m, nil
		}
		if a, ok := m.km.MatchOnly(keymap.Universal, key); ok && editorUniversal[string(a)] {
			return m.universalAction(string(a))
		}
		return m, nil
	}
	if ed.insert {
		if a, ok := m.km.MatchOnly(keymap.Query, key); ok && (a == "run_all" || a == "save") {
			return m.queryAction(string(a))
		}
		ed.handleKey(k)
		return m, nil
	}
	if ed.pending == "" {
		if a, ok := m.km.MatchOnly(keymap.Query, key); ok {
			return m.queryAction(string(a))
		}
		if a, ok := m.km.MatchOnly(keymap.Universal, key); ok && editorUniversal[string(a)] {
			return m.universalAction(string(a))
		}
	}
	ed.handleKey(k)
	return m, nil
}

func (m Model) queryAction(a string) (tea.Model, tea.Cmd) {
	switch a {
	case "run":
		return m.runUnderCursor()
	case "run_all":
		return m.startRun(m.q.ed.Text(), true)
	case "explain":
		st, ok := db.StatementAtFor(m.dialect(), m.q.ed.Text(), m.q.ed.Offset())
		if !ok {
			return m, nil
		}
		return m.startRun("EXPLAIN "+st.Text, false)
	case "external_editor":
		return m, m.externalEdit()
	case "save":
		if m.connID() == "" {
			return m.showError(errors.New("connect first to save queries")), nil
		}
		if m.q.path != "" {
			return m, m.saveQuery("")
		}
		m.modal = modalSaveName
		m.input.SetValue("")
		m.input.Prompt = "name: "
		m.input.EchoMode = 0
		m.input.Focus()
	case "switch_pane":
		m.q.focusResults = !m.q.focusResults
	case "back":
		m.setFocus(m.lastSide)
	}
	return m, nil
}

// current is the result shown in the results pane, if any.
func (q *queryState) current() *db.Result {
	if q.resIdx < 0 || q.resIdx >= len(q.results) {
		return nil
	}
	return &q.results[q.resIdx]
}
