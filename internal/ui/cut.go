package ui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// ansiCut returns the cells [from, to) of an ANSI-styled line, padding with
// spaces if the line is shorter.
func ansiCut(s string, from, to int) string {
	if to <= from {
		return ""
	}
	out := ansi.Cut(s, from, to)
	if w := ansi.StringWidth(out); w < to-from {
		out += strings.Repeat(" ", to-from-w)
	}
	return out
}
