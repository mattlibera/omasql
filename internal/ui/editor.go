package ui

import (
	"strconv"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mattlibera/omasql/internal/theme"
)

// vimEditor is a small modal (vim-style) text editor for SQL buffers. It
// covers the motions and operators people reach for constantly; anything
// beyond that is one keypress away in real $EDITOR.
type vimEditor struct {
	identQuote rune // ` (MySQL, the default) or " (Postgres)
	lines      [][]rune
	row        int
	col        int
	insert     bool
	pending    string // operator/prefix awaiting its second key: d y c g
	reg        []string
	regLine    bool // register holds whole lines
	undo       []edSnap
	redo       []edSnap
	top        int
	left       int
	dirty      bool

	visual     int // visualNone | visualChar | visualLine
	vrow, vcol int // visual anchor

	lastChange []tea.KeyPressMsg // for `.`
	rec        []tea.KeyPressMsg
	recording  bool
	replaying  bool

	comp   *completion
	schema *schemaInfo
}

type edSnap struct {
	text     string
	row, col int
}

// quote is the identifier quote for highlighting.
func (e *vimEditor) quote() rune {
	if e.identQuote == 0 {
		return '`'
	}
	return e.identQuote
}

func newEditor(text string) vimEditor {
	e := vimEditor{}
	e.setText(text)
	return e
}

func (e *vimEditor) setText(text string) {
	e.lines = nil
	for _, l := range strings.Split(text, "\n") {
		e.lines = append(e.lines, []rune(l))
	}
	e.row, e.col, e.top, e.left = 0, 0, 0, 0
	e.undo, e.redo, e.dirty = nil, nil, false
}

func (e *vimEditor) Text() string {
	parts := make([]string, len(e.lines))
	for i, l := range e.lines {
		parts[i] = string(l)
	}
	return strings.Join(parts, "\n")
}

// Offset is the byte offset of the cursor in Text().
func (e *vimEditor) Offset() int {
	off := 0
	for i := 0; i < e.row; i++ {
		off += len(string(e.lines[i])) + 1
	}
	return off + len(string(e.lines[e.row][:min(e.col, len(e.lines[e.row]))]))
}

func (e *vimEditor) snapshot() {
	e.undo = append(e.undo, edSnap{e.Text(), e.row, e.col})
	if len(e.undo) > 200 {
		e.undo = e.undo[1:]
	}
	e.redo = nil
	e.dirty = true
}

func (e *vimEditor) restore(s edSnap) {
	cur := edSnap{e.Text(), e.row, e.col}
	lines := strings.Split(s.text, "\n")
	e.lines = e.lines[:0]
	for _, l := range lines {
		e.lines = append(e.lines, []rune(l))
	}
	e.row, e.col = s.row, s.col
	e.clamp()
	_ = cur
}

func (e *vimEditor) line() []rune { return e.lines[e.row] }

// clamp keeps the cursor in bounds; in normal mode it sits on a character.
func (e *vimEditor) clamp() {
	e.row = min(max(e.row, 0), len(e.lines)-1)
	n := len(e.line())
	if e.insert {
		e.col = min(max(e.col, 0), n)
	} else {
		e.col = min(max(e.col, 0), max(n-1, 0))
	}
}

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

func class(r rune) int {
	switch {
	case unicode.IsSpace(r):
		return 0
	case isWord(r):
		return 1
	}
	return 2
}

// wordForward moves to the start of the next word, crossing lines.
func (e *vimEditor) wordForward() {
	l := e.line()
	if e.col < len(l) {
		c := class(l[e.col])
		for e.col < len(l) && class(l[e.col]) == c && c != 0 {
			e.col++
		}
	}
	for {
		l = e.line()
		for e.col < len(l) && class(l[e.col]) == 0 {
			e.col++
		}
		if e.col < len(l) || e.row == len(e.lines)-1 {
			return
		}
		e.row++
		e.col = 0
		if len(e.line()) == 0 {
			return
		}
	}
}

func (e *vimEditor) wordBackward() {
	for {
		if e.col == 0 {
			if e.row == 0 {
				return
			}
			e.row--
			e.col = len(e.line())
			if e.col == 0 {
				return
			}
		}
		l := e.line()
		e.col--
		for e.col > 0 && class(l[e.col]) == 0 {
			e.col--
		}
		if class(l[e.col]) == 0 {
			continue
		}
		c := class(l[e.col])
		for e.col > 0 && class(l[e.col-1]) == c {
			e.col--
		}
		return
	}
}

