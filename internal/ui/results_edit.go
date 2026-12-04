package ui

import (
	"context"
	"errors"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/keymap"
)

// resultEdit is what's known about editing one query result: the table it
// comes from and, per result column, the table column (-1: read-only).
type resultEdit struct {
	src           db.ResultSource
	schema, table string
	cols          []db.Column // the table's columns
	colMap        []int
	why           string // why it can't be edited ("" once mapped)
	loading       bool
}

type resultSourceMsg struct {
	sess Session
	seq  int // runSeq
	idx  int
	cols []db.Column
	err  error
}

type resultCommitDoneMsg struct {
	sess  Session
	seq   int // runSeq
	idx   int
	n     int
	joins bool
	err   error
	tx    db.TxState
}

type resultRefreshMsg struct {
	sess Session
	seq  int
	idx  int
	res  db.Result
	err  error
	tx   db.TxState
}

const editHint = " — open the table from [2] to edit it"

// sourceCmd works out whether the shown result can be edited, loading its
// table's columns when needed; an already known source is applied to the
// grid.
func (m *Model) sourceCmd() tea.Cmd {
	r := m.q.current()
	if r == nil || !r.HasRows || m.sess == nil {
		return nil
	}
	i := m.q.resIdx
	if m.q.srcs == nil {
		m.q.srcs = map[int]*resultEdit{}
	}
	if e := m.q.srcs[i]; e != nil {
		m.applySource()
		return nil
	}
	src, why := db.ParseSource(m.dialect(), r.SQL)
	e := &resultEdit{src: src, why: why}
	m.q.srcs[i] = e
	if why != "" {
		return nil
	}
	// Unqualified names resolved in the database the statement ran in.
	e.schema, e.table = src.Schema, src.Table
	qualified := e.schema != ""
	if !qualified {
		e.schema = r.Database
	}
	if e.schema == "" {
		e.why = "no database selected"
		return nil
	}
	e.loading = true
	sess, seq, schema, table := m.sess, m.q.runSeq, e.schema, e.table
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cols, err := sess.ResultColumns(ctx, schema, table, qualified)
		return resultSourceMsg{sess: sess, seq: seq, idx: i, cols: cols, err: err}
	}
}

func (m Model) onResultSource(msg resultSourceMsg) Model {
	e := m.q.srcs[msg.idx]
	if msg.sess != m.sess || msg.seq != m.q.runSeq || e == nil || msg.idx >= len(m.q.results) {
		return m
	}
	e.loading = false
	switch {
	case msg.err != nil:
		e.why = "can't edit " + e.table + ": " + oneLine(msg.err.Error())
	case len(msg.cols) == 0:
		e.why = "can't find table " + e.table
	default:
		e.cols = msg.cols
		e.colMap, e.why = e.src.Map(m.dialect(), msg.cols, m.q.results[msg.idx].Columns)
	}
	if msg.idx == m.q.resIdx {
		m.applySource()
	}
	return m
}

// applySource marks the results grid's columns from the table (key,
// nullability, type) so the grid's editing rules apply.
func (m *Model) applySource() {
	e := m.q.srcs[m.q.resIdx]
	if e == nil || e.why != "" || e.loading {
		return
	}
	g := &m.q.res
	if len(g.cols) != len(e.colMap) {
		return
	}
	g.db, g.table = e.schema, e.table
	for i, ti := range e.colMap {
		if ti >= 0 {
			c := e.cols[ti]
			g.cols[i].PK, g.cols[i].Nullable, g.cols[i].Type = c.PK, c.Nullable, c.Type
		}
	}
}

// resultEditBlocked explains why the shown query result can't be edited.
func (m Model) resultEditBlocked() string {
	r := m.q.current()
	switch {
	case m.q.running:
		return "a statement is running"
	case r == nil || !r.HasRows:
		return "no result rows to edit"
	}
	e := m.q.srcs[m.q.resIdx]
	switch {
	case e == nil || e.loading:
		return "still checking whether this result can be edited"
	case e.why != "":
		return e.why + editHint
	}
	return ""
}

