package ui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"omasql/internal/db"
	"omasql/internal/theme"
)

type pageKind int

const (
	pageFirst pageKind = iota
	pageNext
	pagePrev
	pageLast
	pageReload // re-run the last request after a commit
)

// grid is the read-only data view in the main panel.
type grid struct {
	seq        int // bumps on every table change; stale responses are dropped
	db, table  string
	approxRows int64
	cols       []db.Column
	rows       [][]db.Value
	widths     []int
	keyset     bool
	hasNext    bool
	hasPrev    bool
	start      int
	startKnown bool
	offset     int
	limit      int
	took       time.Duration
	loading    bool
	err        error
	cur, col   int
	top, left  int
	pendingG   bool
	viewH      int // rows visible last render, for half-page moves
	viewCols   int // columns visible last render, for H/L

	static    bool // query result: no paging
	truncated bool
	message   string // shown instead of rows (e.g. "3 rows affected")

	where    string // filter bar condition
	sortCol  string
	sortDesc bool

	kind     string // "table" | "view"
	lastReq  db.PageRequest
	lastKind pageKind

	// staged edits (see stage.go)
	edits       map[int]map[int]db.Value
	deleted     map[int]bool
	newRow      map[int]bool
	hist        []stageSnap
	future      []stageSnap
	selected    map[int]bool
	rangeAnchor int
	pendingD    bool
}

// setResult shows a query result in the grid.
func (g *grid) setResult(names []string, rows [][]db.Value, truncated bool, took time.Duration) {
	cols := make([]db.Column, len(names))
	for i, n := range names {
		cols[i] = db.Column{Name: n}
	}
	*g = grid{seq: g.seq + 1, static: true, cols: cols, rows: rows, truncated: truncated, took: took, table: "result", keyset: true, startKnown: true, rangeAnchor: -1}
	g.computeWidths()
}

// setMessage shows a non-row outcome (exec result, error, running…).
func (g *grid) setMessage(msg string) {
	*g = grid{seq: g.seq + 1, static: true, message: msg, table: "result", rangeAnchor: -1}
}

func (g *grid) reset(database, table string, approx int64) {
	same := g.db == database && g.table == table
	where, sortCol, sortDesc := g.where, g.sortCol, g.sortDesc
	*g = grid{seq: g.seq + 1, db: database, table: table, approxRows: approx, loading: true, limit: g.limit, rangeAnchor: -1}
	if same { // a refresh keeps the filter and sort
		g.where, g.sortCol, g.sortDesc = where, sortCol, sortDesc
	}
	if g.limit == 0 {
		g.limit = 200
	}
}

func (g *grid) request(k pageKind) (db.PageRequest, bool) {
	r := db.PageRequest{DB: g.db, Table: g.table, Columns: g.cols, Limit: g.limit, Where: g.where, Sort: g.sortCol, Desc: g.sortDesc}
	if g.cols == nil || g.static {
		return r, false
	}
	_, pk := db.KeyColumns(r)
	switch k {
	case pageFirst:
	case pageNext:
		if !g.hasNext || len(g.rows) == 0 {
			return r, false
		}
		if pk {
			r.After = db.KeyValues(r, g.rows[len(g.rows)-1])
		} else {
			r.Offset = g.offset + g.limit
		}
	case pagePrev:
		if !g.hasPrev || len(g.rows) == 0 {
			return r, false
		}
		if pk {
			r.Before = db.KeyValues(r, g.rows[0])
		} else {
			r.Offset = max(0, g.offset-g.limit)
		}
	case pageLast:
		if !pk || !g.hasNext {
			return r, false
		}
		r.Last = true
	}
	return r, true
}