func (e *vimEditor) wordEnd() {
	l := e.line()
	if e.col < len(l)-1 {
		e.col++
	}
	for e.col < len(l) && class(l[e.col]) == 0 {
		e.col++
	}
	if e.col >= len(l) {
		return
	}
	c := class(l[e.col])
	for e.col < len(l)-1 && class(l[e.col+1]) == c {
		e.col++
	}
}

func firstNonBlank(l []rune) int {
	for i, r := range l {
		if !unicode.IsSpace(r) {
			return i
		}
	}
	return 0
}

func indentOf(l []rune) []rune {
	return append([]rune(nil), l[:firstNonBlank(l)]...)
}

func (e *vimEditor) insertText(s string) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\t", "  ")
	for i, part := range strings.Split(s, "\n") {
		if i > 0 {
			e.newline(false)
		}
		l := e.line()
		r := []rune(part)
		nl := make([]rune, 0, len(l)+len(r))
		nl = append(nl, l[:e.col]...)
		nl = append(nl, r...)
		nl = append(nl, l[e.col:]...)
		e.lines[e.row] = nl
		e.col += len(r)
	}
}

func (e *vimEditor) newline(autoindent bool) {
	l := e.line()
	head, tail := append([]rune(nil), l[:e.col]...), append([]rune(nil), l[e.col:]...)
	var ind []rune
	if autoindent {
		ind = indentOf(head)
	}
	e.lines[e.row] = head
	rest := append(ind, tail...)
	e.lines = append(e.lines[:e.row+1], append([][]rune{rest}, e.lines[e.row+1:]...)...)
	e.row++
	e.col = len(ind)
}

func (e *vimEditor) deleteLines(from, to int) {
	e.reg, e.regLine = nil, true
	for i := from; i <= to; i++ {
		e.reg = append(e.reg, string(e.lines[i]))
	}
	e.lines = append(e.lines[:from], e.lines[to+1:]...)
	if len(e.lines) == 0 {
		e.lines = [][]rune{{}}
	}
	e.row = min(from, len(e.lines)-1)
	e.col = firstNonBlank(e.line())
}

// deleteRange removes [c0,c1) on the current line into the register.
func (e *vimEditor) deleteRange(c0, c1 int) {
	l := e.line()
	c1 = min(c1, len(l))
	if c0 >= c1 {
		return
	}
	e.reg, e.regLine = []string{string(l[c0:c1])}, false
	e.lines[e.row] = append(append([]rune(nil), l[:c0]...), l[c1:]...)
	e.col = c0
}

func (e *vimEditor) wordEndForOperator() int {
	l := e.line()
	c := e.col
	if c >= len(l) {
		return c
	}
	k := class(l[c])
	for c < len(l) && class(l[c]) == k && k != 0 {
		c++
	}
	for c < len(l) && class(l[c]) == 0 {
		c++
	}
	return c
}

func (e *vimEditor) paste(after bool) {
	if len(e.reg) == 0 {
		return
	}
	e.snapshot()
	if e.regLine {
		at := e.row
		if after {
			at++
		}
		var ins [][]rune
		for _, s := range e.reg {
			ins = append(ins, []rune(s))
		}
		e.lines = append(e.lines[:at], append(ins, e.lines[at:]...)...)
		e.row, e.col = at, firstNonBlank(e.lines[at])
		return
	}
	if after && len(e.line()) > 0 {
		e.col++
	}
	e.insert = true
	e.insertText(e.reg[0])
	e.insert = false
	e.col--
	e.clamp()
}

// handleKey applies a key. It returns false if the key isn't an editor key,
// so the caller can treat it as a command.
func (e *vimEditor) handleKey(k tea.KeyPressMsg) bool {
	key := k.String()
	if e.insert && e.comp != nil && e.completionKey(k) {
		return true
	}
	if !e.insert && e.visual != visualNone {
		return e.visualKey(key)
	}
	if !e.insert && e.pending == "" && !e.replaying {
		switch key {
		case ".":
			e.repeatLast()
			return true
		case "v", "V":
			e.visual = visualChar
			if key == "V" {
				e.visual = visualLine
			}
			e.vrow, e.vcol = e.row, e.col
			return true
		}
	}
	startRec := !e.replaying && !e.insert && e.pending == "" && changeStarters[key]
	var ok bool
	if e.insert {
		if (key == "tab" || key == "ctrl+n") && e.openCompletion() {
			ok = true
		} else {
			ok = e.insertKey(k)
		}
	} else {
		ok = e.normalKey(key)
	}
	if !e.replaying {
		if startRec {
			e.rec, e.recording = []tea.KeyPressMsg{k}, true
		} else if e.recording && ok {
			e.rec = append(e.rec, k)
		}
		if e.recording && !e.insert && e.pending == "" {
			e.lastChange, e.recording = e.rec, false
		}
	}
	if e.insert {
		e.refreshCompletion()
	} else {
		e.comp = nil
	}
	return ok
}