// cellBlocked is editBlocked plus the cursor column being editable.
func (m Model) cellBlocked() string {
	if why := m.editBlocked(); why != "" {
		return why
	}
	if m.mainTab != mainQuery {
		return ""
	}
	g := &m.q.res
	e := m.q.srcs[m.q.resIdx]
	if g.col < len(e.colMap) && e.colMap[g.col] < 0 {
		return g.cols[g.col].Name + " isn't a column of " + e.table + " — read-only"
	}
	return ""
}

// resultChanges converts staged result edits into row changes on the
// source table (keys in the table's key order).
func (m Model) resultChanges(e *resultEdit) []db.RowChange {
	g := &m.q.res
	at := map[int]int{} // table col → result col
	for ri, ti := range e.colMap {
		if ti >= 0 {
			at[ti] = ri
		}
	}
	pk := func(row []db.Value) []db.Value {
		var out []db.Value
		for ti, c := range e.cols {
			if c.PK {
				out = append(out, row[at[ti]])
			}
		}
		return out
	}
	orig := func(row []db.Value) map[int]db.Value {
		m := map[int]db.Value{}
		for ti, ri := range at {
			m[ti] = row[ri]
		}
		return m
	}
	var out []db.RowChange
	for r, row := range g.rows {
		switch {
		case g.deleted[r]:
			out = append(out, db.RowChange{Kind: db.ChangeDelete, PK: pk(row), Orig: orig(row)})
		case len(g.edits[r]) > 0:
			set := map[int]db.Value{}
			for c, v := range g.edits[r] {
				set[e.colMap[c]] = v
			}
			out = append(out, db.RowChange{Kind: db.ChangeUpdate, PK: pk(row), Set: set, Orig: orig(row)})
		}
	}
	return out
}

// joinsTx: result edits go into the editor's transaction when one is open
// or manual commit is on.
func (m Model) joinsTx() bool { return m.manual || m.tx.Open }

func (m Model) reviewResultCommit() (Model, tea.Cmd, bool) {
	g := &m.q.res
	if g.pending() == 0 {
		return m.flashErr("nothing staged"), nil, true
	}
	e := m.q.srcs[m.q.resIdx]
	if m.joinsTx() && m.tx.Failed {
		return m.flashErr("the transaction has failed — roll it back (" + m.km.Key(keymap.Grid, "discard") + ") first"), nil, true
	}
	stmts, err := db.BuildChanges(m.dialect(), e.schema, e.table, e.cols, m.resultChanges(e))
	if err != nil {
		return m.showError(err), nil, true
	}
	m.commitStmts, m.commitResult, m.commitJoins = stmts, true, m.joinsTx()
	m.modal = modalCommit
	m.modalScroll = 0
	if t := m.commitTarget(); t != "" {
		m.input.SetValue("")
		m.input.Prompt = "> "
		m.input.EchoMode = 0
		m.input.Focus()
	}
	return m, nil, true
}

// commitTarget is what the commit review asks to type ("" = y/n). Result
// edits joining the editor's transaction confirm with y/n; the typed name
// comes when that transaction is committed.
func (m Model) commitTarget() string {
	if m.commitResult && m.commitJoins {
		return ""
	}
	return m.confirmTarget()
}

func (m Model) applyResultCommit() (Model, tea.Cmd) {
	stmts, sess, seq, idx, joins := m.commitStmts, m.sess, m.q.runSeq, m.q.resIdx, m.commitJoins
	m.commitStmts, m.commitResult = nil, false
	m.committing = true
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	m.commitCancel = cancel
	return m, func() tea.Msg {
		defer cancel()
		// On the editor's connection either way, so the edits reach the rows
		// it showed (temporary tables, session settings).
		err := sess.ApplyInEditor(ctx, stmts, joins)
		return resultCommitDoneMsg{sess: sess, seq: seq, idx: idx, n: len(stmts), joins: joins, err: err, tx: sess.Tx()}
	}
}