func (g *grid) apply(k pageKind, req db.PageRequest, p db.Page) {
	prevLen := len(g.rows)
	g.clearStage()
	if k == pageReload {
		cur := g.cur
		g.loading, g.err = false, nil
		g.rows, g.took = p.Rows, p.Took
		if g.lastKind == pagePrev || g.lastKind == pageLast {
			g.hasPrev = p.HasMore
		} else {
			g.hasNext = p.HasMore
		}
		g.cur = min(cur, max(0, len(g.rows)-1))
		g.computeWidths()
		return
	}
	g.lastReq, g.lastKind = req, k
	g.loading, g.err = false, nil
	g.rows, g.keyset, g.took = p.Rows, p.Keyset, p.Took
	if !p.Keyset {
		g.offset = req.Offset
		g.start, g.startKnown = req.Offset, true
		g.hasPrev, g.hasNext = req.Offset > 0, p.HasMore
	} else {
		switch k {
		case pageFirst:
			g.start, g.startKnown = 0, true
			g.hasPrev, g.hasNext = false, p.HasMore
		case pageNext:
			g.start += prevLen
			g.hasPrev, g.hasNext = true, p.HasMore
		case pagePrev:
			g.start -= len(p.Rows)
			g.hasPrev, g.hasNext = p.HasMore, true
			if !p.HasMore {
				g.start, g.startKnown = 0, true
			}
		case pageLast:
			g.startKnown = !p.HasMore
			g.start = 0
			g.hasPrev, g.hasNext = p.HasMore, false
		}
	}
	g.cur, g.top = 0, 0
	if k == pagePrev || k == pageLast {
		g.cur = max(0, len(g.rows)-1)
	}
	g.computeWidths()
}

func (g *grid) computeWidths() {
	g.widths = make([]int, len(g.cols))
	for i, c := range g.cols {
		hw := lipgloss.Width(c.Name)
		if c.PK {
			hw += 2
		}
		if c.Name == g.sortCol {
			hw += 2
		}
		ws := make([]int, 0, len(g.rows))
		for _, r := range g.rows {
			ws = append(ws, lipgloss.Width(CellText(r[i])))
		}
		sort.Ints(ws)
		p95 := 0
		if len(ws) > 0 {
			p95 = ws[(len(ws)-1)*95/100]
		}
		g.widths[i] = min(max(max(hw, p95), 4), 40)
	}
}

// action handles a grid keymap action. It returns a page to fetch, if any.
func (g *grid) action(a string) (pageKind, bool) {
	wasG := g.pendingG
	g.pendingG = false
	n := len(g.rows)
	half := max(1, g.viewH/2)
	switch a {
	case "down":
		g.cur = min(g.cur+1, max(0, n-1))
	case "up":
		g.cur = max(g.cur-1, 0)
	case "left", "word_prev":
		g.col = max(g.col-1, 0)
	case "right", "word_next":
		g.col = min(g.col+1, max(0, len(g.cols)-1))
	case "row_start":
		g.col = 0
	case "row_end":
		g.col = max(0, len(g.cols)-1)
	case "top":
		if wasG {
			g.cur = 0
		} else {
			g.pendingG = true
		}
	case "bottom":
		g.cur = max(0, n-1)
	case "scroll_left":
		g.col = max(g.col-max(1, g.viewCols/2), 0)
	case "scroll_right":
		g.col = min(g.col+max(1, g.viewCols/2), max(0, len(g.cols)-1))
	case "screen_down":
		if n > 0 && g.cur >= n-1 && g.hasNext && !g.static {
			return pageNext, true
		}
		full := max(1, g.viewH)
		g.cur = min(g.cur+full, max(0, n-1))
		g.top = min(g.top+full, max(0, n-full))
	case "screen_up":
		if g.cur == 0 && g.hasPrev && !g.static {
			return pagePrev, true
		}
		full := max(1, g.viewH)
		g.cur = max(g.cur-full, 0)
		g.top = max(g.top-full, 0)
	case "half_down":
		g.cur = min(g.cur+half, max(0, n-1))
	case "half_up":
		g.cur = max(g.cur-half, 0)
	case "page_next":
		return pageNext, true
	case "page_prev":
		return pagePrev, true
	case "page_first":
		return pageFirst, true
	case "page_last":
		return pageLast, true
	}
	return 0, false
}

