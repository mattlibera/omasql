package ui

import (
	"regexp"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/mattlibera/omasql/internal/theme"
)

// ---- visual mode ----

const (
	visualNone = iota
	visualChar
	visualLine
)

// selection returns the ordered selection bounds (inclusive end column).
func (e *vimEditor) selection() (r0, c0, r1, c1 int) {
	r0, c0, r1, c1 = e.vrow, e.vcol, e.row, e.col
	if r1 < r0 || (r1 == r0 && c1 < c0) {
		r0, c0, r1, c1 = r1, c1, r0, c0
	}
	if e.visual == visualLine {
		c0, c1 = 0, max(len(e.lines[r1])-1, 0)
	}
	return
}

func (e *vimEditor) selectedText() string {
	r0, c0, r1, c1 := e.selection()
	if e.visual == visualLine {
		parts := make([]string, 0, r1-r0+1)
		for i := r0; i <= r1; i++ {
			parts = append(parts, string(e.lines[i]))
		}
		return strings.Join(parts, "\n")
	}
	if r0 == r1 {
		l := e.lines[r0]
		return string(l[min(c0, len(l)):min(c1+1, len(l))])
	}
	var b strings.Builder
	b.WriteString(string(e.lines[r0][min(c0, len(e.lines[r0])):]))
	for i := r0 + 1; i < r1; i++ {
		b.WriteString("\n" + string(e.lines[i]))
	}
	l := e.lines[r1]
	b.WriteString("\n" + string(l[:min(c1+1, len(l))]))
	return b.String()
}

// selectionCols returns the selected half-open column range on row, or -1s.
func (e *vimEditor) selectionCols(row int) (int, int) {
	if e.visual == visualNone {
		return -1, -1
	}
	r0, c0, r1, c1 := e.selection()
	if row < r0 || row > r1 {
		return -1, -1
	}
	n := len(e.lines[row])
	from, to := 0, n+1
	if e.visual == visualChar {
		if row == r0 {
			from = c0
		}
		if row == r1 {
			to = c1 + 1
		}
	}
	return from, to
}

func (e *vimEditor) deleteSelection() {
	r0, c0, r1, c1 := e.selection()
	if e.visual == visualLine {
		e.deleteLines(r0, r1)
		return
	}
	text := e.selectedText()
	head := append([]rune(nil), e.lines[r0][:min(c0, len(e.lines[r0]))]...)
	tail := e.lines[r1][min(c1+1, len(e.lines[r1])):]
	e.lines[r0] = append(head, tail...)
	e.lines = append(e.lines[:r0+1], e.lines[r1+1:]...)
	e.reg, e.regLine = []string{text}, false
	e.row, e.col = r0, c0
}

var visualMotions = map[string]bool{
	"h": true, "j": true, "k": true, "l": true, "left": true, "right": true, "up": true, "down": true,
	"w": true, "b": true, "e": true, "0": true, "^": true, "$": true, "home": true, "end": true, "G": true, "g": true,
}

func (e *vimEditor) visualKey(key string) bool {
	if e.pending == "g" {
		return e.normalKey(key)
	}
	switch key {
	case "esc":
		e.visual = visualNone
	case "v", "V":
		mode := visualChar
		if key == "V" {
			mode = visualLine
		}
		if e.visual == mode {
			e.visual = visualNone
		} else {
			e.visual = mode
		}
	case "o":
		e.row, e.col, e.vrow, e.vcol = e.vrow, e.vcol, e.row, e.col
	case "y":
		e.reg, e.regLine = []string{e.selectedText()}, e.visual == visualLine
		if e.regLine {
			e.reg = strings.Split(e.selectedText(), "\n")
		}
		r0, c0, _, _ := e.selection()
		e.row, e.col = r0, c0
		e.visual = visualNone
	case "d", "x":
		e.snapshot()
		e.deleteSelection()
		e.visual = visualNone
	case "c":
		e.snapshot()
		line := e.visual == visualLine
		r0, _, _, _ := e.selection()
		e.deleteSelection()
		e.visual = visualNone
		if line && !(len(e.lines) == 1 && len(e.lines[0]) == 0) { // the whole buffer left one empty line already
			e.lines = append(e.lines[:r0], append([][]rune{{}}, e.lines[r0:]...)...)
			e.row, e.col = r0, 0
		}
		e.insert = true
		e.clamp()
		return true
	default:
		if visualMotions[key] {
			return e.normalKey(key)
		}
		return false
	}
	e.clamp()
	return true
}

// ---- dot repeat ----

// changeStarters begin a change that `.` can repeat.
var changeStarters = map[string]bool{
	"x": true, "D": true, "C": true, "J": true, "p": true, "P": true, "d": true, "c": true,
	"i": true, "a": true, "I": true, "A": true, "o": true, "O": true,
}

func (e *vimEditor) repeatLast() {
	if len(e.lastChange) == 0 {
		return
	}
	e.replaying = true
	for _, k := range e.lastChange {
		e.handleKey(k)
	}
	e.replaying = false
}

// ---- completion ----

type completion struct {
	items []string
	sel   int
	start int // column where the completed word starts
}

// schemaInfo is shared by pointer between the app and editor.
type schemaInfo struct {
	tables  []string
	columns map[string][]string
}

var refRe = regexp.MustCompile("(?i)\\b(?:from|join|update|into)\\s+`?([A-Za-z0-9_$]+)`?(?:\\s+(?:as\\s+)?`?([A-Za-z0-9_$]+)`?)?")

