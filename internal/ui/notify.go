package ui

import (
	"context"
	"errors"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/notify"
)

// Notifier sends desktop notifications; *notify.System in production.
type Notifier interface {
	// Window returns omasql's Hyprland window and whether it is active;
	// ok is false when that can't be determined.
	Window(ctx context.Context) (addr string, active, ok bool)
	Send(ctx context.Context, n notify.Note) error
}

// Terminal focus as reported by focus events (DECSET 1004).
const (
	focusUnknown = iota
	focusIn
	focusOut
)

// notifyDone sends a notification for a long query that finished while
// omasql wasn't focused. Cancelled queries don't notify: you were there.
func (m Model) notifyDone(msg queryDoneMsg, took time.Duration) tea.Cmd {
	if m.notifier == nil || m.notifyAfter <= 0 || took < m.notifyAfter || errors.Is(msg.err, db.ErrCancelled) {
		return nil
	}
	n := notify.Note{Title: "Query finished"}
	summary := "done"
	if msg.err != nil {
		n.Title, n.Failed = "Query failed", true
		summary = cut(oneLine(msg.err.Error()), 120)
	} else if k := len(msg.results); k > 0 {
		r := msg.results[k-1]
		if r.HasRows {
			summary = fmt.Sprintf("%d rows", len(r.Rows))
		} else {
			summary = fmt.Sprintf("%d affected", r.Affected)
		}
		if k > 1 {
			summary = fmt.Sprintf("%d statements · last: %s", k, summary)
		}
	}
	conn := ""
	if m.active != nil {
		conn = m.active.DisplayName() + " · "
	}
	n.Body = fmt.Sprintf("%s%s · %s\n%s", conn, took.Round(100*time.Millisecond), summary, cut(oneLine(msg.sql), 100))
	termFocus, nf := m.termFocus, m.notifier
	return func() tea.Msg {
		ctx := context.Background()
		addr, active, ok := nf.Window(ctx)
		focused := false
		switch {
		case termFocus != focusUnknown:
			// The terminal knows best (it also covers tmux panes).
			focused = termFocus == focusIn
		case ok:
			focused = active
		default:
			return nil // can't tell; don't nag
		}
		if focused {
			return nil
		}
		n.Window = addr
		_ = nf.Send(ctx, n)
		return nil
	}
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
