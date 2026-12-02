package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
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
	where := func(pk []Value) (string, string, []any) {
		var parts, disp []string
		var args []any
		for i, ci := range pkIdx {
			parts = append(parts, d.QuoteIdent(cols[ci].Name)+" = "+ph())
			disp = append(disp, d.QuoteIdent(cols[ci].Name)+" = "+d.QuoteLiteral(pk[i]))
			args = append(args, pk[i].arg())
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
				w, wd, args := where(ch.PK)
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
				w, wd, wargs := where(ch.PK)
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
					if !ok || v.Default {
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