func (m Model) onResultCommitDone(msg resultCommitDoneMsg) (Model, tea.Cmd) {
	m.committing, m.commitCancel = false, nil
	var txCmd tea.Cmd
	if msg.sess == m.sess {
		m, txCmd = m.applyTx(msg.tx)
	}
	if errors.Is(msg.err, db.ErrCancelled) || errors.Is(msg.err, context.Canceled) {
		return m.flashErr("cancelled — nothing from these edits was saved; they're still staged"), txCmd
	}
	if msg.err != nil {
		if errors.Is(msg.err, db.ErrTxFailed) {
			msg.err = fmt.Errorf("the transaction has failed — roll it back (%s) first", m.km.Key(keymap.Grid, "discard"))
		}
		return m.showError(fmt.Errorf("%w\n\nYour staged changes are still there.", msg.err)), txCmd
	}
	if msg.joins {
		m.q.joined = true
		m.flash = m.st.Ok.Render(fmt.Sprintf("%d statements added to the transaction — %s commits it",
			msg.n, m.km.Key(keymap.Grid, "commit")))
	} else {
		m.flash = m.st.Ok.Render(fmt.Sprintf("committed %d statements", msg.n))
	}
	if msg.sess != m.sess || msg.seq != m.q.runSeq || msg.idx >= len(m.q.results) {
		return m, txCmd
	}
	m.q.res.clearStage()
	return m, tea.Batch(txCmd, m.refreshResult(msg.idx))
}

// refreshResult re-runs result idx's statement on the editor's connection,
// so the grid shows what the server now has.
func (m *Model) refreshResult(idx int) tea.Cmd {
	stmt, sess, seq := m.q.results[idx].SQL, m.sess, m.q.runSeq
	ctx, cancel := context.WithCancel(context.Background())
	m.q.running, m.q.cancel = true, cancel
	m.q.status = "refreshing…"
	return func() tea.Msg {
		defer cancel()
		r, err := sess.Run(ctx, stmt)
		return resultRefreshMsg{sess: sess, seq: seq, idx: idx, res: r, err: err, tx: sess.Tx()}
	}
}

func (m Model) onResultRefresh(msg resultRefreshMsg) (Model, tea.Cmd) {
	var txCmd tea.Cmd
	if msg.sess == m.sess {
		m, txCmd = m.applyTx(msg.tx)
	}
	if msg.seq != m.q.runSeq || msg.idx >= len(m.q.results) {
		return m, txCmd
	}
	m.q.running, m.q.cancel = false, nil
	m.q.status = ""
	if msg.err != nil {
		m.q.res.setMessage(m.st.Error.Render("refreshing the result failed: " + oneLine(msg.err.Error())))
		return m, txCmd
	}
	cur, col, top, left := m.q.res.cur, m.q.res.col, m.q.res.top, m.q.res.left
	prev := m.q.results[msg.idx]
	msg.res.SQL = prev.SQL
	m.q.results[msg.idx] = msg.res
	if e := m.q.srcs[msg.idx]; e != nil && e.why == "" && !e.loading {
		e.colMap, e.why = e.src.Map(m.dialect(), e.cols, msg.res.Columns)
		if e.src.Schema == "" && msg.res.Database != prev.Database {
			// The rows now come from another database's table.
			e.why = "the selected database changed since this ran — run it again"
		}
	}
	m.showResult(msg.idx)
	g := &m.q.res
	g.cur, g.col = min(cur, max(0, len(g.rows)-1)), min(col, max(0, len(g.cols)-1))
	g.top, g.left = top, left
	return m, tea.Batch(txCmd, m.sourceCmd())
}

// staged returns the grid holding staged edits (the Data tab's first), or
// nil.
func (m *Model) staged() *grid {
	switch {
	case m.grid.pending() > 0:
		return &m.grid
	case m.q.res.pending() > 0:
		return &m.q.res
	}
	return nil
}
