package ui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/mattlibera/omasql/internal/db"
)

const mainStructure = 1

// mainTabs are cycled with [ and ] in the main view.
var mainTabNames = []string{"Data", "Structure", "Query"}

type structureState struct {
	seq       int
	db, table string
	s         *db.Structure
	err       error
	loading   bool
	scroll    int
	pendingG  bool
}

type structureMsg struct {
	seq       int
	db, table string
	s         *db.Structure
	err       error
}

// needStructure reports whether the Structure tab must (re)load.
func (m Model) needStructure() bool {
	g := m.grid
	return m.mainTab == mainStructure && m.sess != nil && g.table != "" && !g.static &&
		(m.sv.db != g.db || m.sv.table != g.table) && !m.sv.loading
}

func (m *Model) loadStructure() tea.Cmd {
	m.sv.seq++
	m.sv.db, m.sv.table = m.grid.db, m.grid.table
	m.sv.s, m.sv.err, m.sv.loading, m.sv.scroll = nil, nil, true, 0
	seq, sess, database, table := m.sv.seq, m.sess, m.grid.db, m.grid.table
	return func() tea.Msg {
		ctx, cancel := ctxT()
		defer cancel()
		s, err := sess.Structure(ctx, database, table)
		return structureMsg{seq, database, table, s, err}
	}
}

func (m *Model) onStructure(msg structureMsg) {
	if msg.seq != m.sv.seq {
		return
	}
	m.sv.loading, m.sv.s, m.sv.err = false, msg.s, msg.err
}

// structureAction scrolls the Structure tab or copies its DDL.
func (m Model) structureAction(a string) (Model, tea.Cmd, bool) {
	wasG := m.sv.pendingG
	m.sv.pendingG = false
	_, ih := m.mainInner()
	page := max(1, ih-1)
	switch a {
	case "down":
		m.sv.scroll++
	case "up":
		m.sv.scroll--
	case "half_down":
		m.sv.scroll += page / 2
	case "half_up":
		m.sv.scroll -= page / 2
	case "screen_down":
		m.sv.scroll += page
	case "screen_up":
		m.sv.scroll -= page
	case "top":
		if wasG {
			m.sv.scroll = 0
		} else {
			m.sv.pendingG = true
		}
	case "bottom":
		m.sv.scroll = 1 << 30
	case "copy":
		if m.sv.s != nil {
			m.flash = m.st.Ok.Render("copied CREATE statement")
			return m, copyToClipboard(m.sv.s.CreateSQL + ";\n"), true
		}
	default:
		return m, nil, false
	}
	m.sv.scroll = max(0, m.sv.scroll)
	return m, nil, true
}

// alignRows pads each column of rows to its widest cell.
func alignRows(rows [][]string) []string {
	var widths []int
	for _, r := range rows {
		for i, c := range r {
			if i >= len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], lipgloss.Width(c))
		}
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		var b strings.Builder
		for j, c := range r {
			if j == len(r)-1 {
				b.WriteString(c)
			} else {
				b.WriteString(c + strings.Repeat(" ", widths[j]-lipgloss.Width(c)+2))
			}
		}
		out[i] = " " + b.String()
	}
	return out
}

func (m Model) structureLines(w, h int) []string {
	g := m.grid
	switch {
	case g.table == "" || g.static:
		return []string{m.st.Muted.Render(" select a table in [2]")}
	case m.sv.err != nil:
		return []string{m.st.Error.Render(" " + oneLine(m.sv.err.Error()))}
	case m.sv.s == nil:
		return []string{m.st.Muted.Render(" loading…")}
	}
	s := m.sv.s
	head := func(t string) string { return m.st.TitleFocused.Render(" " + t) }
	var out []string

	out = append(out, head("Columns"))
	rows := [][]string{{m.st.Muted.Render("name"), m.st.Muted.Render("type"), m.st.Muted.Render("null"),
		m.st.Muted.Render("key"), m.st.Muted.Render("default"), m.st.Muted.Render("extra"), m.st.Muted.Render("comment")}}
	for _, c := range s.Columns {
		name := c.Name
		if c.Key == "PRI" {
			name = m.st.HeaderPK.Render(name)
		}
		null := ""
		if c.Nullable {
			null = "YES"
		}
		def := m.st.Muted.Render("—")
		if c.Default != nil {
			def = *c.Default
		} else if c.Nullable {
			def = m.st.Null.Render("NULL")
		}
		rows = append(rows, []string{name, c.Type, null, c.Key, def, c.Extra, m.st.Muted.Render(c.Comment)})
	}
	out = append(out, alignRows(rows)...)

	if len(s.Indexes) > 0 {
		out = append(out, "", head("Indexes"))
		var ir [][]string
		for _, in := range s.Indexes {
			kind := "INDEX"
			switch {
			case in.Primary:
				kind = "PRIMARY"
			case in.Unique:
				kind = "UNIQUE"
			}
			ir = append(ir, []string{in.Name, kind, in.Type, "(" + strings.Join(in.Columns, ", ") + ")"})
		}
		out = append(out, alignRows(ir)...)
	}
	if len(s.ForeignKeys) > 0 {
		out = append(out, "", head("Foreign keys"))
		var fr [][]string
		for _, fk := range s.ForeignKeys {
			ref := fk.RefTable
			if fk.RefSchema != "" && fk.RefSchema != m.sv.db {
				ref = fk.RefSchema + "." + ref
			}
			fr = append(fr, []string{fk.Name,
				"(" + strings.Join(fk.Columns, ", ") + ") → " + ref + "(" + strings.Join(fk.RefColumns, ", ") + ")",
				m.st.Muted.Render(fmt.Sprintf("on update %s · on delete %s", strings.ToLower(fk.OnUpdate), strings.ToLower(fk.OnDelete)))})
		}
		out = append(out, alignRows(fr)...)
	}
	if len(s.Triggers) > 0 {
		out = append(out, "", head("Triggers"))
		var tr [][]string
		for _, t := range s.Triggers {
			tr = append(tr, []string{t.Name, t.Timing + " " + t.Event})
		}
		out = append(out, alignRows(tr)...)
	}
	if s.CreateSQL != "" {
		title := "CREATE TABLE"
		if s.IsView {
			title = "CREATE VIEW"
		}
		out = append(out, "", head(title+m.st.Muted.Render("  ("+m.km.Key("grid", "copy")+" copies it)")))
		for _, l := range strings.Split(s.CreateSQL, "\n") {
			out = append(out, " "+highlightLine(m.st, []rune(l), 0, max(1, w-1), -1, false, -1, -1, rune(m.dialect().QuoteIdent("")[0])))
		}
	}

	maxScroll := max(0, len(out)-max(h, 1))
	scroll := min(m.sv.scroll, maxScroll)
	out = out[scroll:]
	for i := range out {
		out[i] = fit(out[i], w)
	}
	return out
}
