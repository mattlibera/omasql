package ui

import (
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/theme"
)

// box draws a lazygit-style rounded panel with the title in the top border.
// lines are the content; they are truncated/padded to the inner width.
func box(st theme.Styles, title string, lines []string, w, h int, focused bool) string {
	if w < 4 || h < 2 {
		return ""
	}
	bs, ts := st.Border, st.Title
	if focused {
		bs, ts = st.BorderFocused, st.TitleFocused
	}
	inner := w - 2
	t := ansi.Truncate(title, inner-2, "…")
	top := bs.Render("╭─") + ts.Render(t) + bs.Render(strings.Repeat("─", max(0, inner-1-lipgloss.Width(t)))+"╮")
	var b strings.Builder
	b.WriteString(top)
	for i := 0; i < h-2; i++ {
		line := ""
		if i < len(lines) {
			line = lines[i]
		}
		b.WriteString("\n" + bs.Render("│") + fit(line, inner) + bs.Render("│"))
	}
	b.WriteString("\n" + bs.Render("╰"+strings.Repeat("─", inner)+"╯"))
	return b.String()
}

// fit truncates or pads s to exactly w display cells.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	sw := lipgloss.Width(s)
	if sw > w {
		return ansi.Truncate(s, w, "…")
	}
	return s + strings.Repeat(" ", w-sw)
}

func humanBytes(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func humanRows(n int64) string {
	switch {
	case n < 0:
		return "" // unknown (SQLite keeps no estimate)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%dk", n/1000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprint(n)
}

// CellText is the plain (unstyled) one-line display text for a value.
func CellText(v db.Value) string {
	if v.Default {
		return "DEFAULT"
	}
	if v.Null {
		return "NULL"
	}
	if v.Binary || !utf8.Valid(v.Raw) {
		if len(v.Raw) > 64 {
			return "<blob " + humanBytes(len(v.Raw)) + ">"
		}
		return "0x" + hex.EncodeToString(v.Raw)
	}
	r := strings.NewReplacer("\r\n", "↵", "\n", "↵", "\r", "↵", "\t", "→")
	return r.Replace(string(v.Raw))
}

// RenderCell renders a value into exactly width cells.
func RenderCell(st theme.Styles, v db.Value, width int) string {
	txt := fit(CellText(v), width)
	if v.Null || v.Default {
		return st.Null.Render(txt)
	}
	if v.Binary {
		return st.Muted.Render(txt)
	}
	return txt
}

// FullText is the multi-line value used in the record view.
func FullText(v db.Value) string {
	if v.Default {
		return "DEFAULT"
	}
	if v.Null {
		return "NULL"
	}
	if v.Binary || !utf8.Valid(v.Raw) {
		if len(v.Raw) > 256 {
			return fmt.Sprintf("<blob %s> 0x%s…", humanBytes(len(v.Raw)), hex.EncodeToString(v.Raw[:128]))
		}
		return "0x" + hex.EncodeToString(v.Raw)
	}
	return strings.ReplaceAll(string(v.Raw), "\t", "    ")
}