func (g *grid) status(st theme.Styles) string {
	if g.table == "" {
		return ""
	}
	if g.loading {
		return st.Muted.Render(" loading…")
	}
	if g.static {
		s := fmt.Sprintf(" %d rows · %dms", len(g.rows), g.took.Milliseconds())
		if g.truncated {
			s += st.Error.Render(fmt.Sprintf(" · showing the first %d rows", db.MaxResultRows))
		}
		return s
	}
	var parts []string
	if len(g.rows) == 0 {
		parts = append(parts, "no rows")
	} else if g.startKnown {
		parts = append(parts, fmt.Sprintf("rows %d–%d", g.start+1, g.start+len(g.rows)))
	} else {
		parts = append(parts, fmt.Sprintf("last %d rows", len(g.rows)))
	}
	if g.where != "" {
		parts = append(parts, lipgloss.NewStyle().Foreground(st.P.Accent).Render("filter: "+cut(oneLine(g.where), 40)))
	} else if g.approxRows > 0 {
		parts = append(parts, "~"+humanRows(g.approxRows)+" total")
	}
	parts = append(parts, fmt.Sprintf("%dms", g.took.Milliseconds()))
	nav := ""
	if g.hasPrev {
		nav += "◂ prev "
	}
	if g.hasNext {
		nav += "next ▸"
	} else if len(g.rows) > 0 {
		nav += "end"
	}
	parts = append(parts, nav)
	if n := g.pending(); n > 0 {
		parts = append(parts, lipgloss.NewStyle().Foreground(st.P.Yellow).Render(fmt.Sprintf("%d staged", n)))
	}
	if sel := len(g.selectedRows()); sel > 0 {
		parts = append(parts, fmt.Sprintf("%d selected", sel))
	}
	if !g.keyset && len(g.cols) > 0 {
		if g.sortCol != "" {
			parts = append(parts, st.Muted.Render("offset paging"))
		} else {
			parts = append(parts, st.Error.Render("unordered (no primary key)"))
		}
	}
	return " " + strings.Join(parts, st.Muted.Render(" · "))
}

// scrollTo keeps the cursor cell visible in a w×bodyH viewport.
func (g *grid) scrollTo(w, bodyH int) {
	if len(g.widths) != len(g.cols) {
		g.computeWidths()
	}
	g.viewH = bodyH
	if g.cur < g.top {
		g.top = g.cur
	}
	if g.cur >= g.top+bodyH {
		g.top = g.cur - bodyH + 1
	}
	if g.col < g.left {
		g.left = g.col
	}
	for g.left < g.col {
		used := 0
		for i := g.left; i <= g.col; i++ {
			used += g.widths[i] + 1
		}
		if used <= w {
			break
		}
		g.left++
	}
	g.viewCols = 0
	w2 := 0
	for i := g.left; i < len(g.cols) && w2+g.widths[i]+1 <= w; i++ {
		w2 += g.widths[i] + 1
		g.viewCols++
	}
}

