package ui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/theme"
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
	gen        int // bumps whenever rows are replaced (a reload shifts row indexes)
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

	prefs    map[string]*colPrefs // per table, kept across table switches
	where    string               // filter bar condition
	sortCol  string
	sortDesc bool

	kind     string    // "table" | "view"
	restore  *jumpMark // set while going back: page to refetch, cursor to restore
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
	where, sortCol, sortDesc, kind := g.where, g.sortCol, g.sortDesc, g.kind
	*g = grid{seq: g.seq + 1, db: database, table: table, approxRows: approx, loading: true, limit: g.limit, rangeAnchor: -1, prefs: g.prefs}
	if same { // a refresh keeps the filter, the sort, and "this is a view"
		g.where, g.sortCol, g.sortDesc, g.kind = where, sortCol, sortDesc, kind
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
	g.gen++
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
		g.growWidths()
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
	g.growWidths()
}

// growWidths recomputes widths for a new page of the same table without
// letting columns shrink, so the layout doesn't jump while paging.
func (g *grid) growWidths() {
	old := g.widths
	g.computeWidths()
	if len(old) == len(g.widths) {
		for i := range old {
			g.widths[i] = max(g.widths[i], old[i])
		}
	}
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
		g.moveCol(-1)
	case "right", "word_next":
		g.moveCol(1)
	case "row_start":
		g.moveCol(-len(g.cols))
	case "row_end":
		g.moveCol(len(g.cols))
	case "top":
		if wasG {
			g.cur = 0
		} else {
			g.pendingG = true
		}
	case "bottom":
		g.cur = max(0, n-1)
	case "scroll_left":
		g.moveCol(-max(1, g.viewCols/2))
	case "scroll_right":
		g.moveCol(max(1, g.viewCols/2))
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
	if n := g.hiddenCount(); n > 0 {
		parts = append(parts, fmt.Sprintf("%d hidden", n))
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
	vis := g.visible()
	if len(vis) == 0 {
		return
	}
	p := g.colPos()
	fz := g.frozenN(len(vis))
	avail := w
	for _, c := range vis[:fz] {
		avail -= g.widths[c] + 1
	}
	g.left = max(g.left, fz)
	if p >= fz {
		if p < g.left {
			g.left = p
		}
		for g.left < p {
			used := 0
			for _, c := range vis[g.left : p+1] {
				used += g.widths[c] + 1
			}
			if used <= avail {
				break
			}
			g.left++
		}
	}
	g.left = min(g.left, len(vis)-1)
	g.viewCols = 0
	w2 := 0
	for _, c := range vis[g.left:] {
		if w2+g.widths[c]+1 > avail {
			break
		}
		w2 += g.widths[c] + 1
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
	visCols := g.shownCols(w)
	vis := g.visible()
	fz := g.frozenN(len(vis))
	frozenEnd := -1 // last frozen column, drawn with a divider
	if fz > 0 {
		frozenEnd = vis[fz-1]
	}

	divider := st.Muted.Render("│")
	afterFrozen := func(k int) bool { return k > 0 && visCols[k-1] == frozenEnd }
	var hdr strings.Builder
	for k, i := range visCols {
		name := g.cols[i].Name
		s := st.Header
		if g.cols[i].PK {
			name = "◆ " + name
			s = st.HeaderPK
		}
		if g.cols[i].Name == g.sortCol {
			name += map[bool]string{false: " ▲", true: " ▼"}[g.sortDesc]
		}
		sep := " "
		if afterFrozen(k) {
			sep = divider
		}
		hdr.WriteString(sep + s.Render(fit(name, g.widths[i])))
	}
	out := []string{fit(hdr.String(), w)}

	editedSt := lipgloss.NewStyle().Foreground(st.P.Yellow)
	newSt := lipgloss.NewStyle().Foreground(st.P.Green)
	delSt := lipgloss.NewStyle().Foreground(st.P.Red).Strikethrough(true)
	for r := g.top; r < len(g.rows) && r < g.top+bodyH; r++ {
		var b strings.Builder
		for k, i := range visCols {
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
				if afterFrozen(k) {
					b.WriteString(st.CursorRow.Render("│") + cell)
				} else {
					b.WriteString(st.CursorRow.Render(" ") + cell)
				}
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
			if afterFrozen(k) {
				marker = divider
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

// colPrefs are per-table view settings: hidden columns and how many
// leading visible columns stay frozen on the left.
type colPrefs struct {
	hidden map[string]bool
	frozen int
}

func (g *grid) pref() *colPrefs {
	key := g.db + "." + g.table
	if g.prefs == nil {
		g.prefs = map[string]*colPrefs{}
	}
	p := g.prefs[key]
	if p == nil {
		p = &colPrefs{hidden: map[string]bool{}}
		g.prefs[key] = p
	}
	return p
}

// visible lists the indices of columns that aren't hidden.
func (g *grid) visible() []int {
	p := g.pref()
	out := make([]int, 0, len(g.cols))
	for i, c := range g.cols {
		if !p.hidden[c.Name] {
			out = append(out, i)
		}
	}
	if len(out) == 0 { // never hide everything
		for i := range g.cols {
			out = append(out, i)
		}
	}
	return out
}

func (g *grid) frozenN(nvis int) int { return min(g.pref().frozen, max(0, nvis-1)) }

// colPos is the cursor's position among the visible columns, moving the
// cursor off a hidden column if needed.
func (g *grid) colPos() int {
	vis := g.visible()
	best := 0
	for k, c := range vis {
		if c == g.col {
			return k
		}
		if c < g.col {
			best = k
		}
	}
	if len(vis) > 0 {
		g.col = vis[best]
	}
	return best
}

func (g *grid) moveCol(d int) {
	vis := g.visible()
	if len(vis) == 0 {
		return
	}
	g.col = vis[max(0, min(g.colPos()+d, len(vis)-1))]
}

func (g *grid) hiddenCount() int {
	n := 0
	for _, c := range g.cols {
		if g.pref().hidden[c.Name] {
			n++
		}
	}
	return n
}

// hideColumn hides the cursor column (keeping at least one visible).
func (g *grid) hideColumn() bool {
	vis := g.visible()
	if len(vis) <= 1 || g.col >= len(g.cols) {
		return false
	}
	p := g.colPos()
	g.pref().hidden[g.cols[g.col].Name] = true
	if p+1 < len(vis) {
		g.col = vis[p+1]
	} else {
		g.col = vis[p-1]
	}
	if fz := g.pref().frozen; p < fz {
		g.pref().frozen = fz - 1
	}
	return true
}

func (g *grid) showColumns() {
	g.pref().hidden = map[string]bool{}
	g.pref().frozen = min(g.pref().frozen, len(g.cols)-1)
}

// toggleFreeze freezes the visible columns up to and including the cursor,
// or unfreezes if exactly that is already frozen.
func (g *grid) toggleFreeze() {
	n := g.colPos() + 1
	if g.pref().frozen == n {
		g.pref().frozen = 0
	} else {
		g.pref().frozen = n
	}
	g.left = 0
}

// shownCols lists the columns drawn in width w: frozen ones, then from left.
func (g *grid) shownCols(w int) []int {
	var out []int
	used := 0
	vis := g.visible()
	fz := g.frozenN(len(vis))
	for k, i := range vis {
		if k >= fz && k < g.left {
			continue
		}
		if used >= w {
			break
		}
		out = append(out, i)
		used += g.widths[i] + 1
	}
	return out
}

// cellAt maps a point inside the grid (x from its left edge, y from its
// header line) to a row and column; ok is false off the cells.
func (g *grid) cellAt(x, y, w int) (row, col int, ok bool) {
	if y < 1 || len(g.widths) != len(g.cols) {
		return 0, 0, false
	}
	row = g.top + y - 1
	if row >= len(g.rows) {
		return 0, 0, false
	}
	pos := 0
	for _, c := range g.shownCols(w) {
		end := pos + 1 + g.widths[c]
		if x < end {
			return row, c, true
		}
		pos = end
	}
	return 0, 0, false
}
