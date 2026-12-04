package ui

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/keymap"
)

type menuItem struct {
	key, label string
	act        func(m Model) (Model, tea.Cmd)
}

// cellTarget is the cell being edited; seq and gen detect that the grid
// was replaced or its rows reloaded meanwhile (row would be stale).
type cellTarget struct {
	row, col, seq, gen int
	query              bool // a query result, not the Data tab
}

// targetGrid is the grid a cell edit was started in.
func (m *Model) targetGrid(t cellTarget) *grid {
	if t.query {
		return &m.q.res
	}
	return &m.grid
}

type commitDoneMsg struct {
	seq int
	n   int
	err error
}

type cellEditDoneMsg struct {
	target   cellTarget
	path     string
	original string
	err      error
}

// editBlocked explains why the grid can't be edited, or returns "".
func (m Model) editBlocked() string {
	g := m.activeGrid()
	switch {
	case m.committing:
		return "a commit is running (ctrl+c cancels it)"
	case m.switchingRO:
		return "switching read-only"
	case m.mainTab == mainQuery:
		if why := m.resultEditBlocked(); why != "" {
			return why
		}
	case g.static:
		return "this view is read-only"
	}
	switch {
	case g.cols == nil || g.loading:
		return "still loading"
	case m.active != nil && m.active.IsReadOnly():
		return fmt.Sprintf("read-only (env = %s): %s allows writes for this session", m.active.Env, m.km.Key(keymap.Universal, "toggle_readonly"))
	case g.kind == "view":
		return "views are read-only"
	case len(db.PrimaryKey(g.cols)) == 0:
		return "this table has no primary key, so rows can't be identified safely"
	}
	return ""
}

func (m Model) flashErr(s string) Model {
	m.flash = m.st.Error.Render(s)
	return m
}

// gridEdit handles editing/copy actions in the data grid. ok is false when
// the action isn't one of these.
func (m Model) gridEdit(a string) (Model, tea.Cmd, bool) {
	g := m.activeGrid()
	wasD := g.pendingD
	g.pendingD = false
	editing := map[string]bool{"edit_cell": true, "edit_cell_external": true, "set_null": true, "new_row": true,
		"dup_row": true, "delete_row": true, "undo_change": true, "redo_change": true, "discard": true, "commit": true}
	if editing[a] {
		why := m.editBlocked()
		if why == "" && (a == "edit_cell" || a == "edit_cell_external" || a == "set_null") {
			why = m.cellBlocked()
		}
		if why == "" && m.mainTab == mainQuery && (a == "new_row" || a == "dup_row") {
			why = "rows are added from the Data tab — open the table from [2]"
		}
		if why != "" {
			return m.flashErr(why), nil, true
		}
	}
	hasRow := g.cur < len(g.rows)
	switch a {
	case "edit_cell":
		if !hasRow {
			return m, nil, true
		}
		v := g.cell(g.cur, g.col)
		if v.Binary {
			return m.flashErr("binary values can't be edited here yet"), nil, true
		}
		text := ""
		if !v.Null && !v.Default {
			text = string(v.Raw)
		}
		if strings.Contains(text, "\n") || len(text) > 500 {
			mm, cmd := m.editCellExternal()
			return mm, cmd, true
		}
		m.editTarget = cellTarget{g.cur, g.col, g.seq, g.gen, m.mainTab == mainQuery}
		m.modal = modalCellEdit
		m.input.SetValue(text)
		m.input.CursorEnd()
		m.input.Prompt = "> "
		m.input.EchoMode = 0
		m.input.Focus()
	case "edit_cell_external":
		if !hasRow {
			return m, nil, true
		}
		mm, cmd := m.editCellExternal()
		return mm, cmd, true
	case "set_null":
		if !hasRow {
			return m, nil, true
		}
		if !g.cols[g.col].Nullable && !g.newRow[g.cur] {
			return m.flashErr(g.cols[g.col].Name + " is NOT NULL"), nil, true
		}
		g.setCell(g.cur, g.col, db.Value{Null: true})
	case "new_row":
		g.addRow(nil)
	case "dup_row":
		if hasRow {
			// Copy what's shown, staged edits included.
			from := make([]db.Value, len(g.cols))
			for i := range from {
				from[i] = g.cell(g.cur, i)
			}
			g.addRow(from)
		}
	case "delete_row":
		if sel := g.selectedRows(); len(sel) > 0 {
			g.toggleDelete(sel)
			g.selected, g.rangeAnchor = nil, -1
		} else if wasD && hasRow {
			g.toggleDelete([]int{g.cur})
		} else {
			g.pendingD = true
		}
	case "toggle_select":
		if hasRow {
			if g.selected == nil {
				g.selected = map[int]bool{}
			}
			if g.selected[g.cur] {
				delete(g.selected, g.cur)
			} else {
				g.selected[g.cur] = true
			}
			g.cur = min(g.cur+1, len(g.rows)-1)
		}
	case "range_select":
		if g.rangeAnchor >= 0 {
			if g.selected == nil {
				g.selected = map[int]bool{}
			}
			for _, r := range g.selectedRows() {
				g.selected[r] = true
			}
			g.rangeAnchor = -1
		} else {
			g.rangeAnchor = g.cur
		}
	case "undo_change":
		if !g.undoStage() {
			m.flash = m.st.Muted.Render("nothing to undo")
		}
	case "redo_change":
		if !g.redoStage() {
			m.flash = m.st.Muted.Render("nothing to redo")
		}
	case "discard":
		if g.pending() > 0 {
			m.modal = modalConfirmDiscard
		}
	case "commit":
		if m.mainTab == mainQuery {
			return m.reviewResultCommit()
		}
		return m.reviewCommit()
	case "copy":
		m = m.openMenu("Copy", m.copyItems())
	case "menu":
		m = m.openMenu("Actions", m.cellMenuItems())
	default:
		g.pendingD = wasD && false
		return m, nil, false
	}
	return m, nil, true
}