func (e *vimEditor) insertKey(k tea.KeyPressMsg) bool {
	switch k.String() {
	case "esc":
		e.insert = false
		e.col--
		e.clamp()
	case "enter":
		e.newline(true)
	case "backspace":
		if e.col > 0 {
			l := e.line()
			e.lines[e.row] = append(append([]rune(nil), l[:e.col-1]...), l[e.col:]...)
			e.col--
		} else if e.row > 0 {
			prev := e.lines[e.row-1]
			e.col = len(prev)
			e.lines[e.row-1] = append(append([]rune(nil), prev...), e.line()...)
			e.lines = append(e.lines[:e.row], e.lines[e.row+1:]...)
			e.row--
		}
	case "delete":
		l := e.line()
		if e.col < len(l) {
			e.lines[e.row] = append(append([]rune(nil), l[:e.col]...), l[e.col+1:]...)
		} else if e.row < len(e.lines)-1 {
			e.lines[e.row] = append(append([]rune(nil), l...), e.lines[e.row+1]...)
			e.lines = append(e.lines[:e.row+1], e.lines[e.row+2:]...)
		}
	case "left":
		e.col = max(e.col-1, 0)
	case "right":
		e.col = min(e.col+1, len(e.line()))
	case "up":
		e.row = max(e.row-1, 0)
		e.clamp()
	case "down":
		e.row = min(e.row+1, len(e.lines)-1)
		e.clamp()
	case "home":
		e.col = 0
	case "end":
		e.col = len(e.line())
	case "tab":
		e.insertText("  ")
	case "shift+tab":
	case "space":
		e.insertText(" ")
	default:
		if k.Text == "" || k.Mod&(tea.ModCtrl|tea.ModAlt) != 0 {
			return false
		}
		e.insertText(k.Text)
	}
	e.dirty = true
	return true
}

func (e *vimEditor) startInsert() {
	e.snapshot()
	e.insert = true
}

