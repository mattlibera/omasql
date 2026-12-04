package db

import (
	"regexp"
	"strings"
)

// ResultSource is the table a query result comes from, when the statement
// is simple enough that each result column can be traced to a table column
// for certain: SELECT <items> FROM <one table> [alias] [WHERE …].
type ResultSource struct {
	Schema, Table string // Schema "" = the selected database/schema
	alias         string
	aliasQuoted   bool
	tableQuoted   bool
	items         []selItem
}

type selItem struct {
	star       bool
	qual       string
	qualQuoted bool
	col        string
	colQuoted  bool
	expr       bool // anything that isn't a bare column or a star: read-only
}

type tok struct {
	kind byte // 'w' word, 'q' quoted identifier, 's' literal, 'p' punctuation
	text string
}

func (t tok) is(word string) bool { return t.kind == 'w' && strings.EqualFold(t.text, word) }
func (t tok) ident() bool         { return t.kind == 'w' || t.kind == 'q' }

// tokens splits a statement for source parsing; ok is false for things
// this parser doesn't follow (MySQL executable comments).
func tokens(d Dialect, s string) ([]tok, bool) {
	lite := d == SQLite
	pg := d == Postgres || lite // "…" identifiers, -- comments anywhere, no #
	var out []tok
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
		case c == '-' && strings.HasPrefix(s[i:], "--") && (pg || i+2 >= len(s) || s[i+2] <= ' '), c == '#' && !pg:
			// MySQL needs whitespace after "--" (1--1 is 1 - -1).
			if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
				i += j
			} else {
				i = len(s)
			}
		case c == '/' && strings.HasPrefix(s[i:], "/*"):
			if !pg && (strings.HasPrefix(s[i:], "/*!") || strings.HasPrefix(s[i:], "/*M!")) {
				return nil, false
			}
			// Postgres comments nest; MySQL's and SQLite's don't.
			depth, j := 1, i+2
			for j < len(s) && depth > 0 {
				switch {
				case d == Postgres && strings.HasPrefix(s[j:], "/*"):
					depth++
					j += 2
				case strings.HasPrefix(s[j:], "*/"):
					depth--
					j += 2
				default:
					j++
				}
			}
			i = j - 1
		case c == '[' && lite:
			j := strings.IndexByte(s[i:], ']')
			if j < 0 {
				return nil, false
			}
			out = append(out, tok{'q', s[i+1 : i+j]})
			i += j
		case c == '`' && (!pg || lite), c == '"' && pg:
			j := skipQuoted(s, i, c, false)
			out = append(out, tok{'q', strings.ReplaceAll(s[i+1:min(j, len(s))], string([]byte{c, c}), string(c))})
			i = j
		case c == '\'' || c == '"':
			j := skipQuoted(s, i, c, !pg)
			// Whether a backslash escapes depends on server settings
			// (NO_BACKSLASH_ESCAPES, E'' strings): don't guess.
			if strings.ContainsRune(s[i:min(j+1, len(s))], '\\') {
				return nil, false
			}
			out = append(out, tok{'s', s[i:min(j+1, len(s))]})
			i = j
		case c == '$' && d == Postgres:
			if tag, ok := dollarTag(s, i); ok {
				end := strings.Index(s[i+len(tag):], tag)
				if end < 0 {
					i = len(s)
				} else {
					i += len(tag) + end + len(tag) - 1
				}
				out = append(out, tok{'s', tag})
				continue
			}
			out = append(out, tok{'p', "$"})
		case isIdentByte(c):
			j := i
			for j < len(s) && isIdentByte(s[j]) {
				j++
			}
			out = append(out, tok{'w', s[i:j]})
			i = j - 1
		default:
			out = append(out, tok{'p', string(c)})
		}
	}
	return out, true
}

const notSingleTable = "only single-table SELECTs can be edited"

