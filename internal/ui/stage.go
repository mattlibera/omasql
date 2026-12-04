package ui

import (
	"bytes"
	"maps"
	"sort"

	"github.com/mattlibera/omasql/internal/db"
)

// Staged edits live on the data grid until committed or discarded. Rows are
// addressed by their index in g.rows; new rows are appended to g.rows.

type stageSnap struct {
	edits   map[int]map[int]db.Value
	deleted map[int]bool
	newRow  map[int]bool
	rows    [][]db.Value
	cur     int
}

func (g *grid) snap() stageSnap {
	s := stageSnap{
		edits:   map[int]map[int]db.Value{},
		deleted: maps.Clone(g.deleted),
		newRow:  maps.Clone(g.newRow),
		rows:    make([][]db.Value, len(g.rows)),
		cur:     g.cur,
	}
	for r, m := range g.edits {
		s.edits[r] = maps.Clone(m)
	}
	for i, row := range g.rows {
		if g.newRow[i] {
			row = append([]db.Value(nil), row...)
		}
		s.rows[i] = row
	}
	return s
}

func (g *grid) restoreSnap(s stageSnap) {
	g.edits, g.deleted, g.newRow, g.rows = s.edits, s.deleted, s.newRow, s.rows
	g.cur = min(s.cur, max(0, len(g.rows)-1))
	if g.deleted == nil {
		g.deleted = map[int]bool{}
	}
	if g.newRow == nil {
		g.newRow = map[int]bool{}
	}
}

// stage records an undo point before a change.
func (g *grid) stage() {
	g.hist = append(g.hist, g.snap())
	g.future = nil
	if g.edits == nil {
		g.edits = map[int]map[int]db.Value{}
	}
	if g.deleted == nil {
		g.deleted = map[int]bool{}
	}
	if g.newRow == nil {
		g.newRow = map[int]bool{}
	}
}

func (g *grid) undoStage() bool {
	n := len(g.hist)
	if n == 0 {
		return false
	}
	g.future = append(g.future, g.snap())
	g.restoreSnap(g.hist[n-1])
	g.hist = g.hist[:n-1]
	return true
}

func (g *grid) redoStage() bool {
	n := len(g.future)
	if n == 0 {
		return false
	}
	g.hist = append(g.hist, g.snap())
	g.restoreSnap(g.future[n-1])
	g.future = g.future[:n-1]
	return true
}

func (g *grid) clearStage() {
	g.edits, g.deleted, g.newRow = nil, nil, nil
	g.hist, g.future = nil, nil
	g.selected, g.rangeAnchor = nil, -1
}

// cell returns the value to display: staged if edited.
func (g *grid) cell(r, c int) db.Value {
	if e, ok := g.edits[r][c]; ok {
		return e
	}
	return g.rows[r][c]
}

func (g *grid) isEdited(r, c int) bool {
	_, ok := g.edits[r][c]
	return ok
}

func sameValue(a, b db.Value) bool {
	return a.Null == b.Null && a.Default == b.Default && bytes.Equal(a.Raw, b.Raw)
}

func (g *grid) setCell(r, c int, v db.Value) {
	if r >= len(g.rows) || c >= len(g.cols) {
		return
	}
	g.stage()
	if g.newRow[r] {
		g.rows[r][c] = v
		return
	}
	if sameValue(v, g.rows[r][c]) {
		delete(g.edits[r], c)
		if len(g.edits[r]) == 0 {
			delete(g.edits, r)
		}
		return
	}
	if g.edits[r] == nil {
		g.edits[r] = map[int]db.Value{}
	}
	g.edits[r][c] = v
}

// addRow appends a new row; from, if non-nil, is copied (primary key
// columns become DEFAULT so auto-increment keys work).
func (g *grid) addRow(from []db.Value) {
	g.stage()
	row := make([]db.Value, len(g.cols))
	for i, c := range g.cols {
		switch {
		case from == nil || c.PK:
			row[i] = db.Value{Default: true}
		default:
			row[i] = from[i]
		}
	}
	g.rows = append(g.rows, row)
	g.newRow[len(g.rows)-1] = true
	g.cur = len(g.rows) - 1
	g.computeWidths()
}

// toggleDelete marks rows deleted, or restores them if all are already marked.
func (g *grid) toggleDelete(rows []int) {
	if len(rows) == 0 {
		return
	}
	g.stage()
	all := true
	for _, r := range rows {
		if !g.deleted[r] {
			all = false
		}
	}
	for _, r := range rows {
		if all {
			delete(g.deleted, r)
		} else {
			g.deleted[r] = true
		}
	}
}

// selectedRows returns the range selection, toggled rows, or nil.
func (g *grid) selectedRows() []int {
	if g.rangeAnchor >= 0 {
		a, b := min(g.rangeAnchor, g.cur), max(g.rangeAnchor, g.cur)
		out := make([]int, 0, b-a+1)
		for r := a; r <= b; r++ {
			out = append(out, r)
		}
		return out
	}
	var out []int
	for r := range g.selected {
		out = append(out, r)
	}
	sort.Ints(out)
	return out
}

func (g *grid) isSelected(r int) bool {
	if g.rangeAnchor >= 0 {
		return r >= min(g.rangeAnchor, g.cur) && r <= max(g.rangeAnchor, g.cur)
	}
	return g.selected[r]
}

func (g *grid) pending() int {
	n := 0
	for r := range g.rows {
		switch {
		case g.newRow[r]:
			if !g.deleted[r] {
				n++
			}
		case g.deleted[r]:
			n++
		case len(g.edits[r]) > 0:
			n++
		}
	}
	return n
}

// changes converts staged state into row changes for the db layer.
func (g *grid) changes() []db.RowChange {
	var out []db.RowChange
	for r, row := range g.rows {
		switch {
		case g.newRow[r]:
			if g.deleted[r] {
				continue
			}
			set := map[int]db.Value{}
			for c, v := range row {
				set[c] = v
			}
			out = append(out, db.RowChange{Kind: db.ChangeInsert, Set: set})
		case g.deleted[r]:
			out = append(out, db.RowChange{Kind: db.ChangeDelete, PK: db.PKValues(g.cols, row), Orig: rowMap(row)})
		case len(g.edits[r]) > 0:
			out = append(out, db.RowChange{Kind: db.ChangeUpdate, PK: db.PKValues(g.cols, row), Set: maps.Clone(g.edits[r]), Orig: rowMap(row)})
		}
	}
	return out
}

func rowMap(row []db.Value) map[int]db.Value {
	m := make(map[int]db.Value, len(row))
	for i, v := range row {
		m[i] = v
	}
	return m
}

// originalLen is the number of rows loaded from the server (new rows are
// appended after them).
func (g *grid) originalLen() int {
	n := len(g.rows)
	for n > 0 && g.newRow[n-1] {
		n--
	}
	return n
}