func (m Model) reviewCommit() (Model, tea.Cmd, bool) {
	g := &m.grid
	if g.pending() == 0 {
		return m.flashErr("nothing staged"), nil, true
	}
	if m.dialect() == db.SQLite && m.tx.Open {
		// SQLite has one writer: the commit would wait busy_timeout, then fail.
		return m.flashErr("the editor's transaction holds SQLite's write lock — commit (c) or roll back (D) it in the Query tab first"), nil, true
	}
	stmts, err := db.BuildChanges(m.dialect(), g.db, g.table, g.cols, g.changes())
	if err != nil {
		return m.showError(err), nil, true
	}
	m.commitStmts = stmts
	m.modal = modalCommit
	m.modalScroll = 0
	if t := m.confirmTarget(); t != "" {
		m.input.SetValue("")
		m.input.Prompt = "> "
		m.input.EchoMode = 0
		m.input.Focus()
	}
	return m, nil, true
}

func (m Model) applyCommit() (Model, tea.Cmd) {
	if m.commitResult {
		return m.applyResultCommit()
	}
	stmts, sess, seq := m.commitStmts, m.sess, m.grid.seq
	m.commitStmts = nil
	m.committing = true
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	m.commitCancel = cancel
	return m, func() tea.Msg {
		defer cancel()
		err := sess.ApplyChanges(ctx, stmts)
		return commitDoneMsg{seq: seq, n: len(stmts), err: err}
	}
}

func (m Model) onCommitDone(msg commitDoneMsg) (Model, tea.Cmd) {
	m.committing, m.commitCancel = false, nil
	if errors.Is(msg.err, context.Canceled) {
		return m.flashErr("commit cancelled — nothing was saved; your staged changes are still there"), nil
	}
	if msg.err != nil {
		return m.showError(fmt.Errorf("%w\n\nYour staged changes are still there.", msg.err)), nil
	}
	m.flash = m.st.Ok.Render(fmt.Sprintf("committed %d statements", msg.n))
	g := &m.grid
	if msg.seq != g.seq || m.sess == nil {
		return m, nil
	}
	g.clearStage()
	g.loading = true
	return m, fetchPage(m.sess, g.seq, pageReload, g.lastReq)
}

func (m Model) editCellExternal() (Model, tea.Cmd) {
	g := m.activeGrid()
	v := g.cell(g.cur, g.col)
	if v.Binary {
		return m.flashErr("binary values can't be edited here yet"), nil
	}
	text := ""
	if !v.Null && !v.Default {
		text = string(v.Raw)
	}
	f, err := os.CreateTemp("", "omasql-cell-*.txt")
	if err != nil {
		return m.showError(err), nil
	}
	f.WriteString(text)
	f.Close()
	target := cellTarget{g.cur, g.col, g.seq, g.gen, m.mainTab == mainQuery}
	parts := editorCommand()
	cmd := exec.Command(parts[0], append(parts[1:], f.Name())...)
	return m, tea.ExecProcess(cmd, func(err error) tea.Msg {
		return cellEditDoneMsg{target: target, path: f.Name(), original: text, err: err}
	})
}

