package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"omasql/internal/db"
	"omasql/internal/keymap"
	"omasql/internal/store"
)

const (
	mainData  = 0
	mainQuery = 1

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
}

type pendingRun struct {
	sql     string
	all     bool
	reasons []string
	target  string // what the user must type to confirm ("" = y/n)
}

type queryDoneMsg struct {
	seq int
	sql string
	res db.Result
	n   int
	all bool
	err error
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
	stmts := []string{sql}
	if all {
		stmts = nil
		for _, s := range db.SplitStatements(sql) {
			stmts = append(stmts, s.Text)
		}
	}
	if len(stmts) == 0 || strings.TrimSpace(stmts[0]) == "" {
		return m, nil
	}
	var reasons []string
	for _, s := range stmts {
		if k, why := db.Classify(s); k == db.KindDestructive {
			reasons = append(reasons, why)
		}
	}
	if len(reasons) > 0 {
		m.confirm = &pendingRun{sql: sql, all: all, reasons: reasons, target: m.confirmTarget()}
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
	m.q.runSeq++
	m.q.res.setMessage(m.st.Muted.Render("running… (ctrl+c to cancel)"))
	seq, sess, connID := m.q.runSeq, m.sess, m.connID()
	return m, func() tea.Msg {
		defer cancel()
		var res db.Result
		var n int
		var err error
		if all {
			res, n, err = sess.RunAll(ctx, sql)
		} else {
			res, err = sess.Run(ctx, sql)
			n = 1
		}
		e := store.HistoryEntry{At: time.Now(), SQL: strings.TrimSpace(sql), TookMs: res.Took.Milliseconds(), Rows: int64(len(res.Rows)) + res.Affected}
		if err != nil {
			e.Err = err.Error()
		}
		_ = store.AppendHistory(connID, e)
		return queryDoneMsg{seq: seq, sql: sql, res: res, n: n, all: all, err: err}
	}
}

func (m Model) onQueryDone(msg queryDoneMsg) (Model, tea.Cmd) {
	if msg.seq != m.q.runSeq {
		return m, nil
	}
	m.q.running, m.q.cancel = false, nil
	r := msg.res
	switch {
	case errors.Is(msg.err, db.ErrCancelled):
		m.q.res.setMessage(m.st.Error.Render("cancelled"))
	case msg.err != nil:
		m.q.res.setMessage(m.st.Error.Render(oneLine(msg.err.Error())))
	case r.HasRows:
		m.q.res.setResult(r.Columns, r.Rows, r.Truncated, r.Took)
	default:
		s := fmt.Sprintf("%d rows affected · %dms", r.Affected, r.Took.Milliseconds())
		if r.LastInsertID > 0 {
			s += fmt.Sprintf(" · last insert id %d", r.LastInsertID)
		}
		if msg.all && msg.n > 1 {
			s = fmt.Sprintf("%d statements ran · last: %s", msg.n, s)
		}
		m.q.res.setMessage(m.st.Ok.Render(s))
	}
	if msg.all && msg.n > 1 && r.HasRows && msg.err == nil {
		m.q.status = fmt.Sprintf("%d statements ran; showing the last result", msg.n)
	} else {
		m.q.status = ""
	}
	return m, m.loadLists()
}

func (m Model) runUnderCursor() (Model, tea.Cmd) {
	st, ok := db.StatementAt(m.q.ed.Text(), m.q.ed.Offset())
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
}

func (m Model) onEditorKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := k.String()
	ed := &m.q.ed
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
