package ui

import (
	"fmt"
	"github.com/mattlibera/omasql/internal/db"

	tea "charm.land/bubbletea/v2"

	"github.com/mattlibera/omasql/internal/keymap"
)

type readOnlyMsg struct {
	from Session // the session it replaces
	sess Session
	ro   bool
	err  error
}

// busy says what background work holds the current session ("" = none):
// switching connection or read-only would pull the session out from under it.
func (m Model) busy() string {
	switch {
	case m.committing:
		return "a commit is running (ctrl+c cancels it)"
	case m.switchingRO:
		return "switching read-only"
	case m.exCancel != nil:
		return "an export is running"
	case m.txBusy:
		return "the transaction is being committed or rolled back"
	}
	return ""
}

// toggleReadOnly is W: turning writes on asks first (typing the database
// name on production); turning read-only back on doesn't.
func (m Model) toggleReadOnly() (Model, tea.Cmd) {
	if m.sess == nil || m.active == nil {
		return m, nil
	}
	if m.q.running {
		return m.flashErr("a query is running"), nil
	}
	if why := m.busy(); why != "" {
		return m.flashErr(why), nil
	}
	if g := m.staged(); g != nil {
		n := g.pending()
		return m.flashErr(fmt.Sprintf("%d staged changes — commit (%s) or discard (%s) first",
			n, m.km.Key(keymap.Grid, "commit"), m.km.Key(keymap.Grid, "discard"))), nil
	}
	if m.tx.Open {
		return m.txGuard(func(m Model) (tea.Model, tea.Cmd) { return m.toggleReadOnly() })
	}
	if !m.active.IsReadOnly() {
		cmd := m.setReadOnly(true)
		return m, cmd
	}
	m.modal = modalConfirmWrites
	if m.writesTarget() != "" {
		m.input.SetValue("")
		m.input.Prompt = "> "
		m.input.EchoMode = 0
		return m, m.input.Focus()
	}
	return m, nil
}

// writesTarget is what must be typed to allow writes ("" = y/n).
func (m Model) writesTarget() string {
	if m.active == nil || m.active.Env != "production" {
		return ""
	}
	if m.database != "" {
		return m.database
	}
	if m.active.Database != "" {
		return m.active.Database
	}
	return m.active.ID
}

func (m Model) confirmWritesLines() []string {
	c := m.active
	if c == nil {
		return nil
	}
	lines := []string{fmt.Sprintf("Allow writes on %s (%s) until you disconnect or press %s again?",
		c.DisplayName(), c.Env, m.km.Key(keymap.Universal, "toggle_readonly"))}
	if t := m.writesTarget(); t != "" {
		lines = append(lines, "", "Type "+m.st.Error.Render(t)+" to confirm:", m.input.View())
	} else {
		lines = append(lines, "", "(y/n)")
	}
	return lines
}

func (m Model) confirmWritesKey(k tea.KeyPressMsg) (Model, tea.Cmd) {
	key := k.String()
	t := m.writesTarget()
	if t == "" {
		m.modal = modalNone
		if key == "y" {
			cmd := m.setReadOnly(false)
			return m, cmd
		}
		return m, nil
	}
	switch key {
	case "esc":
		m.modal = modalNone
		m.input.Blur()
	case "enter":
		m.modal = modalNone
		m.input.Blur()
		if m.input.Value() == t {
			cmd := m.setReadOnly(false)
			return m, cmd
		}
		return m.flashErr("not changed: confirmation did not match " + t), nil
	default:
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(k)
		return m, cmd
	}
	return m, nil
}

func (m *Model) setReadOnly(ro bool) tea.Cmd {
	be, s := m.be, m.sess
	m.switchingRO = true
	return func() tea.Msg {
		ctx, cancel := ctxT()
		defer cancel()
		n, err := be.SetReadOnly(ctx, s, ro)
		return readOnlyMsg{from: s, sess: n, ro: ro, err: err}
	}
}

func (m Model) onReadOnly(msg readOnlyMsg) (Model, tea.Cmd) {
	m.switchingRO = false
	if msg.err != nil {
		return m.showError(fmt.Errorf("switching read-only: %w", msg.err)), nil
	}
	if m.sess == nil || m.active == nil || msg.from != m.sess {
		// The connection changed meanwhile: this successor belongs to the
		// old one, whose transport is already closed.
		msg.sess.Close()
		return m, nil
	}
	if m.tx.Open || m.sess.Tx().Open {
		msg.sess.Release()
		return m.flashErr("read-only not switched: a transaction was opened meanwhile — commit or roll it back first"), nil
	}
	old := m.sess
	m.sess = msg.sess
	old.Release()
	m.tx = db.TxState{}
	m.sess.SetManualCommit(m.manual)
	c := *m.active
	ro := msg.ro
	c.ReadOnly = &ro
	m.active = &c
	m.roOverride = !m.roOverride
	if ro {
		m.flash = m.st.Ok.Render("read-only again")
	} else {
		m.flash = m.st.Error.Render("writes allowed on " + c.DisplayName() + " for this session")
	}
	return m, nil
}
