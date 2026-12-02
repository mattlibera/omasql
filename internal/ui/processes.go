package ui

import (
	"context"
	"fmt"
	"strconv"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/keymap"
)

const (
	mainProcesses   = 3
	processInterval = 2 * time.Second
)

func init() { mainTabNames = append(mainTabNames, "Processes") }

// processTick schedules the next refresh; tests replace it to drive ticks by hand.
var processTick = func(seq int) tea.Cmd {
	return tea.Tick(processInterval, func(time.Time) tea.Msg { return processTickMsg{seq} })
}

type processState struct {
	g       grid
	seq     int
	loading bool
	err     error
	at      time.Time
	ticking bool
}

type processesMsg struct {
	seq int
	r   db.Result
	err error
}

type processTickMsg struct{ seq int }

type killDoneMsg struct {
	id   int64
	conn bool
	err  error
}

func (m Model) needProcesses() bool {
	return m.mainTab == mainProcesses && m.sess != nil && !m.pl.loading && !m.pl.ticking
}

// loadProcesses fetches the list now; a tick follows the reply.
func (m *Model) loadProcesses() tea.Cmd {
	m.pl.seq++
	m.pl.loading = true
	seq, sess := m.pl.seq, m.sess
	return func() tea.Msg {
		ctx, cancel := ctxT()
		defer cancel()
		r, err := sess.Processes(ctx)
		return processesMsg{seq, r, err}
	}
}

func (m *Model) onProcesses(msg processesMsg) tea.Cmd {
	if msg.seq != m.pl.seq {
		return nil
	}
	m.pl.loading, m.pl.err, m.pl.at = false, msg.err, time.Now()
	if msg.err == nil {
		// keep the cursor on the same thread id across refreshes
		var keepID string
		if g := &m.pl.g; g.cur < len(g.rows) && len(g.rows[g.cur]) > 0 {
			keepID = string(g.rows[g.cur][0].Raw)
		}
		col, top := m.pl.g.col, m.pl.g.top
		m.pl.g.setResult(msg.r.Columns, msg.r.Rows, msg.r.Truncated, msg.r.Took)
		m.pl.g.col = min(col, max(0, len(m.pl.g.cols)-1))
		m.pl.g.top = top
		for i, row := range m.pl.g.rows {
			if string(row[0].Raw) == keepID {
				m.pl.g.cur = i
			}
		}
	} else {
		m.pl.g.setMessage(m.st.Error.Render(oneLine(msg.err.Error())))
	}
	if m.mainTab != mainProcesses {
		return nil
	}
	m.pl.ticking = true
	return processTick(m.pl.seq)
}

func (m *Model) onProcessTick(msg processTickMsg) tea.Cmd {
	if msg.seq != m.pl.seq {
		return nil
	}
	m.pl.ticking = false
	if m.mainTab != mainProcesses || m.sess == nil {
		return nil
	}
	return m.loadProcesses()
}

func (m Model) selectedThread() (int64, string, bool) {
	g := m.pl.g
	if g.cur >= len(g.rows) || len(g.rows[g.cur]) < 8 {
		return 0, "", false
	}
	id, err := strconv.ParseInt(string(g.rows[g.cur][0].Raw), 10, 64)
	if err != nil {
		return 0, "", false
	}
	return id, oneLine(CellText(g.rows[g.cur][7])), true
}

func (m Model) killMenu() Model {
	id, info, ok := m.selectedThread()
	if !ok {
		return m
	}
	kill := func(conn bool) func(Model) (Model, tea.Cmd) {
		return func(m Model) (Model, tea.Cmd) {
			sess := m.sess
			return m, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				return killDoneMsg{id, conn, sess.Kill(ctx, id, conn)}
			}
		}
	}
	title := fmt.Sprintf("Kill thread %d", id)
	if info != "" && info != "NULL" {
		title += ": " + info
	}
	stop, drop := fmt.Sprintf("KILL QUERY %d", id), fmt.Sprintf("KILL %d", id)
	if m.dialect() == db.Postgres {
		stop, drop = fmt.Sprintf("pg_cancel_backend(%d)", id), fmt.Sprintf("pg_terminate_backend(%d)", id)
	}
	return m.openMenu(title, []menuItem{
		{key: "q", label: stop + " — stop the running statement", act: kill(false)},
		{key: "c", label: drop + " — drop the whole connection", act: kill(true)},
	})
}

// processAction handles keys on the Processes tab before the grid does.
func (m Model) processAction(a string) (Model, tea.Cmd, bool) {
	switch a {
	case "delete_row", "menu":
		return m.killMenu(), nil, true
	case "refresh":
		if m.sess != nil && !m.pl.loading {
			cmd := m.loadProcesses()
			return m, cmd, true
		}
		return m, nil, true
	}
	return m, nil, false
}

func (m Model) processTitleSuffix() string {
	s := fmt.Sprintf(" ─ %d threads", len(m.pl.g.rows))
	if !m.pl.at.IsZero() {
		s += m.st.Muted.Render(fmt.Sprintf(" · refreshed %s · every %ds", m.pl.at.Format("15:04:05"), int(processInterval.Seconds())))
	}
	return s
}

func (m Model) processHints() []keymap.Action {
	return []keymap.Action{"delete_row", "record", "refresh", "back"}
}
