package db

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// QuoteIdent backtick-quotes a MySQL identifier.
func QuoteIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

type Value struct {
	Null    bool
	Raw     []byte
	Binary  bool
	Default bool // only for staged edits: use the column default
}

func (v Value) arg() any {
	if v.Null {
		return nil
	}
	if v.Binary {
		return v.Raw
	}
	return string(v.Raw)
}

type PageRequest struct {
	DB, Table string
	Columns   []Column
	Limit     int
	After     []Value // keyset: rows after these PK values
	Before    []Value // keyset: rows before these PK values
	Last      bool    // keyset: the final page
	Offset    int     // only used when the table has no primary key
}

// descending reports whether the query walks the key backwards.
func (r PageRequest) descending() bool { return r.Before != nil || r.Last }

type Page struct {
	Rows [][]Value
	// HasMore: for forward requests, more rows follow; for Before/Last
	// requests, more rows precede.
	HasMore bool
	Took    time.Duration
	Keyset  bool
}

func BuildPageQuery(r PageRequest) (string, []any) {
	cols := make([]string, len(r.Columns))
	for i, c := range r.Columns {
		cols[i] = QuoteIdent(c.Name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "SELECT %s FROM %s.%s", strings.Join(cols, ", "), QuoteIdent(r.DB), QuoteIdent(r.Table))

	pk := PrimaryKey(r.Columns)
	if len(pk) == 0 {
		fmt.Fprintf(&b, " LIMIT %d OFFSET %d", r.Limit+1, r.Offset)
		return b.String(), nil
	}
	qpk := make([]string, len(pk))
	for i, p := range pk {
		qpk[i] = QuoteIdent(p)
	}
	var args []any
	cursor, op := r.After, ">"
	if r.Before != nil {
		cursor, op = r.Before, "<"
	}
	if cursor != nil && !r.Last {
		ph := strings.TrimSuffix(strings.Repeat("?, ", len(pk)), ", ")
		fmt.Fprintf(&b, " WHERE (%s) %s (%s)", strings.Join(qpk, ", "), op, ph)
		for _, v := range cursor {
			args = append(args, v.arg())
		}
	}
	order := qpk
	if r.descending() {
		order = make([]string, len(qpk))
		for i, p := range qpk {
			order[i] = p + " DESC"
		}
	}
	fmt.Fprintf(&b, " ORDER BY %s LIMIT %d", strings.Join(order, ", "), r.Limit+1)
	return b.String(), args
}

// PKValues extracts the primary-key values of a row (for keyset cursors).
func PKValues(cols []Column, row []Value) []Value {
	var out []Value
	for i, c := range cols {
		if c.PK {
			out = append(out, row[i])
		}
	}
	return out
}

func (s *Session) FetchPage(ctx context.Context, r PageRequest) (Page, error) {
	q, args := BuildPageQuery(r)
	start := time.Now()
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	_, vals, err := scanAll(rows)
	if err != nil {
		return Page{}, err
	}
	p := Page{Took: time.Since(start), Keyset: len(PrimaryKey(r.Columns)) > 0}
	if len(vals) > r.Limit {
		p.HasMore = true
		vals = vals[:r.Limit]
	}
	if p.Keyset && r.descending() {
		for i, j := 0, len(vals)-1; i < j; i, j = i+1, j-1 {
			vals[i], vals[j] = vals[j], vals[i]
		}
	}
	p.Rows = vals
	return p, nil
}