// ParseSource finds the table a SELECT reads, or says why its result can't
// be edited.
func ParseSource(d Dialect, stmt string) (ResultSource, string) {
	ts, ok := tokens(d, stmt)
	if !ok {
		return ResultSource{}, notSingleTable
	}
	for len(ts) > 0 && ts[len(ts)-1].text == ";" && ts[len(ts)-1].kind == 'p' {
		ts = ts[:len(ts)-1]
	}
	if len(ts) == 0 || !ts[0].is("SELECT") {
		return ResultSource{}, notSingleTable
	}
	// Backstop: a set operation anywhere, even where the tokenizer saw a
	// comment or a string, refuses.
	if setOp.MatchString(stmt) {
		return ResultSource{}, "results of a UNION can't be edited"
	}
	// Depth-0 checks over the whole statement.
	depth := 0
	from := -1
	for i, t := range ts {
		if t.kind == 'p' {
			switch t.text {
			case "(":
				depth++
			case ")":
				depth--
			case ";":
				return ResultSource{}, notSingleTable
			}
			continue
		}
		if depth != 0 || t.kind != 'w' {
			continue
		}
		switch strings.ToUpper(t.text) {
		case "FROM":
			if from < 0 {
				from = i
			}
		case "UNION", "INTERSECT", "EXCEPT":
			return ResultSource{}, "results of a UNION can't be edited"
		case "GROUP", "HAVING":
			return ResultSource{}, "grouped results can't be edited"
		case "INTO", "WINDOW":
			return ResultSource{}, notSingleTable
		}
	}
	if from < 0 {
		return ResultSource{}, "this result doesn't come from a table"
	}
	list := ts[1:from]
	if len(list) > 0 && list[0].is("ALL") {
		list = list[1:]
	}
	if len(list) > 0 && list[0].kind == 'w' {
		switch strings.ToUpper(list[0].text) {
		case "DISTINCT", "DISTINCTROW":
			return ResultSource{}, "DISTINCT results can't be edited"
		case "HIGH_PRIORITY", "STRAIGHT_JOIN", "SQL_SMALL_RESULT", "SQL_BIG_RESULT", "SQL_BUFFER_RESULT",
			"SQL_NO_CACHE", "SQL_CACHE", "SQL_CALC_FOUND_ROWS":
			return ResultSource{}, notSingleTable
		}
	}
	var src ResultSource
	// Select items, split on depth-0 commas.
	depth = 0
	var cur []tok
	flush := func() {
		src.items = append(src.items, parseItem(d, cur))
		cur = nil
	}
	for _, t := range list {
		if t.kind == 'p' && t.text == "(" {
			depth++
		}
		if t.kind == 'p' && t.text == ")" {
			depth--
		}
		if depth == 0 && t.kind == 'p' && t.text == "," {
			flush()
			continue
		}
		cur = append(cur, t)
	}
	flush()

	rest := ts[from+1:]
	if len(rest) == 0 || !rest[0].ident() || rest[0].is("ONLY") || rest[0].is("LATERAL") {
		if len(rest) > 0 && rest[0].kind == 'p' && rest[0].text == "(" {
			return ResultSource{}, "results of a subquery can't be edited"
		}
		return ResultSource{}, notSingleTable
	}
	src.Table, src.tableQuoted = fold(d, rest[0]), rest[0].kind == 'q'
	rest = rest[1:]
	if len(rest) >= 2 && rest[0].kind == 'p' && rest[0].text == "." && rest[1].ident() {
		src.Schema = src.Table
		src.Table, src.tableQuoted = fold(d, rest[1]), rest[1].kind == 'q'
		rest = rest[2:]
	}
	clause := map[string]bool{"WHERE": true, "ORDER": true, "LIMIT": true, "OFFSET": true, "FETCH": true, "FOR": true}
	join := map[string]bool{"JOIN": true, "LEFT": true, "RIGHT": true, "INNER": true, "CROSS": true, "NATURAL": true,
		"FULL": true, "STRAIGHT_JOIN": true, "OUTER": true}
	if len(rest) > 0 && rest[0].is("AS") {
		rest = rest[1:]
		if len(rest) == 0 || !rest[0].ident() {
			return ResultSource{}, notSingleTable
		}
	}
	if len(rest) > 0 && rest[0].ident() && !(rest[0].kind == 'w' && (clause[strings.ToUpper(rest[0].text)] || join[strings.ToUpper(rest[0].text)])) {
		src.alias, src.aliasQuoted = fold(d, rest[0]), rest[0].kind == 'q'
		rest = rest[1:]
	}
	if len(rest) == 0 {
		return src, ""
	}
	switch {
	case rest[0].kind == 'p' && rest[0].text == ",":
		return ResultSource{}, "results of joins can't be edited"
	case rest[0].kind == 'w' && join[strings.ToUpper(rest[0].text)]:
		return ResultSource{}, "results of joins can't be edited"
	case rest[0].kind == 'w' && clause[strings.ToUpper(rest[0].text)]:
		// FOR only as a locking clause (not MariaDB's FOR SYSTEM_TIME).
		for i, t := range rest {
			if t.is("FOR") && (i+1 >= len(rest) || !(rest[i+1].is("UPDATE") || rest[i+1].is("SHARE") || rest[i+1].is("NO") || rest[i+1].is("KEY"))) {
				return ResultSource{}, notSingleTable
			}
		}
		return src, ""
	}
	return ResultSource{}, notSingleTable
}

