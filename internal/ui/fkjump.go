package ui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/keymap"
)

// maxJumps bounds the ctrl+o stack.
const maxJumps = 100

// jumpMark is a place in the Data tab: where a jump started (to come back
// to), or where it goes (fresh: first page, cursor on the first row).
type jumpMark struct {
	db, table, kind string
	where, sortCol  string
	sortDesc        bool
	fresh           bool

	req                          db.PageRequest
	pk                           pageKind
	start                        int
	startKnown, hasPrev, hasNext bool
	cur, col, top, left          int
}

type fkMsg struct {
	sess               Session
	key                string
	seq, gen, cur, col int
	fks                []db.ForeignKey
	err                error
}

func fkKey(database, table string) string { return database + "\x00" + table }

// jumpBlocked is why the grid can't be left right now, or "".
func (m Model) jumpBlocked() string {
	if why := m.busy(); why != "" {
		return why
	}
	if n := m.grid.pending(); n > 0 {
		return fmt.Sprintf("%d staged changes on %s — commit (%s) or discard (%s) before switching tables",
			n, m.grid.table, m.km.Key(keymap.Grid, "commit"), m.km.Key(keymap.Grid, "discard"))
	}
	return ""
}

// followFK opens the row the foreign key under the cursor points at.
func (m Model) followFK() (Model, tea.Cmd) {
	g := &m.grid
	if m.sess == nil || g.table == "" || g.static || g.cols == nil || g.cur >= len(g.rows) || g.col >= len(g.cols) {
		return m, nil
	}
	if why := m.jumpBlocked(); why != "" {
		return m.flashErr(why), nil
	}
	if g.cell(g.cur, g.col).Null {
		return m.flashErr(g.cols[g.col].Name + " is NULL"), nil
	}
	key := fkKey(g.db, g.table)
	if fks, ok := m.fks[key]; ok {
		return m.jumpVia(fks)
	}
	sess, database, table := m.sess, g.db, g.table
	msg := fkMsg{sess: sess, key: key, seq: g.seq, gen: g.gen, cur: g.cur, col: g.col}
	return m, func() tea.Msg {
		ctx, cancel := ctxT()
		defer cancel()
		st, err := sess.Structure(ctx, database, table)
		msg.err = err
		if st != nil {
			msg.fks = st.ForeignKeys
		}
		return msg
	}
}

// onFK caches a table's foreign keys and jumps, unless the cursor has
// moved since gd was pressed.
func (m Model) onFK(msg fkMsg) (Model, tea.Cmd) {
	if msg.sess != m.sess {
		return m, nil
	}
	if msg.err != nil {
		return m.flashErr("foreign keys: " + msg.err.Error()), nil
	}
	if m.fks == nil {
		m.fks = map[string][]db.ForeignKey{}
	}
	m.fks[msg.key] = msg.fks
	g := &m.grid
	if m.mainTab != mainData || fkKey(g.db, g.table) != msg.key || g.seq != msg.seq || g.gen != msg.gen ||
		g.cur != msg.cur || g.col != msg.col {
		return m, nil
	}
	return m.jumpVia(msg.fks)
}

func (m Model) jumpVia(fks []db.ForeignKey) (Model, tea.Cmd) {
	g := &m.grid
	if why := m.jumpBlocked(); why != "" {
		return m.flashErr(why), nil
	}
	name := g.cols[g.col].Name
	var fk *db.ForeignKey
	for i := range fks {
		for _, c := range fks[i].Columns {
			if c == name && fk == nil {
				fk = &fks[i]
			}
		}
	}
	if fk == nil {
		return m.flashErr(name + " is not part of a foreign key"), nil
	}
	d := m.dialect()
	var conds []string
	for i, c := range fk.Columns {
		ci := -1
		for j, col := range g.cols {
			if col.Name == c {
				ci = j
			}
		}
		if ci < 0 || i >= len(fk.RefColumns) {
			return m.flashErr(fk.Name + ": column " + c + " isn't in this grid"), nil
		}
		v := g.cell(g.cur, ci)
		if v.Null {
			return m.flashErr(c + " is NULL"), nil
		}
		conds = append(conds, d.QuoteIdent(fk.RefColumns[i])+" = "+d.QuoteLiteral(v))
	}
	to := jumpMark{db: fk.RefSchema, table: fk.RefTable, where: strings.Join(conds, " AND "), fresh: true}
	if to.db == "" {
		to.db = g.db
	}
	m.jumps = append(m.jumps, m.markHere())
	if len(m.jumps) > maxJumps {
		m.jumps = m.jumps[len(m.jumps)-maxJumps:]
	}
	m.flash = ""
	return m, m.openMark(to)
}

// jumpBack returns to where the last jump started.
func (m Model) jumpBack() (Model, tea.Cmd) {
	if len(m.jumps) == 0 {
		return m.flashErr("no earlier jump"), nil
	}
	if why := m.jumpBlocked(); why != "" {
		return m.flashErr(why), nil
	}
	j := m.jumps[len(m.jumps)-1]
	m.jumps = m.jumps[: len(m.jumps)-1 : len(m.jumps)-1]
	m.flash = ""
	return m, m.openMark(j)
}

func (m Model) markHere() jumpMark {
	g := m.grid
	return jumpMark{db: g.db, table: g.table, kind: g.kind, where: g.where, sortCol: g.sortCol, sortDesc: g.sortDesc,
		req: g.lastReq, pk: g.lastKind, start: g.start, startKnown: g.startKnown, hasPrev: g.hasPrev, hasNext: g.hasNext,
		cur: g.cur, col: g.col, top: g.top, left: g.left}
}

// openMark shows j in the Data tab, switching database/schema first when
// it lives elsewhere (tablesMsg finishes the job via m.landing).
func (m *Model) openMark(j jumpMark) tea.Cmd {
	m.previewSeq++ // a pending preview of the [2] selection mustn't win
	m.mainTab = mainData
	if j.db != m.database {
		m.landing = &j
		return loadTables(m.sess, j.db)
	}
	var approx int64
	kind := j.kind
	for _, t := range m.tables {
		if t.Name == j.table {
			approx = t.ApproxRows
			if kind == "" {
				kind = t.Kind
			}
		}
	}
	if kind == "" {
		kind = "table"
	}
	m.grid.reset(j.db, j.table, approx)
	m.grid.kind = kind
	m.grid.where, m.grid.sortCol, m.grid.sortDesc = j.where, j.sortCol, j.sortDesc
	if !j.fresh {
		m.grid.restore = &j
	}
	for i, it := range m.tableList.items {
		if it.Title == j.table {
			m.tableList.selectIndex(i)
		}
	}
	return loadCols(m.sess, m.grid.seq, j.db, j.table)
}

// restoreRequest is the page to fetch after the columns load: the saved
// one when going back, else the first.
func (g *grid) restoreRequest() (db.PageRequest, pageKind) {
	if r := g.restore; r != nil && r.req.Table == g.table {
		req := r.req
		req.Columns = g.cols
		return req, r.pk
	}
	req, _ := g.request(pageFirst)
	return req, pageFirst
}

// finishRestore puts the cursor and paging state back after a jump back.
func (g *grid) finishRestore() {
	r := g.restore
	g.restore = nil
	if r == nil {
		return
	}
	g.start, g.startKnown, g.hasPrev = r.start, r.startKnown, r.hasPrev
	g.cur = min(r.cur, max(0, len(g.rows)-1))
	g.col = min(r.col, max(0, len(g.cols)-1))
	g.top = min(r.top, g.cur)
	g.left = r.left
}