func (m Model) onCellEditDone(msg cellEditDoneMsg) Model {
	defer os.Remove(msg.path)
	if msg.err != nil {
		return m.showError(msg.err)
	}
	b, err := os.ReadFile(msg.path)
	if err != nil {
		return m.showError(err)
	}
	text := strings.TrimSuffix(string(b), "\n")
	if text == msg.original {
		return m
	}
	g := m.targetGrid(msg.target)
	if t := msg.target; t.seq != g.seq || t.gen != g.gen {
		return m.flashErr("the table reloaded while editing; nothing was staged")
	}
	g.setCell(msg.target.row, msg.target.col, db.Value{Raw: []byte(text)})
	return m
}

// ---- menus ----

func (m Model) openMenu(title string, items []menuItem) Model {
	m.menuTitle, m.menuItems = title, items
	var li []item
	for _, it := range items {
		li = append(li, item{Title: m.st.FooterKey.Render(it.key) + "  " + it.label})
	}
	m.menuList = listPanel{}
	m.menuList.setItems(li)
	m.modal = modalMenu
	return m
}

func (m Model) cellMenuItems() []menuItem {
	g := m.activeGrid()
	setVal := func(v db.Value, label string) menuItem {
		return menuItem{label: label, act: func(m Model) (Model, tea.Cmd) {
			if why := m.cellBlocked(); why != "" {
				return m.flashErr(why), nil
			}
			g := m.activeGrid()
			if v.Null && !g.cols[g.col].Nullable && !g.newRow[g.cur] {
				return m.flashErr(g.cols[g.col].Name + " is NOT NULL"), nil
			}
			g.setCell(g.cur, g.col, v)
			return m, nil
		}}
	}
	via := func(action, label string) menuItem {
		return menuItem{key: m.km.Key(keymap.Grid, keymap.Action(action)), label: label, act: func(m Model) (Model, tea.Cmd) {
			mm, cmd, _ := m.gridEdit(action)
			return mm, cmd
		}}
	}
	var items []menuItem
	if len(g.rows) > 0 {
		items = append(items, menuItem{key: m.km.Key(keymap.Grid, "view_cell"), label: "View cell", act: func(m Model) (Model, tea.Cmd) {
			return m.openPager()
		}})
	}
	if mi, ok := m.exportMenuItem(); ok {
		items = append(items, mi)
	}
	items = append(items, m.dumpMenuItems()...)
	if len(g.cols) > 0 {
		items = append(items, menuItem{key: "-", label: "Hide column " + g.cols[g.col].Name, act: func(m Model) (Model, tea.Cmd) {
			if !m.activeGrid().hideColumn() {
				return m.flashErr("can't hide the last visible column"), nil
			}
			return m, nil
		}})
		if n := g.hiddenCount(); n > 0 {
			items = append(items, menuItem{key: "=", label: fmt.Sprintf("Show all columns (%d hidden)", n), act: func(m Model) (Model, tea.Cmd) {
				m.activeGrid().showColumns()
				return m, nil
			}})
		}
		label := "Freeze columns through " + g.cols[g.col].Name
		if g.pref().frozen == g.colPos()+1 {
			label = "Unfreeze columns"
		}
		items = append(items, menuItem{key: "|", label: label, act: func(m Model) (Model, tea.Cmd) {
			m.activeGrid().toggleFreeze()
			return m, nil
		}})
	}
	if m.editBlocked() == "" && len(g.rows) > 0 {
		null := setVal(db.Value{Null: true}, "Set NULL")
		null.key = m.km.Key(keymap.Grid, "set_null")
		def := setVal(db.Value{Default: true}, "Set DEFAULT (only for new rows or via UPDATE … = DEFAULT)")
		def.key = "f"
		empty := setVal(db.Value{Raw: []byte{}}, "Set empty string")
		empty.key = "s"
		items = append(items,
			via("edit_cell", "Edit cell"),
			via("edit_cell_external", "Edit cell in $EDITOR"),
			null, def, empty,
			via("new_row", "New row"),
			via("dup_row", "Duplicate row"),
			menuItem{key: "dd", label: "Delete row (or selected rows)", act: func(m Model) (Model, tea.Cmd) {
				g := m.activeGrid()
				rows := g.selectedRows()
				if len(rows) == 0 {
					rows = []int{g.cur}
				}
				g.toggleDelete(rows)
				g.selected, g.rangeAnchor = nil, -1
				return m, nil
			}},
		)
	} else if why := m.editBlocked(); why != "" {
		items = append(items, menuItem{key: "-", label: "Editing unavailable: " + why, act: func(m Model) (Model, tea.Cmd) { return m, nil }})
	}
	items = append(items, menuItem{key: m.km.Key(keymap.Grid, "copy"), label: "Copy…", act: func(m Model) (Model, tea.Cmd) {
		return m.openMenu("Copy", m.copyItems()), nil
	}})
	return items
}

