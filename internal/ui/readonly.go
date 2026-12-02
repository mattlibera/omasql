package ui

import (
	"fmt"

	tea "charm.land/bubbletea/v2"

	"omasql/internal/keymap"
)

type readOnlyMsg struct {
	sess Session
	ro   bool
	err  error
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
	if n := m.grid.pending(); n > 0 {
		return m.flashErr(fmt.Sprintf("%d staged changes — commit (%s) or discard (%s) first",
			n, m.km.Key(keymap.Grid, "commit"), m.km.Key(keymap.Grid, "discard"))), nil
	}
	if !m.active.IsReadOnly() {
		return m, m.setReadOnly(true)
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
			return m, m.setReadOnly(false)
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
			return m, m.setReadOnly(false)
		}
		return m.flashErr("not changed: confirmation did not match " + t), nil
	default:
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(k)
		return m, cmd
	}
	return m, nil
}

func (m Model) setReadOnly(ro bool) tea.Cmd {
	be, s := m.be, m.sess
	return func() tea.Msg {
		ctx, cancel := ctxT()
		defer cancel()
		n, err := be.SetReadOnly(ctx, s, ro)
		return readOnlyMsg{sess: n, ro: ro, err: err}
	}
}

func (m Model) onReadOnly(msg readOnlyMsg) (Model, tea.Cmd) {
	if msg.err != nil {
		return m.showError(fmt.Errorf("switching read-only: %w", msg.err)), nil
	}
	if m.sess == nil || m.active == nil {
		msg.sess.Close()
		return m, nil
	}
	old := m.sess
	m.sess = msg.sess
	old.Release()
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
