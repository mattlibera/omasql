package ui

import (
	"fmt"

	tea "charm.land/bubbletea/v2"

	"github.com/mattlibera/omasql/internal/keymap"
)

// filterSortAction handles f (filter bar) and s (sort) in the data view.
func (m Model) filterSortAction(a string) (Model, tea.Cmd) {
	g := &m.grid
	if g.table == "" || g.cols == nil || m.sess == nil {
		return m, nil
	}
	if n := g.pending(); n > 0 {
		return m.flashErr(fmt.Sprintf("%d staged changes — commit (%s) or discard (%s) first",
			n, m.km.Key(keymap.Grid, "commit"), m.km.Key(keymap.Grid, "discard"))), nil
	}
	switch a {
	case "sort":
		col := g.cols[g.col].Name
		switch {
		case g.sortCol != col:
			g.sortCol, g.sortDesc = col, false
		case !g.sortDesc:
			g.sortDesc = true
		default:
			g.sortCol, g.sortDesc = "", false
		}
		return m.refetchFirst()
	case "filter_rows":
		m.modal = modalFilter
		m.input.Prompt = "WHERE "
		m.input.EchoMode = 0
		m.input.SetValue(m.filterSuggestion())
		m.input.CursorEnd()
		return m, m.input.Focus()
	}
	return m, nil
}

// filterSuggestion prefills the filter bar: the current filter, or a
// condition matching the cell under the cursor.
func (m Model) filterSuggestion() string {
	g := &m.grid
	if g.where != "" {
		return g.where
	}
	if len(g.rows) == 0 || g.col >= len(g.cols) {
		return ""
	}
	c, v := g.cols[g.col], g.rows[g.cur][g.col]
	if v.Null {
		return m.dialect().QuoteIdent(c.Name) + " IS NULL"
	}
	return m.dialect().QuoteIdent(c.Name) + " = " + m.dialect().QuoteLiteral(v)
}

func (m Model) applyFilter(where string) (Model, tea.Cmd) {
	m.grid.where = where
	return m.refetchFirst()
}

func (m Model) refetchFirst() (Model, tea.Cmd) {
	g := &m.grid
	req, ok := g.request(pageFirst)
	if !ok {
		return m, nil
	}
	g.loading = true
	g.seq++ // drop any in-flight page for the old ordering
	return m, fetchPage(m.sess, g.seq, pageFirst, req)
}