func (m Model) copyItems() []menuItem {
	g := m.activeGrid()
	if len(g.rows) == 0 {
		return []menuItem{{key: "-", label: "nothing to copy", act: func(m Model) (Model, tea.Cmd) { return m, nil }}}
	}
	rows := g.selectedRows()
	if len(rows) == 0 {
		rows = []int{g.cur}
	}
	what := "row"
	if len(rows) > 1 {
		what = fmt.Sprintf("%d rows", len(rows))
	}
	copyText := func(key, label string, build func() string) menuItem {
		return menuItem{key: key, label: label, act: func(m Model) (Model, tea.Cmd) {
			text := build()
			m.flash = m.st.Ok.Render(fmt.Sprintf("copied %s", label))
			return m, copyToClipboard(text)
		}}
	}
	gg := *g
	items := []menuItem{
		copyText("c", "cell value", func() string { return FullText(gg.cell(gg.cur, gg.col)) }),
		copyText("n", "column name", func() string { return gg.cols[gg.col].Name }),
		copyText("J", what+" as JSON", func() string { return rowsJSON(&gg, rows) }),
		copyText("v", what+" as CSV", func() string { return rowsCSV(&gg, rows) }),
		copyText("m", what+" as Markdown", func() string { return rowsMarkdown(&gg, rows) }),
	}
	if !g.static {
		items = append(items, copyText("i", what+" as INSERT", func() string { return rowsInsert(m.dialect(), &gg, rows) }))
	}
	all := make([]int, len(g.rows))
	for i := range all {
		all[i] = i
	}
	items = append(items, copyText("p", fmt.Sprintf("all %d loaded rows as CSV", len(g.rows)), func() string { return rowsCSV(&gg, all) }))
	return items
}

func rowsJSON(g *grid, rows []int) string {
	var objs []map[string]any
	for _, r := range rows {
		o := map[string]any{}
		for c, col := range g.cols {
			v := g.cell(r, c)
			if v.Null {
				o[col.Name] = nil
			} else {
				o[col.Name] = FullText(v)
			}
		}
		objs = append(objs, o)
	}
	var b []byte
	if len(objs) == 1 {
		b, _ = json.MarshalIndent(objs[0], "", "  ")
	} else {
		b, _ = json.MarshalIndent(objs, "", "  ")
	}
	return string(b)
}

func rowsCSV(g *grid, rows []int) string {
	var b strings.Builder
	w := csv.NewWriter(&b)
	var hdr []string
	for _, c := range g.cols {
		hdr = append(hdr, c.Name)
	}
	w.Write(hdr)
	for _, r := range rows {
		rec := make([]string, len(g.cols))
		for c := range g.cols {
			v := g.cell(r, c)
			if v.Null {
				rec[c] = "NULL"
			} else {
				rec[c] = FullText(v)
			}
		}
		w.Write(rec)
	}
	w.Flush()
	return b.String()
}

func rowsMarkdown(g *grid, rows []int) string {
	esc := func(s string) string {
		return strings.NewReplacer("|", `\|`, "\n", "<br>").Replace(s)
	}
	var b strings.Builder
	var hdr, sep []string
	for _, c := range g.cols {
		hdr = append(hdr, esc(c.Name))
		sep = append(sep, "---")
	}
	b.WriteString("| " + strings.Join(hdr, " | ") + " |\n| " + strings.Join(sep, " | ") + " |\n")
	for _, r := range rows {
		var cells []string
		for c := range g.cols {
			cells = append(cells, esc(CellText(g.cell(r, c))))
		}
		b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
	}
	return b.String()
}

func rowsInsert(d db.Dialect, g *grid, rows []int) string {
	var names []string
	for _, c := range g.cols {
		names = append(names, d.QuoteIdent(c.Name))
	}
	var vals []string
	for _, r := range rows {
		var lits []string
		for c := range g.cols {
			lits = append(lits, d.QuoteLiteral(g.cell(r, c)))
		}
		vals = append(vals, "("+strings.Join(lits, ", ")+")")
	}
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES\n  %s;", d.QuoteIdent(g.table), strings.Join(names, ", "), strings.Join(vals, ",\n  "))
}

// copyToClipboard uses wl-copy (Wayland/Omarchy) and falls back to OSC 52.
func copyToClipboard(text string) tea.Cmd {
	if path, err := exec.LookPath("wl-copy"); err == nil {
		return func() tea.Msg {
			cmd := exec.Command(path)
			cmd.Stdin = strings.NewReader(text)
			if err := cmd.Run(); err != nil {
				return tea.SetClipboard(text)()
			}
			return nil
		}
	}
	return tea.SetClipboard(text)
}