func (e *vimEditor) normalKey(key string) bool {
	if p := e.pending; p != "" {
		e.pending = ""
		switch p + key {
		case "gg":
			e.row, e.col = 0, 0
		case "dd":
			e.snapshot()
			e.deleteLines(e.row, e.row)
		case "yy":
			e.reg, e.regLine = []string{string(e.line())}, true
		case "cc":
			e.snapshot()
			ind := indentOf(e.line())
			e.reg, e.regLine = []string{string(e.line())}, true
			e.lines[e.row] = ind
			e.col = len(ind)
			e.insert = true
		case "dw":
			e.snapshot()
			e.deleteRange(e.col, e.wordEndForOperator())
			e.clamp()
		case "cw", "ce":
			e.snapshot()
			end := e.col
			l := e.line()
			if end < len(l) {
				k := class(l[end])
				for end < len(l) && class(l[end]) == k {
					end++
				}
			}
			e.deleteRange(e.col, end)
			e.insert = true
		case "d$", "dj", "dk":
			e.snapshot()
			switch key {
			case "$":
				e.deleteRange(e.col, len(e.line()))
				e.clamp()
			case "j":
				if e.row < len(e.lines)-1 {
					e.deleteLines(e.row, e.row+1)
				}
			case "k":
				if e.row > 0 {
					e.deleteLines(e.row-1, e.row)
				}
			}
		}
		return true
	}
	switch key {
	case "h", "left":
		e.col--
	case "l", "right":
		e.col++
	case "j", "down":
		e.row++
	case "k", "up":
		e.row--
	case "w":
		e.wordForward()
	case "b":
		e.wordBackward()
	case "e":
		e.wordEnd()
	case "0", "home":
		e.col = 0
	case "^":
		e.col = firstNonBlank(e.line())
	case "$", "end":
		e.col = len(e.line())
	case "G":
		e.row = len(e.lines) - 1
		e.col = firstNonBlank(e.line())
	case "g", "d", "y", "c":
		e.pending = key
	case "i":
		e.startInsert()
	case "a":
		e.startInsert()
		e.col = min(e.col+1, len(e.line()))
	case "I":
		e.startInsert()
		e.col = firstNonBlank(e.line())
	case "A":
		e.startInsert()
		e.col = len(e.line())
	case "o", "O":
		e.startInsert()
		ind := indentOf(e.line())
		at := e.row + 1
		if key == "O" {
			at = e.row
		}
		e.lines = append(e.lines[:at], append([][]rune{append([]rune(nil), ind...)}, e.lines[at:]...)...)
		e.row, e.col = at, len(ind)
	case "x":
		if len(e.line()) > 0 {
			e.snapshot()
			e.deleteRange(e.col, e.col+1)
		}
	case "D":
		e.snapshot()
		e.deleteRange(e.col, len(e.line()))
	case "C":
		e.snapshot()
		e.deleteRange(e.col, len(e.line()))
		e.insert = true
		return true
	case "J":
		if e.row < len(e.lines)-1 {
			e.snapshot()
			cur := strings.TrimRight(string(e.line()), " ")
			next := strings.TrimLeft(string(e.lines[e.row+1]), " ")
			e.lines[e.row] = []rune(cur + " " + next)
			e.lines = append(e.lines[:e.row+1], e.lines[e.row+2:]...)
			e.col = len([]rune(cur))
		}
	case "p":
		e.paste(true)
	case "P":
		e.paste(false)
	case "u":
		if n := len(e.undo); n > 0 {
			e.redo = append(e.redo, edSnap{e.Text(), e.row, e.col})
			e.restore(e.undo[n-1])
			e.undo = e.undo[:n-1]
		}
	case "ctrl+r":
		if n := len(e.redo); n > 0 {
			e.undo = append(e.undo, edSnap{e.Text(), e.row, e.col})
			e.restore(e.redo[n-1])
			e.redo = e.redo[:n-1]
		}
	default:
		return false
	}
	e.clamp()
	return true
}

func (e *vimEditor) modeName() string {
	switch e.visual {
	case visualChar:
		return "VISUAL"
	case visualLine:
		return "VISUAL LINE"
	}
	if e.insert {
		return "INSERT"
	}
	if e.pending != "" {
		return "NORMAL " + e.pending
	}
	return "NORMAL"
}

// lines renders the buffer with line numbers, highlighting and the cursor.
func (e *vimEditor) render(st theme.Styles, w, h int, focused bool) []string {
	if h <= 0 {
		return nil
	}
	if e.row < e.top {
		e.top = e.row
	}
	if e.row >= e.top+h {
		e.top = e.row - h + 1
	}
	gutter := len(strconv.Itoa(len(e.lines))) + 1
	tw := max(1, w-gutter-1)
	if e.col < e.left {
		e.left = e.col
	}
	if e.col >= e.left+tw {
		e.left = e.col - tw + 1
	}
	var out []string
	for i := e.top; i < len(e.lines) && len(out) < h; i++ {
		num := st.Muted.Render(lipgloss.NewStyle().Width(gutter).Align(lipgloss.Right).Render(strconv.Itoa(i + 1)))
		if i == e.row && focused {
			num = st.FooterKey.Render(lipgloss.NewStyle().Width(gutter).Align(lipgloss.Right).Render(strconv.Itoa(i + 1)))
		}
		cursor := -1
		if focused && i == e.row {
			cursor = e.col
		}
		s0, s1 := e.selectionCols(i)
		out = append(out, num+" "+highlightLine(st, e.lines[i], e.left, tw, cursor, e.insert, s0, s1, e.quote()))
	}
	for len(out) < h {
		out = append(out, st.Muted.Render(strings.Repeat(" ", gutter-1)+"~"))
	}
	if focused {
		out = e.overlayCompletion(st, out, gutter, w)
	}
	return out
}

var sqlKeywords = map[string]bool{}

