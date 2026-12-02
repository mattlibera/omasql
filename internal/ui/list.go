package ui

import (
	"strings"

	"github.com/mattlibera/omasql/internal/theme"
)

type item struct {
	Title, Right string
	Dim          bool
}

// listPanel is a filterable, scrollable list (panels [1] and [2]).
type listPanel struct {
	items     []item
	cursor    int // index into visible()
	top       int
	filter    string
	filtering bool
}

func fuzzy(s, pattern string) bool {
	s, pattern = strings.ToLower(s), strings.ToLower(pattern)
	i := 0
	for _, r := range s {
		if i < len(pattern) && r == rune(pattern[i]) {
			i++
		}
	}
	return i == len(pattern)
}

func (p *listPanel) visible() []int {
	var out []int
	for i, it := range p.items {
		if p.filter == "" || fuzzy(it.Title, p.filter) {
			out = append(out, i)
		}
	}
	return out
}

// selected returns the index into items, or -1.
func (p *listPanel) selected() int {
	v := p.visible()
	if len(v) == 0 {
		return -1
	}
	if p.cursor >= len(v) {
		p.cursor = len(v) - 1
	}
	return v[p.cursor]
}

func (p *listPanel) move(d int) bool {
	n := len(p.visible())
	if n == 0 {
		return false
	}
	c := min(max(p.cursor+d, 0), n-1)
	changed := c != p.cursor
	p.cursor = c
	return changed
}

func (p *listPanel) setItems(items []item) {
	p.items = items
	p.cursor, p.top = 0, 0
}

func (p *listPanel) selectIndex(i int) {
	for vi, ii := range p.visible() {
		if ii == i {
			p.cursor = vi
		}
	}
}

func (p *listPanel) lines(st theme.Styles, w, h int, focused bool) []string {
	v := p.visible()
	if h <= 0 {
		return nil
	}
	if p.cursor < p.top {
		p.top = p.cursor
	}
	if p.cursor >= p.top+h {
		p.top = p.cursor - h + 1
	}
	var out []string
	for vi := p.top; vi < len(v) && len(out) < h; vi++ {
		it := p.items[v[vi]]
		right := it.Right
		lw := w - len([]rune(right)) - 2
		left := fit(" "+it.Title, max(lw, 1))
		line := left + " " + st.Muted.Render(right)
		line = fit(line, w)
		if vi == p.cursor {
			if focused {
				line = st.CursorRow.Render(fit(" "+it.Title, max(lw, 1)) + " " + right + strings.Repeat(" ", max(0, w-lw-1-len([]rune(right)))))
			} else {
				line = st.TitleFocused.Render(fit(" "+it.Title, max(lw, 1))) + " " + st.Muted.Render(right)
			}
		} else if it.Dim {
			line = st.Muted.Render(fit(" "+it.Title, max(lw, 1))) + " " + st.Muted.Render(right)
		}
		out = append(out, line)
	}
	return out
}