var notAlias = map[string]bool{"WHERE": true, "ON": true, "JOIN": true, "LEFT": true, "RIGHT": true, "INNER": true,
	"GROUP": true, "ORDER": true, "LIMIT": true, "SET": true, "USING": true, "VALUES": true, "CROSS": true, "OUTER": true}

// referencedTables maps aliases and names to table names mentioned in text.
func referencedTables(text string) map[string]string {
	out := map[string]string{}
	for _, m := range refRe.FindAllStringSubmatch(text, -1) {
		out[strings.ToLower(m[1])] = m[1]
		if m[2] != "" && !notAlias[strings.ToUpper(m[2])] {
			out[strings.ToLower(m[2])] = m[1]
		}
	}
	return out
}

func (e *vimEditor) wordBeforeCursor() (qual, prefix string, start int) {
	l := e.line()
	start = e.col
	for start > 0 && isWord(l[start-1]) {
		start--
	}
	prefix = string(l[start:e.col])
	if start > 0 && l[start-1] == '.' {
		q := start - 1
		for q > 0 && (isWord(l[q-1]) || l[q-1] == '`' || l[q-1] == '"') {
			q--
		}
		qual = strings.Trim(string(l[q:start-1]), "`\"")
	}
	return
}

func (e *vimEditor) candidates(qual, prefix string) []string {
	if e.schema == nil {
		return nil
	}
	lp := strings.ToLower(prefix)
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if !seen[s] && strings.HasPrefix(strings.ToLower(s), lp) && !strings.EqualFold(s, prefix) {
			seen[s] = true
			out = append(out, s)
		}
	}
	refs := referencedTables(e.Text())
	if qual != "" {
		t := refs[strings.ToLower(qual)]
		if t == "" {
			t = qual
		}
		for name, cols := range e.schema.columns {
			if strings.EqualFold(name, t) {
				for _, c := range cols {
					add(c)
				}
			}
		}
		return out
	}
	if prefix == "" {
		return nil
	}
	var refCols []string
	for _, t := range refs {
		for name, cols := range e.schema.columns {
			if strings.EqualFold(name, t) {
				refCols = append(refCols, cols...)
			}
		}
	}
	sort.Strings(refCols)
	for _, c := range refCols {
		add(c)
	}
	for _, t := range e.schema.tables {
		add(t)
	}
	var kws []string
	for k := range sqlKeywords {
		kws = append(kws, k)
	}
	sort.Strings(kws)
	lower := prefix == strings.ToLower(prefix)
	for _, k := range kws {
		if lower {
			k = strings.ToLower(k)
		}
		add(k)
	}
	if len(out) > 50 {
		out = out[:50]
	}
	return out
}

// openCompletion starts completion at the cursor. It returns false when
// there is nothing to complete.
func (e *vimEditor) openCompletion() bool {
	qual, prefix, start := e.wordBeforeCursor()
	if prefix == "" && qual == "" {
		return false
	}
	items := e.candidates(qual, prefix)
	switch len(items) {
	case 0:
		return false
	case 1:
		e.acceptCompletion(items[0], start)
		return true
	}
	e.comp = &completion{items: items, start: start}
	return true
}

func (e *vimEditor) acceptCompletion(item string, start int) {
	l := e.line()
	nl := append(append(append([]rune(nil), l[:start]...), []rune(item)...), l[e.col:]...)
	e.lines[e.row] = nl
	e.col = start + len([]rune(item))
	e.comp = nil
}

func (e *vimEditor) refreshCompletion() {
	if e.comp == nil {
		return
	}
	qual, prefix, start := e.wordBeforeCursor()
	if start != e.comp.start || (prefix == "" && qual == "") {
		e.comp = nil
		return
	}
	items := e.candidates(qual, prefix)
	if len(items) == 0 {
		e.comp = nil
		return
	}
	e.comp.items, e.comp.sel = items, min(e.comp.sel, len(items)-1)
}

// completionKey handles keys while the popup is open.
func (e *vimEditor) completionKey(k tea.KeyPressMsg) bool {
	c := e.comp
	switch k.String() {
	case "tab", "ctrl+n", "down":
		c.sel = (c.sel + 1) % len(c.items)
	case "shift+tab", "ctrl+p", "up":
		c.sel = (c.sel + len(c.items) - 1) % len(c.items)
	case "enter":
		e.acceptCompletion(c.items[c.sel], c.start)
	case "esc":
		e.comp = nil
	default:
		return false
	}
	return true
}

// overlayCompletion draws the popup into rendered editor lines.
func (e *vimEditor) overlayCompletion(st theme.Styles, out []string, gutter, w int) []string {
	c := e.comp
	if c == nil {
		return out
	}
	itemW := 0
	for _, it := range c.items {
		itemW = max(itemW, lipgloss.Width(it))
	}
	itemW = min(itemW+2, max(10, w-gutter-2))
	x := gutter + 1 + max(0, c.start-e.left)
	x = min(x, max(0, w-itemW))
	y := e.row - e.top + 1
	n := min(len(c.items), 8)
	first := max(0, c.sel-n+1)
	bg := lipgloss.NewStyle().Background(st.P.LighterBackground).Foreground(st.P.Foreground)
	for i := 0; i < n; i++ {
		row := y + i
		if row >= len(out) {
			break
		}
		it := c.items[first+i]
		cell := fit(" "+it, itemW)
		if first+i == c.sel {
			cell = st.Cursor.Render(cell)
		} else {
			cell = bg.Render(cell)
		}
		out[row] = ansiCut(out[row], 0, x) + cell + ansiCut(out[row], x+itemW, w)
	}
	return out
}
