package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

type ChangeKind int

const (
	ChangeDelete ChangeKind = iota
	ChangeUpdate
	ChangeInsert
)

// RowChange is one staged edit to a table.
type RowChange struct {
	Kind ChangeKind
	// PK holds the row's original primary-key values (update/delete).
	PK []Value
	// Set maps column index → new value (update), or holds every column's
	// value for an insert (Value.Default means "let the server decide").
	Set map[int]Value
	// Orig holds the row's loaded values by column index. When the key is
	// SQLite's rowid (which VACUUM may renumber) updates and deletes also
	// match these, so a renumbered row fails the one-row check instead of
	// changing another row.
	Orig map[int]Value
}

// Statement is one parameterised statement plus a human-readable rendering.
type Statement struct {
	SQL     string
	Args    []any
	Display string // with literals inlined, for review only
	Kind    ChangeKind
	Where   string // human description of the target row
}

// BuildChanges turns staged changes into statements: deletes, then updates,
// then inserts. Rows are matched by primary key only.
func BuildChanges(d Dialect, database, table string, cols []Column, changes []RowChange) ([]Statement, error) {
	pkIdx := []int{}
	for i, c := range cols {
		if c.PK {
			pkIdx = append(pkIdx, i)
		}
	}
	if len(pkIdx) == 0 {
		return nil, fmt.Errorf("%s has no primary key; rows can't be identified safely", table)
	}
	target := d.Qualify(database, table)
	n := 0 // placeholders used so far in the current statement
	ph := func() string { n++; return d.Placeholder(n) }
	rowid := false
	for _, ci := range pkIdx {
		rowid = rowid || cols[ci].Rowid
	}
	where := func(pk []Value, orig map[int]Value) (string, string, []any) {
		var parts, disp []string
		var args []any
		for i, ci := range pkIdx {
			parts = append(parts, d.QuoteIdent(cols[ci].Name)+" = "+ph())
			disp = append(disp, d.QuoteIdent(cols[ci].Name)+" = "+d.QuoteLiteral(pk[i]))
			args = append(args, pk[i].arg())
		}
		if rowid {
			for ci, c := range cols {
				v, ok := orig[ci]
				if !ok || c.Rowid {
					continue
				}
				parts = append(parts, d.QuoteIdent(c.Name)+" IS "+ph())
				disp = append(disp, d.QuoteIdent(c.Name)+" IS "+d.QuoteLiteral(v))
				args = append(args, v.arg())
			}
		}
		return strings.Join(parts, " AND "), strings.Join(disp, " AND "), args
	}
	var out []Statement
	for _, kind := range []ChangeKind{ChangeDelete, ChangeUpdate, ChangeInsert} {
		for _, ch := range changes {
			if ch.Kind != kind {
				continue
			}
			n = 0
			lim := d.LimitOne()
			switch kind {
			case ChangeDelete:
				w, wd, args := where(ch.PK, ch.Orig)
				out = append(out, Statement{
					SQL:     fmt.Sprintf("DELETE FROM %s WHERE %s%s", target, w, lim),
					Args:    args,
					Display: fmt.Sprintf("DELETE FROM %s WHERE %s%s;", target, wd, lim),
					Kind:    kind, Where: wd,
				})
			case ChangeUpdate:
				if len(ch.Set) == 0 {
					continue
				}
				var sets, disp []string
				var args []any
				for ci := range cols {
					v, ok := ch.Set[ci]
					if !ok {
						continue
					}
					if v.Default {
						sets = append(sets, d.QuoteIdent(cols[ci].Name)+" = DEFAULT")
					} else {
						sets = append(sets, d.QuoteIdent(cols[ci].Name)+" = "+ph())
						args = append(args, v.arg())
					}
					disp = append(disp, d.QuoteIdent(cols[ci].Name)+" = "+d.QuoteLiteral(v))
				}
				w, wd, wargs := where(ch.PK, ch.Orig)
				out = append(out, Statement{
					SQL:     fmt.Sprintf("UPDATE %s SET %s WHERE %s%s", target, strings.Join(sets, ", "), w, lim),
					Args:    append(args, wargs...),
					Display: fmt.Sprintf("UPDATE %s SET %s WHERE %s%s;", target, strings.Join(disp, ", "), wd, lim),
					Kind:    kind, Where: wd,
				})
			case ChangeInsert:
				var names, phs, disp []string
				var args []any
				for ci := range cols {
					v, ok := ch.Set[ci]
					if !ok || v.Default || (cols[ci].Rowid && (v.Null || len(v.Raw) == 0)) {
						continue
					}
					names = append(names, d.QuoteIdent(cols[ci].Name))
					phs = append(phs, ph())
					disp = append(disp, d.QuoteLiteral(v))
					args = append(args, v.arg())
				}
				st := Statement{
					SQL:     fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", target, strings.Join(names, ", "), strings.Join(phs, ", ")),
					Args:    args,
					Display: fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s);", target, strings.Join(names, ", "), strings.Join(disp, ", ")),
					Kind:    kind,
				}
				if len(names) == 0 { // every column left to its default
					st.SQL = "INSERT INTO " + target + " DEFAULT VALUES"
					if d == MySQL {
						st.SQL = "INSERT INTO " + target + " () VALUES ()"
					}
					st.Display = st.SQL + ";"
				}
				out = append(out, st)
			}
		}
	}
	return out, nil
}

