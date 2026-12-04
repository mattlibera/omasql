package ui

import (
	"context"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/keymap"
)

// ---- the editor's transaction (manual commit) ----

type txTickMsg struct{}

type txAliveMsg struct {
	sess Session
	tx   db.TxState
}

type txDoneMsg struct {
	sess       Session
	commit     bool
	n          int
	rolledBack bool
	err        error
	tx         db.TxState
}

// txAliveEvery is how many one-second ticks pass between liveness checks.
const txAliveEvery = 15

// txTick re-renders the badge's age; tests replace it.
var txTick = func() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return txTickMsg{} })
}

// applyTx takes a fresh transaction state from the session.
func (m Model) applyTx(st db.TxState) (Model, tea.Cmd) {
	if st.Seq < m.tx.Seq {
		return m, nil // taken before a change already shown (e.g. a liveness check racing a commit)
	}
	m.tx = st
	if st.Lost != "" {
		m = m.flashErr(st.Lost)
	}
	if st.Open && !m.txTicking {
		m.txTicking, m.txTicks = true, 0
		return m, txTick()
	}
	return m, nil
}

func (m Model) onTxTick() (Model, tea.Cmd) {
	if !m.tx.Open || m.sess == nil {
		m.txTicking = false
		return m, nil
	}
	m.txTicks++
	cmds := []tea.Cmd{txTick()}
	if m.txTicks%txAliveEvery == 0 {
		sess := m.sess
		cmds = append(cmds, func() tea.Msg {
			ctx, cancel := ctxT()
			defer cancel()
			sess.TxAlive(ctx) // an error (e.g. the pool is down too) proves nothing; check again later
			return txAliveMsg{sess: sess, tx: sess.Tx()}
		})
	}
	return m, tea.Batch(cmds...)
}

func (m Model) onTxAlive(msg txAliveMsg) (Model, tea.Cmd) {
	if msg.sess != m.sess {
		return m, nil
	}
	return m.applyTx(msg.tx)
}

// txBadge is the header's transaction badge, or "".
func (m Model) txBadge() string {
	if !m.tx.Open {
		return ""
	}
	if m.tx.Failed {
		return m.st.Badge("red", "TX failed — roll back ("+m.km.Key(keymap.Grid, "discard")+")")
	}
	age := time.Duration(0)
	if !m.tx.Since.IsZero() {
		age = time.Since(m.tx.Since)
	}
	s := int(age.Seconds())
	return m.st.Badge("yellow", fmt.Sprintf("TX %d writes · %d:%02d", len(m.tx.Writes), s/60, s%60))
}

func (m Model) toggleManualCommit() (Model, tea.Cmd) {
	if m.sess == nil {
		return m, nil
	}
	m.manual = !m.manual
	m.sess.SetManualCommit(m.manual)
	switch {
	case m.manual:
		m.flash = m.st.Ok.Render("manual commit on: writes in the editor wait for commit (" +
			m.km.Key(keymap.Grid, "commit") + ") or roll back (" + m.km.Key(keymap.Grid, "discard") + ")")
	case m.tx.Open:
		m.flash = m.st.Muted.Render("manual commit off — the open transaction stays until you commit or roll it back")
	default:
		m.flash = m.st.Muted.Render("manual commit off")
	}
	return m, nil
}

// txAction is c / D in the Query tab's results.
func (m Model) txAction(a string) (Model, tea.Cmd) {
	if !m.tx.Open {
		return m.flashMuted("no open transaction"), nil
	}
	if m.q.running {
		return m.flashErr("a query is running"), nil
	}
	if why := m.busy(); why != "" {
		return m.flashErr(why), nil
	}
	if a == "discard" {
		m.modal = modalTxRollback
		return m, nil
	}
	m.modal, m.modalScroll = modalTxCommit, 0
	if m.confirmTarget() != "" {
		m.input.SetValue("")
		m.input.Prompt = "> "
		m.input.EchoMode = 0
		return m, m.input.Focus()
	}
	return m, nil
}

func (m Model) flashMuted(s string) Model {
	m.flash = m.st.Muted.Render(s)
	return m
}

func (m Model) txCommitLines() []string {
	var lines []string
	if m.tx.Failed {
		lines = append(lines, m.st.Error.Render("⚠ this transaction failed — committing rolls it back"), "")
	}
	for _, w := range m.tx.Writes {
		lines = append(lines, oneLine(w.SQL)+m.st.Muted.Render(fmt.Sprintf("  · %d rows", w.Affected)))
	}
	if len(m.tx.Writes) == 0 {
		lines = append(lines, m.st.Muted.Render("no writes recorded"))
	}
	lines = append(lines, "")
	if t := m.confirmTarget(); t != "" {
		lines = append(lines, "Type "+m.st.FooterKey.Render(t)+" to commit on "+m.active.DisplayName()+":", m.input.View())
	} else {
		lines = append(lines, m.st.FooterKey.Render("y")+" commit · any other key cancels")
	}
	return lines
}

func (m Model) txCommitKey(k tea.KeyPressMsg) (Model, tea.Cmd) {
	key := k.String()
	t := m.confirmTarget()
	if t == "" {
		switch key {
		case "y", "enter", "c":
			m.modal = modalNone
			return m.txFinish(true)
		case "j", "down":
			m.modalScroll++
		case "k", "up":
			m.modalScroll = max(0, m.modalScroll-1)
		default:
			m.modal, m.txAfter = modalNone, nil
		}
		return m, nil
	}
	switch key {
	case "esc":
		m.modal, m.txAfter = modalNone, nil
		m.input.Blur()
	case "enter":
		m.modal = modalNone
		m.input.Blur()
		if m.input.Value() != t {
			m.txAfter = nil
			return m.flashErr("not committed: confirmation did not match " + t), nil
		}
		return m.txFinish(true)
	default:
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(k)
		return m, cmd
	}
	return m, nil
}