func init() {
	for _, k := range strings.Fields(`SELECT FROM WHERE AND OR NOT IN IS NULL AS ON JOIN LEFT RIGHT INNER OUTER CROSS
		FULL NATURAL USING GROUP BY ORDER HAVING LIMIT OFFSET UNION ALL DISTINCT INSERT INTO VALUES UPDATE SET
		DELETE CREATE TABLE VIEW INDEX DROP ALTER ADD COLUMN PRIMARY KEY FOREIGN REFERENCES UNIQUE DEFAULT
		TRUNCATE SHOW DESCRIBE DESC ASC EXPLAIN WITH RECURSIVE CASE WHEN THEN ELSE END LIKE BETWEEN EXISTS
		TRUE FALSE IF REPLACE DATABASE DATABASES TABLES USE BEGIN COMMIT ROLLBACK TRANSACTION INTERVAL
		COUNT SUM AVG MIN MAX COALESCE CAST CONCAT NOW OVER PARTITION ROWS RANGE WINDOW LATERAL FOR LOCK
		DUPLICATE IGNORE CALL PROCEDURE FUNCTION TRIGGER RETURNS KILL QUERY STATUS VARIABLES PROCESSLIST`) {
		sqlKeywords[k] = true
	}
}

// highlightLine renders runes [left, left+w) of a line with simple SQL
// highlighting, marking the cursor cell. Multi-line strings and block
// comments are highlighted per line only.
// highlightLine styles one line; identQuote is ` for MySQL, " for Postgres.
func highlightLine(st theme.Styles, l []rune, left, w, cursor int, insert bool, sel0, sel1 int, identQuote rune) string {
	kw := lipgloss.NewStyle().Foreground(st.P.Magenta).Bold(true)
	str := lipgloss.NewStyle().Foreground(st.P.Green)
	num := lipgloss.NewStyle().Foreground(st.P.Orange)
	com := st.Muted.Italic(true)
	plain := st.Text

	styles := make([]lipgloss.Style, len(l))
	for i := range styles {
		styles[i] = plain
	}
	for i := 0; i < len(l); {
		r := l[i]
		switch {
		case r == '-' && i+1 < len(l) && l[i+1] == '-', r == '#':
			for j := i; j < len(l); j++ {
				styles[j] = com
			}
			i = len(l)
		case r == '/' && i+1 < len(l) && l[i+1] == '*':
			j := i + 2
			for j < len(l)-1 && !(l[j] == '*' && l[j+1] == '/') {
				j++
			}
			j = min(j+2, len(l))
			for k := i; k < j; k++ {
				styles[k] = com
			}
			i = j
		case r == '\'' || (r == '"' && identQuote != '"'):
			j := i + 1
			for j < len(l) && l[j] != r {
				if l[j] == '\\' {
					j++
				}
				j++
			}
			j = min(j+1, len(l))
			for k := i; k < j; k++ {
				styles[k] = str
			}
			i = j
		case r == identQuote:
			j := i + 1
			for j < len(l) && l[j] != identQuote {
				j++
			}
			i = min(j+1, len(l))
		case unicode.IsDigit(r) && (i == 0 || !isWord(l[i-1])):
			j := i
			for j < len(l) && (unicode.IsDigit(l[j]) || l[j] == '.') {
				j++
			}
			for k := i; k < j; k++ {
				styles[k] = num
			}
			i = j
		case isWord(r):
			j := i
			for j < len(l) && isWord(l[j]) {
				j++
			}
			if sqlKeywords[strings.ToUpper(string(l[i:j]))] {
				for k := i; k < j; k++ {
					styles[k] = kw
				}
			}
			i = j
		default:
			i++
		}
	}

	var b strings.Builder
	used := 0
	for i := left; i < len(l) && used < w; i++ {
		ch := string(l[i])
		cw := ansi.StringWidth(ch)
		if used+cw > w {
			break
		}
		switch {
		case i == cursor:
			b.WriteString(cursorStyle(st, insert).Render(ch))
		case i >= sel0 && i < sel1:
			b.WriteString(styles[i].Background(st.P.Selection).Render(ch))
		default:
			b.WriteString(styles[i].Render(ch))
		}
		used += cw
	}
	if cursor >= len(l) && cursor >= left && used < w {
		b.WriteString(cursorStyle(st, insert).Render(" "))
		used++
	}
	return b.String() + strings.Repeat(" ", max(0, w-used))
}

func cursorStyle(st theme.Styles, insert bool) lipgloss.Style {
	if insert {
		return lipgloss.NewStyle().Underline(true).Foreground(st.P.Accent).Bold(true)
	}
	return st.Cursor
}

// scroll moves the cursor d lines (mouse wheel).
func (e *vimEditor) scroll(d int) {
	e.row += d
	e.clamp()
}
