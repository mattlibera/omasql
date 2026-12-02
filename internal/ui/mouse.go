package ui

import (
	tea "charm.land/bubbletea/v2"
)

// Mouse support, lazygit-style: supported, never required. Click focuses a
// panel and selects an item or cell; clicking the selected item again opens
// it; the wheel scrolls whatever is under the pointer.

type rect struct{ x, y, w, h int }

func (r rect) has(x, y int) bool { return x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h }

// panelRects mirrors render(): header on row 0, panels below, footer last.
func (m Model) panelRects() map[int]rect {
	bodyH := m.h - 2
	if m.screenMode == 2 {
		return map[int]rect{m.focus: {0, 1, m.w, bodyH}}
	}
	sw := m.sideWidth()
	connH, tablesH, queryH := m.sideHeights(bodyH)
	return map[int]rect{
		panelConns:  {0, 1, sw, connH},
		panelTables: {0, 1 + connH, sw, tablesH},
		panelQuery:  {0, 1 + connH + tablesH, sw, queryH},
		panelMain:   {sw, 1, m.w - sw, bodyH},
	}
}

func (m Model) panelAt(x, y int) (int, rect, bool) {
	for p, r := range m.panelRects() {
		if r.has(x, y) {
			return p, r, true
		}
	}
	return 0, rect{}, false
}

func (m *Model) listFor(p int) *listPanel {
	switch p {
	case panelConns:
		return &m.connList
	case panelTables:
		return &m.tableList
	case panelQuery:
		return m.focusedListFor(panelQuery)
	}
	return nil
}

// topFor is the first visible item when the list is drawn h rows high
// (mirrors listPanel.lines).
func (p *listPanel) topFor(h int) int {
	top := p.top
	if p.cursor < top {
		top = p.cursor
	}
	if p.cursor >= top+h {
		top = p.cursor - h + 1
	}
	return top
}

func (m Model) onMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	mouse := msg.Mouse()
	switch msg.(type) {
	case tea.MouseWheelMsg:
		d := 0
		switch mouse.Button {
		case tea.MouseWheelDown:
			d = 1
		case tea.MouseWheelUp:
			d = -1
		default:
			return m, nil
		}
		return m.wheel(mouse.X, mouse.Y, d)
	case tea.MouseClickMsg:
		if mouse.Button != tea.MouseLeft || m.modal != modalNone {
			return m, nil
		}
		return m.click(mouse.X, mouse.Y)
	}
	return m, nil
}

// run applies actions in order, batching their commands.
func (m Model) run(actions ...string) (Model, tea.Cmd) {
	var cmds []tea.Cmd
	for _, a := range actions {
		mm, cmd := m.act(a)
		m = mm.(Model)
		cmds = append(cmds, cmd)
	}
	return m, tea.Batch(cmds...)
}

func (m Model) click(x, y int) (tea.Model, tea.Cmd) {
	p, r, ok := m.panelAt(x, y)
	if !ok {
		return m, nil
	}
	wasFocused := m.focus == p
	var cmd tea.Cmd
	if !wasFocused {
		focus := map[int]string{panelConns: "focus_1", panelTables: "focus_2", panelQuery: "focus_3", panelMain: "focus_main"}[p]
		m, cmd = m.run(focus)
		if m.focus != p {
			return m, cmd // refused (e.g. staged edits)
		}
		r = m.panelRects()[p] // focusing can resize the sidebar
	}
	if p == panelMain {
		mm, c2 := m.clickMain(x-r.x-1, y-r.y-1, r.w-2, r.h-2)
		return mm, tea.Batch(cmd, c2)
	}
	l := m.listFor(p)
	row := y - r.y - 1
	if l == nil || row < 0 || row >= r.h-2 {
		return m, cmd
	}
	idx := l.topFor(r.h-2) + row
	if idx >= len(l.visible()) {
		return m, cmd
	}
	if idx == l.cursor && wasFocused {
		mm, c2 := m.run("enter")
		return mm, tea.Batch(cmd, c2)
	}
	moves := make([]string, 0, 8)
	for i := l.cursor; i < idx; i++ {
		moves = append(moves, "down")
	}
	for i := l.cursor; i > idx; i-- {
		moves = append(moves, "up")
	}
	mm, c2 := m.run(moves...)
	return mm, tea.Batch(cmd, c2)
}

// clickMain handles a click at (x, y) inside the main panel's border.
func (m Model) clickMain(x, y, w, h int) (Model, tea.Cmd) {
	switch m.mainTab {
	case mainData, mainProcesses:
		g := m.activeGrid()
		if row, col, ok := g.cellAt(x, y, w); ok {
			g.cur, g.col = row, col
		}
	case mainQuery:
		edH := max(3, h*2/5)
		if y < edH {
			m.q.focusResults = false
			return m, nil
		}
		m.q.focusResults = true
		if row, col, ok := m.q.res.cellAt(x, y-edH-1, w); ok {
			m.q.res.cur, m.q.res.col = row, col
		}
	}
	return m, nil
}

const wheelStep = 3

func (m Model) wheel(x, y, d int) (tea.Model, tea.Cmd) {
	switch m.modal {
	case modalNone:
	case modalPager:
		key := map[int]string{1: "j", -1: "k"}[d]
		var cmd tea.Cmd
		for range wheelStep {
			m, cmd = m.pagerKey(key)
		}
		return m, cmd
	case modalRecord, modalHelp, modalLog:
		m.modalScroll = max(0, m.modalScroll+d*wheelStep)
		return m, nil
	default:
		return m, nil
	}
	p, _, ok := m.panelAt(x, y)
	if !ok {
		return m, nil
	}
	editor := p == panelMain && m.mainTab == mainQuery && !m.q.focusResults
	if p == m.focus && !editor {
		a := map[int]string{1: "down", -1: "up"}[d]
		moves := make([]string, wheelStep)
		for i := range moves {
			moves[i] = a
		}
		return m.run(moves...)
	}
	// Not focused: scroll it without moving focus or loading anything.
	switch p {
	case panelMain:
		switch m.mainTab {
		case mainStructure:
			m.sv.scroll = max(0, m.sv.scroll+d*wheelStep)
		case mainQuery:
			if editor {
				m.q.ed.scroll(d * wheelStep)
			} else {
				g := &m.q.res
				g.cur = max(0, min(g.cur+d*wheelStep, len(g.rows)-1))
			}
		default:
			g := m.activeGrid()
			g.cur = max(0, min(g.cur+d*wheelStep, len(g.rows)-1))
		}
	default:
		if l := m.listFor(p); l != nil {
			l.move(d * wheelStep)
		}
	}
	return m, nil
}