// lines renders header, rows and status into w×h.
func (g *grid) lines(st theme.Styles, w, h int, focused bool) []string {
	if g.err != nil {
		return []string{st.Error.Render(" " + g.err.Error())}
	}
	if g.message != "" {
		return []string{" " + g.message}
	}
	if g.table == "" {
		return []string{st.Muted.Render(" select a table")}
	}
	if g.cols == nil {
		return []string{st.Muted.Render(" loading…")}
	}
	bodyH := max(1, h-2)
	g.scrollTo(w, bodyH)
	var visCols []int
	used := 0
	for i := g.left; i < len(g.cols); i++ {
		if used >= w {
			break
		}
		visCols = append(visCols, i)
		used += g.widths[i] + 1
	}

	var hdr strings.Builder
	for _, i := range visCols {
		name := g.cols[i].Name
		s := st.Header
		if g.cols[i].PK {
			name = "◆ " + name
			s = st.HeaderPK
		}
		if g.cols[i].Name == g.sortCol {
			name += map[bool]string{false: " ▲", true: " ▼"}[g.sortDesc]
		}
		hdr.WriteString(" " + s.Render(fit(name, g.widths[i])))
	}
	out := []string{fit(hdr.String(), w)}

	editedSt := lipgloss.NewStyle().Foreground(st.P.Yellow)
	newSt := lipgloss.NewStyle().Foreground(st.P.Green)
	delSt := lipgloss.NewStyle().Foreground(st.P.Red).Strikethrough(true)
	for r := g.top; r < len(g.rows) && r < g.top+bodyH; r++ {
		var b strings.Builder
		for _, i := range visCols {
			v := g.cell(r, i)
			txt := fit(CellText(v), g.widths[i])
			var cell string
			switch {
			case r == g.cur && focused && i == g.col:
				cell = st.Cursor.Render(txt)
			case g.deleted[r]:
				cell = delSt.Render(txt)
			case g.newRow[r]:
				cell = newSt.Render(txt)
			case g.isEdited(r, i):
				cell = editedSt.Render(txt)
			default:
				cell = RenderCell(st, v, g.widths[i])
			}
			if (r == g.cur && focused) || g.isSelected(r) {
				if !(r == g.cur && focused && i == g.col) {
					cell = st.CursorRow.Render(ansiStrip(cell))
					if g.deleted[r] || g.newRow[r] || g.isEdited(r, i) {
						cell = lipgloss.NewStyle().Background(st.P.Selection).Inherit(pick(g, r, i, editedSt, newSt, delSt)).Render(txt)
					}
				}
				b.WriteString(st.CursorRow.Render(" ") + cell)
				continue
			}
			marker := " "
			if g.deleted[r] {
				marker = delSt.Strikethrough(false).Render("-")
			} else if g.newRow[r] {
				marker = newSt.Render("+")
			} else if len(g.edits[r]) > 0 && i == visCols[0] {
				marker = editedSt.Render("~")
			}
			if i != visCols[0] {
				marker = " "
			}
			b.WriteString(marker + cell)
		}
		out = append(out, fit(b.String(), w))
	}
	for len(out) < h-1 {
		out = append(out, "")
	}
	out = append(out, fit(g.status(st), w))
	return out
}

// record renders the current row vertically for the record view.
func (g *grid) record(st theme.Styles, w int) []string {
	if g.cur >= len(g.rows) {
		return nil
	}
	nameW := 0
	for _, c := range g.cols {
		nameW = max(nameW, lipgloss.Width(c.Name))
	}
	nameW = min(nameW, 30)
	valW := max(10, w-nameW-3)
	var out []string
	for i, c := range g.cols {
		v := g.cell(g.cur, i)
		label := st.Header.Render(fit(c.Name, nameW))
		if c.PK {
			label = st.HeaderPK.Render(fit(c.Name, nameW))
		}
		var wrapped []string
		for _, l := range strings.Split(FullText(v), "\n") {
			wrapped = append(wrapped, strings.Split(lipgloss.Wrap(l, valW, ""), "\n")...)
		}
		for j, l := range wrapped {
			if v.Null {
				l = st.Null.Render(l)
			}
			if j == 0 {
				out = append(out, label+" │ "+l)
			} else {
				out = append(out, strings.Repeat(" ", nameW)+" │ "+l)
			}
		}
	}
	return out
}

func pick(g *grid, r, i int, edited, added, del lipgloss.Style) lipgloss.Style {
	switch {
	case g.deleted[r]:
		return del
	case g.newRow[r]:
		return added
	}
	return edited
}

func ansiStrip(s string) string { return ansi.Strip(s) }