var setOp = regexp.MustCompile(`(?i)\b(UNION|INTERSECT|EXCEPT)\b`)

// niladic reports a bare word that's a function or literal, not a column.
func niladic(d Dialect, w string) bool {
	switch strings.ToUpper(w) {
	case "CURRENT_DATE", "CURRENT_TIME", "CURRENT_TIMESTAMP", "LOCALTIME", "LOCALTIMESTAMP", "TRUE", "FALSE", "NULL", "CURRENT_USER":
		return true
	case "USER", "SESSION_USER", "CURRENT_ROLE", "CURRENT_SCHEMA", "CURRENT_CATALOG", "SYSTEM_USER":
		return d == Postgres
	}
	return false
}

// fold applies Postgres's lower-casing of unquoted identifiers.
func fold(d Dialect, t tok) string {
	// SQLite identifiers are case-insensitive quoted or not: compared with
	// EqualFold, never folded.
	if d == Postgres && t.kind == 'w' {
		return strings.ToLower(t.text)
	}
	return t.text
}

func parseItem(d Dialect, ts []tok) selItem {
	isP := func(t tok, s string) bool { return t.kind == 'p' && t.text == s }
	var it selItem
	switch {
	case len(ts) == 1 && isP(ts[0], "*"):
		return selItem{star: true}
	case len(ts) == 3 && ts[0].ident() && isP(ts[1], ".") && isP(ts[2], "*"):
		return selItem{star: true, qual: fold(d, ts[0]), qualQuoted: ts[0].kind == 'q'}
	case len(ts) >= 1 && ts[0].ident() && !(len(ts) > 1 && isP(ts[1], "(")):
		if len(ts) >= 3 && isP(ts[1], ".") && ts[2].ident() {
			it.qual, it.qualQuoted = fold(d, ts[0]), ts[0].kind == 'q'
			ts = ts[2:]
		}
		if it.qual == "" && ts[0].kind == 'w' && niladic(d, ts[0].text) {
			return selItem{expr: true} // current_date, user (Postgres), …
		}
		it.col, it.colQuoted = fold(d, ts[0]), ts[0].kind == 'q'
		ts = ts[1:]
	default:
		return selItem{expr: true}
	}
	// An alias keeps the column only when it names the same column.
	if len(ts) > 0 && ts[0].is("AS") {
		ts = ts[1:]
	}
	switch {
	case len(ts) == 0:
		return it
	case len(ts) == 1 && ts[0].ident() && identEq(d, fold(d, ts[0]), it.col):
		return it
	}
	return selItem{expr: true}
}

// identEq compares identifiers already folded: MySQL column names are
// case-insensitive, Postgres's are exact once folded.
func identEq(d Dialect, a, b string) bool {
	if d == SQLite {
		return strings.EqualFold(a, b)
	}
	if d == Postgres {
		return a == b
	}
	return strings.EqualFold(a, b)
}

func (s ResultSource) self(d Dialect, qual string) bool {
	if s.alias != "" {
		return identEq(d, qual, s.alias)
	}
	return identEq(d, qual, s.Table)
}

// Map traces each result column to its table column (-1: read-only). The
// expansion of the select list must line up with the result exactly and
// include the whole primary key, or nothing is editable.
func (s ResultSource) Map(d Dialect, table []Column, result []string) ([]int, string) {
	if len(PrimaryKey(table)) == 0 {
		return nil, s.Table + " has no primary key, so rows can't be identified safely"
	}
	var out []int
	used := map[int]bool{}
	add := func(ti int) {
		if used[ti] {
			ti = -1
		} else {
			used[ti] = true
		}
		out = append(out, ti)
	}
	for _, it := range s.items {
		if (it.star || !it.expr) && it.qual != "" && !s.self(d, it.qual) {
			return nil, notSingleTable
		}
		switch {
		case it.expr:
			out = append(out, -1)
		case it.star:
			for ti, c := range table {
				if !c.Rowid { // * leaves SQLite's rowid out
					add(ti)
				}
			}
		default:
			found := -1
			for ti, c := range table {
				if identEq(d, c.Name, it.col) {
					found = ti
					break
				}
			}
			if found < 0 {
				return nil, "can't match the result's columns to " + s.Table
			}
			add(found)
		}
	}
	if len(out) != len(result) {
		return nil, "can't match the result's columns to " + s.Table
	}
	for i, ti := range out {
		if ti >= 0 && !identEq(d, result[i], table[ti].Name) {
			return nil, "can't match the result's columns to " + s.Table
		}
	}
	for ti, c := range table {
		if c.PK && !used[ti] {
			return nil, "the result doesn't include " + s.Table + "'s primary key"
		}
	}
	return out, ""
}
