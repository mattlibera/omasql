package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Value struct {
	Null    bool
	Raw     []byte
	Binary  bool
	Default bool // only for staged edits: use the column default
	// Kind is SQLite's storage class for values read from SQLite: 'i'
	// integer, 'f' real, 0 otherwise. It makes the value go back as the
	// same type when matched (a column with no declared type compares
	// 1 and '1' as different).
	Kind byte
}

func (v Value) arg() any {
	if v.Null {
		return nil
	}
	if v.Binary {
		return v.Raw
	}
	switch v.Kind {
	case 'i':
		if n, err := strconv.ParseInt(string(v.Raw), 10, 64); err == nil {
			return n
		}
	case 'f':
		if f, err := strconv.ParseFloat(string(v.Raw), 64); err == nil {
			return f
		}
	}
	return string(v.Raw)
}

type PageRequest struct {
	DB, Table string
	Columns   []Column
	Limit     int
	// Where is a raw SQL condition from the filter bar ("" = none).
	Where string
	// Sort orders by this column (then the PK); "" = PK order.
	Sort string
	Desc bool

	After  []Value // keyset: rows after these key values
	Before []Value // keyset: rows before these key values
	Last   bool    // keyset: the final page
	Offset int     // used when keyset paging isn't possible
	// All drops the cursor and LIMIT: every matching row, in order (export).
	All bool
}

// backwards reports whether the query walks the key backwards.
func (r PageRequest) backwards() bool { return r.Before != nil || r.Last }

// KeyColumns returns the columns that order and page r, and whether keyset
// paging works for them. Keyset needs a primary key and, when sorting by
// another column, that column must be NOT NULL (NULLs break row-value
// comparison); otherwise paging falls back to OFFSET.
func KeyColumns(r PageRequest) (key []string, keyset bool) {
	key, keyset = keyColumns(r)
	if keyset {
		for _, c := range r.Columns {
			if slices.Contains(key, c.Name) && !cursorSafe(c.Type) {
				return key, false
			}
		}
	}
	return key, keyset
}

// cursorSafe reports whether a value read back as text compares in the
// same order as ORDER BY sorts the column. MySQL FLOAT reads back rounded
// ('0.1' is below the stored 0.1f) and ENUM/SET sort by declaration index
// but compare as strings, so keyset paging would repeat or skip rows.
func cursorSafe(typ string) bool {
	t := strings.ToLower(typ)
	for _, p := range []string{"float", "double", "real", "enum", "set("} {
		if strings.HasPrefix(t, p) {
			return false
		}
	}
	return true
}

func keyColumns(r PageRequest) (key []string, keyset bool) {
	pk := PrimaryKey(r.Columns)
	if r.Sort == "" {
		return pk, len(pk) > 0
	}
	key = []string{r.Sort}
	for _, p := range pk {
		if p != r.Sort {
			key = append(key, p)
		}
	}
	if len(pk) == 0 {
		return key, false
	}
	for _, c := range r.Columns {
		if c.Name == r.Sort {
			return key, !c.Nullable || c.PK
		}
	}
	return key, false
}

type Page struct {
	Rows [][]Value
	// HasMore: for forward requests, more rows follow; for Before/Last
	// requests, more rows precede.
	HasMore bool
	Took    time.Duration
	Keyset  bool
}

func BuildPageQuery(d Dialect, r PageRequest) (string, []any) {
	cols := make([]string, len(r.Columns))
	for i, c := range r.Columns {
		cols[i] = d.QuoteIdent(c.Name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "SELECT %s FROM %s", strings.Join(cols, ", "), d.Qualify(r.DB, r.Table))

	var conds []string
	var args []any
	if w := strings.TrimSpace(r.Where); w != "" {
		// Newlines end any trailing -- or # comment in the filter.
		conds = append(conds, "(\n"+w+"\n)")
	}
	key, keyset := KeyColumns(r)
	qkey := make([]string, len(key))
	for i, k := range key {
		qkey[i] = d.QuoteIdent(k)
	}
	desc := r.Desc
	if keyset {
		cursor, op := r.After, ">"
		if r.Before != nil {
			cursor, op = r.Before, "<"
		}
		if desc {
			op = map[string]string{">": "<", "<": ">"}[op]
		}
		if cursor != nil && !r.Last && !r.All {
			ph := make([]string, len(key))
			for i := range ph {
				ph[i] = d.Placeholder(i + 1)
			}
			conds = append(conds, fmt.Sprintf("(%s) %s (%s)", strings.Join(qkey, ", "), op, strings.Join(ph, ", ")))
			for _, v := range cursor {
				args = append(args, v.arg())
			}
		}
		if r.backwards() {
			desc = !desc
		}
	}
	if len(conds) > 0 {
		b.WriteString(" WHERE " + strings.Join(conds, " AND "))
	}
	if len(qkey) > 0 {
		order := make([]string, len(qkey))
		for i, k := range qkey {
			order[i] = k
			if desc {
				order[i] += " DESC"
			}
		}
		b.WriteString(" ORDER BY " + strings.Join(order, ", "))
	}
	switch {
	case r.All:
	case keyset:
		fmt.Fprintf(&b, " LIMIT %d", r.Limit+1)
	default:
		fmt.Fprintf(&b, " LIMIT %d OFFSET %d", r.Limit+1, r.Offset)
	}
	return b.String(), args
}

// PKValues extracts the primary-key values of a row (for edits).
func PKValues(cols []Column, row []Value) []Value {
	var out []Value
	for i, c := range cols {
		if c.PK {
			out = append(out, row[i])
		}
	}
	return out
}

// KeyValues extracts the keyset cursor for row under r's ordering.
func KeyValues(r PageRequest, row []Value) []Value {
	key, _ := KeyColumns(r)
	idx := map[string]int{}
	for i, c := range r.Columns {
		idx[c.Name] = i
	}
	out := make([]Value, len(key))
	for i, k := range key {
		out[i] = row[idx[k]]
	}
	return out
}

func (s *Session) FetchPage(ctx context.Context, r PageRequest) (Page, error) {
	q, args := BuildPageQuery(s.info.DialectOf(), r)
	if len(Split(s.info.DialectOf(), q)) > 1 {
		return Page{}, errors.New("the filter must be one condition (no ;)")
	}
	start := time.Now()
	var vals [][]Value
	if s.isSQLite() {
		var err error
		if vals, err = s.sqliteFetch(ctx, q, args); err != nil {
			return Page{}, err
		}
	} else {
		rows, err := s.query(ctx, q, args...)
		if err != nil {
			return Page{}, err
		}
		defer rows.Close()
		if _, vals, err = s.scanAll(rows); err != nil {
			return Page{}, err
		}
	}
	_, keyset := KeyColumns(r)
	p := Page{Took: time.Since(start), Keyset: keyset}
	if len(vals) > r.Limit {
		p.HasMore = true
		vals = vals[:r.Limit]
	}
	if p.Keyset && r.backwards() {
		for i, j := 0, len(vals)-1; i < j; i, j = i+1, j-1 {
			vals[i], vals[j] = vals[j], vals[i]
		}
	}
	p.Rows = vals
	return p, nil
}
