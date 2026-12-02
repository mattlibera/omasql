package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/mattlibera/omasql/internal/db"
)

// pagerState is the full-screen cell viewer (K on a cell).
type pagerState struct {
	title  string
	kind   string // shown in the footer: "json", "text · 12 lines", …
	text   string // what y copies
	lines  []string
	scroll int
}

// pagerContent formats a cell for reading: JSON is pretty-printed, binary
// becomes a hex dump, text is shown as is.
func pagerContent(v db.Value, colType string) (text, kind string) {
	switch {
	case v.Default:
		return "DEFAULT", "default"
	case v.Null:
		return "NULL", "null"
	case v.Binary || !utf8.Valid(v.Raw):
		return hexDump(v.Raw), "binary · " + humanBytes(len(v.Raw))
	}
	s := string(v.Raw)
	t := strings.TrimSpace(s)
	isJSONType := strings.EqualFold(colType, "json") || strings.HasPrefix(strings.ToLower(colType), "json")
	if (isJSONType || strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")) && json.Valid([]byte(t)) {
		var b bytes.Buffer
		if json.Indent(&b, []byte(t), "", "  ") == nil {
			return b.String(), "json"
		}
	}
	n := strings.Count(s, "\n") + 1
	return strings.ReplaceAll(s, "\t", "    "), fmt.Sprintf("text · %d lines · %d chars", n, utf8.RuneCountInString(s))
}

// hexDump renders b like `xxd`: offset, 16 bytes, printable ASCII.
func hexDump(b []byte) string {
	var out strings.Builder
	for off := 0; off < len(b); off += 16 {
		end := min(off+16, len(b))
		fmt.Fprintf(&out, "%08x  ", off)
		for i := off; i < off+16; i++ {
			if i < end {
				fmt.Fprintf(&out, "%02x ", b[i])
			} else {
				out.WriteString("   ")
			}
			if i == off+7 {
				out.WriteByte(' ')
			}
		}
		out.WriteString(" ")
		for _, c := range b[off:end] {
			if c >= 0x20 && c < 0x7f {
				out.WriteByte(c)
			} else {
				out.WriteByte('.')
			}
		}
		if end < len(b) {
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func (m Model) openPager() (Model, tea.Cmd) {
	g := m.activeGrid()
	if len(g.rows) == 0 || g.col >= len(g.cols) {
		return m, nil
	}
	c := g.cols[g.col]
	text, kind := pagerContent(g.cell(g.cur, g.col), c.Type)
	title := c.Name
	if !g.static {
		title = g.table + "." + c.Name
	}
	m.pg = pagerState{title: fmt.Sprintf("%s · row %d", title, g.cur+1), kind: kind, text: text}
	m.modal = modalPager
	return m, nil
}

// pagerBody is the height available for text inside the pager box.
func (m Model) pagerBody() int { return max(1, m.h-5) }

// pagerWrapped wraps the text to the pager's width.
func (m Model) pagerWrapped() []string {
	w := max(10, m.w-8)
	var out []string
	for _, l := range strings.Split(m.pg.text, "\n") {
		out = append(out, strings.Split(lipgloss.Wrap(l, w, ""), "\n")...)
	}
	return out
}

func (m Model) pagerKey(key string) (Model, tea.Cmd) {
	n := len(m.pagerWrapped())
	body := m.pagerBody()
	maxScroll := max(0, n-body)
	s := &m.pg.scroll
	switch key {
	case "j", "down":
		*s++
	case "k", "up":
		*s--
	case "ctrl+d":
		*s += body / 2
	case "ctrl+u":
		*s -= body / 2
	case "ctrl+f", "pgdown", "space":
		*s += body
	case "ctrl+b", "pgup":
		*s -= body
	case "g":
		*s = 0
	case "G":
		*s = maxScroll
	case "y":
		m.flash = m.st.Ok.Render("copied " + m.pg.title)
		m.modal = modalNone
		return m, copyToClipboard(m.pg.text)
	case "esc", "q", "K", "enter":
		m.modal = modalNone
	}
	*s = max(0, min(*s, maxScroll))
	return m, nil
}

func (m Model) pagerView(screen string) string {
	lines := m.pagerWrapped()
	body := m.pagerBody()
	s := min(m.pg.scroll, max(0, len(lines)-body))
	vis := lines[s:min(len(lines), s+body)]
	out := make([]string, 0, body+1)
	out = append(out, vis...)
	for len(out) < body {
		out = append(out, "")
	}
	pos := "all"
	if len(lines) > body {
		pos = fmt.Sprintf("%d–%d of %d", s+1, s+len(vis), len(lines))
	}
	out = append(out, m.st.Muted.Render(fmt.Sprintf("%s · %s · j/k ctrl+d/u g/G scroll · y copy · esc close", m.pg.kind, pos)))
	w := m.w - 4
	for i, l := range out {
		out[i] = fit(l, w-2)
	}
	return placeOver(screen, box(m.st, m.pg.title, out, w, len(out)+2, true), m.w, m.h)
}