// ApplyChanges runs statements in one transaction. Every UPDATE/DELETE must
// match exactly one row, otherwise everything is rolled back: the row was
// changed or removed by someone else since it was loaded.
func (s *Session) ApplyChanges(ctx context.Context, stmts []Statement) error {
	start := time.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	s.log.add("BEGIN", 0, nil)
	rollback := func(err error) error {
		tx.Rollback()
		s.log.add("ROLLBACK", 0, nil)
		return err
	}
	for _, st := range stmts {
		t0 := time.Now()
		var res sql.Result
		res, err = tx.ExecContext(ctx, st.SQL, st.Args...)
		s.log.add(st.Display, time.Since(t0), err)
		if err != nil {
			return rollback(fmt.Errorf("%s: %w", strings.TrimSuffix(st.Display, ";"), err))
		}
		if st.Kind != ChangeInsert {
			n, _ := res.RowsAffected()
			if n != 1 {
				return rollback(fmt.Errorf("no row matched %s — it was changed or deleted since it was loaded; nothing was saved", st.Where))
			}
		}
	}
	if err := tx.Commit(); err != nil {
		s.log.add("COMMIT", time.Since(start), err)
		return err
	}
	s.log.add("COMMIT", time.Since(start), nil)
	return nil
}

// ErrTxFailed: the editor's transaction has failed (Postgres) and accepts
// nothing until it is rolled back.
var ErrTxFailed = errors.New("the transaction has failed — roll it back first")

// ApplyInEditor runs result edits on the editor's connection, so they see
// what the editor's statements saw (temporary tables, session settings).
// join: inside the editor's transaction (BEGIN first when none is open),
// within a savepoint, counted as its writes; when any UPDATE/DELETE doesn't
// match exactly one row the batch is undone and whatever the transaction did
// before stays. !join: in a transaction of their own, committed at the end.
func (s *Session) ApplyInEditor(ctx context.Context, stmts []Statement, join bool) (err error) {
	c, id, release, err := s.conn(ctx, true)
	if err != nil {
		return err
	}
	defer func() { release(err) }()
	open, failed := s.txPeek()
	switch {
	case failed:
		return ErrTxFailed
	case open && !join:
		return errors.New("the editor has an open transaction")
	}
	bg := context.Background() // statements are cancelled through KILL, so the connection survives
	logged := func(q string) error {
		t0 := time.Now()
		_, err := c.ExecContext(bg, q)
		s.log.add(q, time.Since(t0), err)
		return err
	}
	// settle reads back what the server did to the transaction.
	settle := func(err error) error {
		if isBadConn(err) {
			s.txSet(false, false, lostClosed)
			return err
		}
		if s.isSQLite() {
			now := join && !sqliteAutocommit(c)
			lost := ""
			if join && open && !now && err != nil {
				// SQLite rolled back the whole transaction (an interrupted
				// write does), earlier writes included.
				lost = "SQLite rolled the transaction back after the error"
			}
			s.txSet(now, false, lost)
			return err
		}
		if s.isPG() {
			status, closed := pgTxStatus(c)
			switch {
			case closed:
				s.txSet(false, false, lostClosed)
				discard(s.pinned)
				s.pinned = nil
			case status == 'T':
				s.txSet(true, false, "")
			case status == 'E':
				s.txSet(true, true, "")
			default:
				s.txSet(false, false, "")
			}
		}
		return err
	}
	begun := false
	if !open {
		if err := logged("BEGIN"); err != nil {
			return settle(err)
		}
		begun = true
		if join {
			s.txSet(true, false, "")
		}
	}
	undo := func(cause error) error {
		if isBadConn(cause) {
			return settle(cause)
		}
		var me *mysql.MySQLError
		if errors.As(cause, &me) && me.Number == 1213 {
			if join {
				s.txRestart("deadlock — the server rolled the transaction back")
			}
			return cause
		}
		if begun {
			logged("ROLLBACK")
			if join {
				s.txSet(false, false, "")
			}
		} else {
			logged("ROLLBACK TO SAVEPOINT omasql_edit")
		}
		return settle(cause)
	}
	if !begun {
		if err := logged("SAVEPOINT omasql_edit"); err != nil {
			return settle(err)
		}
	}
	// Cancel a statement stuck on a lock when ctx ends: SQLite interrupts
	// in-process through ctx, servers get KILL / pg_cancel_backend.
	execCtx := bg
	if s.isSQLite() {
		execCtx = ctx
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		if s.isSQLite() {
			return
		}
		select {
		case <-done:
		case <-ctx.Done():
			kill := fmt.Sprintf("KILL QUERY %d", id)
			if s.isPG() {
				kill = fmt.Sprintf("SELECT pg_cancel_backend(%d)", id)
			}
			kctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s.db.ExecContext(kctx, kill)
			s.log.add(kill, 0, nil)
		}
	}()
	affected := make([]int64, len(stmts))
	for i, st := range stmts {
		t0 := time.Now()
		res, err := c.ExecContext(execCtx, st.SQL, st.Args...)
		s.log.add(st.Display, time.Since(t0), err)
		if err != nil {
			switch {
			case errors.Is(ctx.Err(), context.Canceled):
				err = ErrCancelled
			case ctx.Err() != nil:
				err = fmt.Errorf("timed out (waiting for a lock?): %w", err)
			}
			return undo(fmt.Errorf("%s: %w", strings.TrimSuffix(st.Display, ";"), err))
		}
		affected[i], _ = res.RowsAffected()
		if st.Kind != ChangeInsert && affected[i] != 1 {
			return undo(fmt.Errorf("no row matched %s — it was changed or deleted since it was loaded; nothing was saved", st.Where))
		}
	}
	switch {
	case !join:
		if err := logged("COMMIT"); err != nil {
			return settle(err)
		}
		return nil
	case !begun:
		if err := logged("RELEASE SAVEPOINT omasql_edit"); err != nil {
			return undo(err)
		}
	}
	for i, st := range stmts {
		s.txRecord(st.Display, affected[i])
	}
	return settle(nil)
}