func (m Model) txRollbackKey(key string) (Model, tea.Cmd) {
	m.modal = modalNone
	if key == "y" {
		return m.txFinish(false)
	}
	m.txAfter = nil
	return m, nil
}

// txFinish commits or rolls back on the session.
func (m Model) txFinish(commit bool) (Model, tea.Cmd) {
	sess, n := m.sess, len(m.tx.Writes)
	m.txBusy = true
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		msg := txDoneMsg{sess: sess, commit: commit, n: n}
		if commit {
			msg.rolledBack, msg.err = sess.Commit(ctx)
		} else {
			msg.err = sess.Rollback(ctx)
		}
		msg.tx = sess.Tx()
		return msg
	}
}

func (m Model) onTxDone(msg txDoneMsg) (tea.Model, tea.Cmd) {
	if msg.sess != m.sess {
		return m, nil
	}
	m.txBusy = false
	after := m.txAfter
	m.txAfter = nil
	m, cmd := m.applyTx(msg.tx)
	if msg.err == nil && m.q.joined {
		// Result edits ended with the transaction: show what's there now.
		m.q.joined = false
		if !msg.commit && !m.q.running && m.q.current() != nil && m.q.current().HasRows {
			cmd = tea.Batch(cmd, m.refreshResult(m.q.resIdx))
		}
	}
	switch {
	case msg.err != nil:
		return m.showError(msg.err), cmd
	case msg.rolledBack:
		m = m.flashErr("the transaction had failed — COMMIT rolled it back")
	case msg.commit:
		m.flash = m.st.Ok.Render(fmt.Sprintf("committed %d writes", msg.n))
	default:
		m.flash = m.st.Muted.Render(fmt.Sprintf("rolled back %d writes", msg.n))
	}
	// Carry on (quit, switch connection, W) only after a commit or rollback
	// that worked: after an error the user must see what happened first.
	if after != nil && !m.tx.Open && msg.err == nil && !msg.rolledBack {
		mm, cmd2 := after(m)
		return mm, tea.Batch(cmd, cmd2)
	}
	return m, cmd
}

// txGuard asks what to do with the open transaction before after runs
// (quit, switching connection, W): commit, roll back or cancel.
func (m Model) txGuard(after func(Model) (tea.Model, tea.Cmd)) (Model, tea.Cmd) {
	if m.q.running {
		// A rollback could land between the statements of a running batch.
		return m.flashErr("a query is running in the open transaction — wait for it or cancel it (ctrl+c) first"), nil
	}
	if why := m.busy(); why != "" {
		return m.flashErr(why), nil
	}
	m.txAfter = after
	m.modal = modalTxGuard
	return m, nil
}

func (m Model) txGuardLines() []string {
	return []string{
		fmt.Sprintf("The editor has an open transaction (%d writes).", len(m.tx.Writes)),
		"",
		m.st.FooterKey.Render("c") + " review & commit · " + m.st.FooterKey.Render("r") + " roll back · " + m.st.FooterKey.Render("esc") + " cancel",
	}
}

func (m Model) txGuardKey(key string) (Model, tea.Cmd) {
	m.modal = modalNone
	after := m.txAfter
	if (key == "c" || key == "r") && !m.tx.Open && after != nil {
		// Closed meanwhile (the liveness check): nothing left to decide.
		m.txAfter = nil
		mm, cmd := after(m)
		return mm.(Model), cmd
	}
	switch key {
	case "c":
		mm, cmd := m.txAction("commit")
		if mm.modal != modalTxCommit {
			mm.txAfter = nil // refused: don't let it fire on a later commit
		}
		return mm, cmd
	case "r":
		return m.txFinish(false)
	}
	m.txAfter = nil
	return m, nil
}

// runGuard checks statements about to run in the editor against the
// transaction: refuse is set for a Postgres statement that can't run inside
// one; reasons and typed are the confirmation needed. Inside a transaction
// a destructive statement can still be rolled back, so y/n is enough; the
// typed name is for what can't be undone.
func (m Model) runGuard(stmts []string) (refuse string, reasons []string, typed bool) {
	d := m.dialect()
	commitsAt, noTxAt := db.TxPlan(d, stmts, m.tx.Open, m.manual)
	if noTxAt >= 0 {
		return fmt.Sprintf("can't run inside a transaction — commit (%s) or roll back (%s) first",
			m.km.Key(keymap.Grid, "commit"), m.km.Key(keymap.Grid, "discard")), nil, false
	}
	open := m.tx.Open
	for i, s := range stmts {
		eff := db.Effect(d, s)
		if k, why := db.Classify(s); k == db.KindDestructive {
			reasons = append(reasons, why)
			if !((open || m.manual) && eff == db.EffWrite) {
				typed = true
			}
		}
		if i == commitsAt {
			if i == 0 && m.tx.Open {
				reasons = append(reasons, fmt.Sprintf("this commits your open transaction (%d writes) first", len(m.tx.Writes)))
			} else {
				reasons = append(reasons, "this commits the transaction opened earlier in this run")
			}
		}
		switch eff {
		case db.EffBegin:
			open = true
		case db.EffEnd, db.EffImplicitCommit:
			open = false
		case db.EffWrite:
			open = open || m.manual
		}
	}
	return "", reasons, typed
}
