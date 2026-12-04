package db

import (
	"slices"
	"strings"
	"unicode"
)

// Stmt is one statement in a buffer, with byte offsets into the source.
type Stmt struct {
	Text       string
	Start, End int
}

// SplitStatements splits MySQL on semicolons outside quotes and comments.
// Empty statements are dropped.
func SplitStatements(src string) []Stmt { return Split(MySQL, src) }

// Split splits src into statements using d's quoting rules: MySQL has
// backticks, # comments and backslash escapes; Postgres has $tag$ dollar
// quoting and backslashes only in E” strings.
func Split(d Dialect, src string) []Stmt {
	pg := d == Postgres
	lite := d == SQLite
	var out []Stmt
	start := 0
	emit := func(end int) {
		if t := strings.TrimSpace(src[start:end]); t != "" && !onlyComments(t) {
			out = append(out, Stmt{Text: t, Start: start, End: end})
		}
	}
	for i := 0; i < len(src); i++ {
		switch c := src[i]; {
		case c == '\'':
			escapes := !lite && (!pg || (i > 0 && (src[i-1] == 'E' || src[i-1] == 'e') && (i < 2 || !isIdentByte(src[i-2]))))
			i = skipQuoted(src, i, c, escapes)
		case c == '"':
			i = skipQuoted(src, i, c, !pg && !lite)
		case c == '`' && !pg:
			i = skipQuoted(src, i, c, false)
		case c == '[' && lite:
			if j := strings.IndexByte(src[i:], ']'); j >= 0 {
				i += j
			} else {
				i = len(src)
			}
		case c == '$' && pg:
			if tag, ok := dollarTag(src, i); ok {
				if j := strings.Index(src[i+len(tag):], tag); j >= 0 {
					i += len(tag) + j + len(tag) - 1
				} else {
					i = len(src)
				}
			}
		case (c == '#' && !pg && !lite) || (c == '-' && strings.HasPrefix(src[i:], "--") && (pg || lite || strings.HasPrefix(src[i:], "-- ") || strings.HasPrefix(src[i:], "--\n"))):
			if j := strings.IndexByte(src[i:], '\n'); j >= 0 {
				i += j
			} else {
				i = len(src)
			}
		case c == '/' && strings.HasPrefix(src[i:], "/*"):
			if j := strings.Index(src[i+2:], "*/"); j >= 0 {
				i += j + 3
			} else {
				i = len(src)
			}
		case c == ';':
			if lite && inTrigger(src[start:i]) {
				continue // CREATE TRIGGER … BEGIN …; …; END
			}
			emit(i)
			start = i + 1
		}
	}
	emit(len(src))
	return out
}

// inTrigger reports a SQLite CREATE TRIGGER whose body hasn't reached END.
func inTrigger(s string) bool {
	w := words(s)
	if len(w) < 2 || w[0] != "CREATE" {
		return false
	}
	trig := false
	for _, x := range w[1:min(len(w), 4)] {
		trig = trig || x == "TRIGGER"
	}
	if !trig {
		return false
	}
	// The body is BEGIN … END, and CASE … END can nest inside it.
	depth, started := 0, false
	for _, x := range w {
		switch x {
		case "BEGIN":
			depth++
			started = true
		case "CASE":
			depth++
		case "END":
			depth--
		}
	}
	return !started || depth > 0
}

func isIdentByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// dollarTag reads a Postgres dollar-quote opener ($$ or $tag$) at i.
func dollarTag(src string, i int) (string, bool) {
	if i > 0 && isIdentByte(src[i-1]) {
		return "", false // part of an identifier or a $1 parameter
	}
	j := i + 1
	for j < len(src) && src[j] != '$' {
		c := src[j]
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80 || (j > i+1 && c >= '0' && c <= '9')) {
			return "", false
		}
		j++
	}
	if j >= len(src) {
		return "", false
	}
	return src[i : j+1], true
}

func skipQuoted(src string, i int, q byte, escapes bool) int {
	for j := i + 1; j < len(src); j++ {
		switch src[j] {
		case '\\':
			if escapes {
				j++
			}
		case q:
			if j+1 < len(src) && src[j+1] == q { // doubled quote
				j++
				continue
			}
			return j
		}
	}
	return len(src)
}

func onlyComments(s string) bool {
	return stripLeadingComments(s) == ""
}

func stripLeadingComments(s string) string {
	for {
		s = strings.TrimLeftFunc(s, unicode.IsSpace)
		switch {
		case strings.HasPrefix(s, "#"), strings.HasPrefix(s, "--"):
			if j := strings.IndexByte(s, '\n'); j >= 0 {
				s = s[j+1:]
			} else {
				return ""
			}
		case strings.HasPrefix(s, "/*") && !strings.HasPrefix(s, "/*!"):
			if j := strings.Index(s, "*/"); j >= 0 {
				s = s[j+2:]
			} else {
				return ""
			}
		default:
			return s
		}
	}
}

// StatementAt returns the statement containing byte offset off. When off is
// between statements, the nearest preceding statement wins.
func StatementAt(src string, off int) (Stmt, bool) { return StatementAtFor(MySQL, src, off) }

// StatementAtFor is StatementAt with d's quoting rules.
func StatementAtFor(d Dialect, src string, off int) (Stmt, bool) {
	stmts := Split(d, src)
	if len(stmts) == 0 {
		return Stmt{}, false
	}
	best := stmts[0]
	for _, s := range stmts {
		if off >= s.Start {
			best = s
		}
		if off >= s.Start && off <= s.End {
			return s, true
		}
	}
	return best, true
}

type StmtKind int

const (
	KindRead StmtKind = iota
	KindWrite
	KindDestructive
)

// words returns upper-cased bare words outside quotes and comments, plus
// "(" and ")" tokens so callers can tell subqueries apart. MySQL's
// executable comments (/*! … */) are code, so their contents count.
func words(s string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, strings.ToUpper(cur.String()))
			cur.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			flush()
			i = skipQuoted(s, i, c, c != '`')
		case c == '#' || (c == '-' && strings.HasPrefix(s[i:], "--")):
			flush()
			if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
				i += j
			} else {
				i = len(s)
			}
		case strings.HasPrefix(s[i:], "/*!") || strings.HasPrefix(s[i:], "/*M!"):
			flush()
			i += strings.Index(s[i:], "!")
			for i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9' {
				i++ // version number
			}
		case c == '/' && strings.HasPrefix(s[i:], "/*"):
			flush()
			if j := strings.Index(s[i+2:], "*/"); j >= 0 {
				i += j + 3
			} else {
				i = len(s)
			}
		case c == '(' || c == ')':
			flush()
			out = append(out, string(c))
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9':
			cur.WriteByte(c)
		default:
			flush()
		}
	}
	flush()
	return out
}

// stmtStart are the words a (sub)statement can start with after EXPLAIN,
// ANALYZE or a WITH clause.
var stmtStart = map[string]bool{"SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": true, "REPLACE": true,
	"MERGE": true, "VALUES": true, "TABLE": true, "WITH": true}

// Classify reports whether a statement only reads, writes, or is destructive
// enough to need confirmation (with a reason).
func Classify(stmt string) (StmtKind, string) {
	return classifyWords(words(stmt))
}

func classifyWords(w []string) (StmtKind, string) {
	for len(w) > 0 && (w[0] == "(" || w[0] == ")") {
		w = w[1:]
	}
	if len(w) == 0 {
		return KindRead, ""
	}
	switch w[0] {
	case "SELECT", "SHOW", "DESCRIBE", "DESC", "USE", "HELP", "CHECKSUM", "TABLE", "VALUES":
		return worstDML(w, KindRead)
	case "EXPLAIN", "ANALYZE":
		// EXPLAIN ANALYZE (Postgres) and MariaDB's ANALYZE <stmt> execute
		// the statement; plain EXPLAIN only plans it.
		for i := 1; i < len(w); i++ {
			if w[0] == "ANALYZE" && i == 1 && (w[i] == "TABLE" || w[i] == "VERBOSE") {
				break // MySQL ANALYZE TABLE / Postgres ANALYZE VERBOSE t
			}
			if stmtStart[w[i]] {
				if w[0] == "ANALYZE" || slices.Contains(w[1:i], "ANALYZE") {
					return classifyWords(w[i:])
				}
				return KindRead, ""
			}
		}
		if w[0] == "EXPLAIN" {
			return KindRead, ""
		}
		return KindWrite, "" // ANALYZE TABLE
	case "WITH":
		// The main statement follows the CTEs at depth 0; data-modifying
		// CTEs (Postgres) are judged by worstDML.
		depth := 0
		for i := 1; i < len(w); i++ {
			switch w[i] {
			case "(":
				depth++
			case ")":
				depth--
			default:
				if depth == 0 && stmtStart[w[i]] && w[i] != "WITH" && w[i] != "TABLE" {
					k, why := classifyWords(w[i:])
					if k2, why2 := worstDML(w, KindRead); k2 > k {
						return k2, why2
					}
					return k, why
				}
			}
		}
		return worstDML(w, KindRead)
	case "UPDATE", "DELETE":
		return dml(w)
	case "DROP":
		return KindDestructive, "DROP permanently removes " + strings.ToLower(strings.Join(w[1:min(len(w), 2)], " "))
	case "TRUNCATE":
		return KindDestructive, "TRUNCATE removes every row"
	case "ALTER":
		return KindDestructive, "ALTER changes the schema"
	case "CREATE":
		if len(w) > 3 && w[1] == "OR" && w[2] == "REPLACE" && w[3] == "TABLE" {
			return KindDestructive, "CREATE OR REPLACE TABLE drops the existing table"
		}
	}
	return worstDML(w, KindWrite)
}

// dml classifies an UPDATE/DELETE starting at w[0]: destructive unless a
// WHERE appears at its own nesting level (not just inside a subquery).
func dml(w []string) (StmtKind, string) {
	depth := 0
	for _, x := range w[1:] {
		switch x {
		case "(":
			depth++
		case ")":
			if depth--; depth < 0 {
				break
			}
		case "WHERE":
			if depth == 0 {
				return worstDML(w[1:], KindWrite)
			}
		}
		if depth < 0 {
			break
		}
	}
	if w[0] == "UPDATE" {
		return KindDestructive, "UPDATE without WHERE affects every row"
	}
	return KindDestructive, "DELETE without WHERE removes every row"
}

// worstDML raises base to at least a write when w contains a nested
// INSERT/UPDATE/DELETE/MERGE (Postgres data-modifying CTEs, subqueries),
// and to destructive when a nested UPDATE/DELETE has no WHERE of its own.
func worstDML(w []string, base StmtKind) (StmtKind, string) {
	kind, why := base, ""
	for i := 1; i < len(w); i++ {
		if w[i-1] != "(" {
			continue
		}
		switch w[i] {
		case "INSERT", "MERGE":
			if kind < KindWrite {
				kind = KindWrite
			}
		case "UPDATE", "DELETE":
			// Only up to the closing parenthesis of this subquery.
			depth, end := 0, len(w)
			for j := i; j < len(w); j++ {
				if w[j] == "(" {
					depth++
				} else if w[j] == ")" {
					if depth == 0 {
						end = j
						break
					}
					depth--
				}
			}
			if k, r := dml(w[i:end]); k > kind {
				kind, why = k, r
			}
		}
	}
	return kind, why
}

func indexOf(xs []string, s string) int {
	for i, x := range xs {
		if x == s {
			return i
		}
	}
	return 0
}

// returnsRows guesses whether to use Query rather than Exec.
func returnsRows(stmt string) bool {
	w := words(stmt)
	for len(w) > 0 && w[0] == "(" {
		w = w[1:]
	}
	if len(w) == 0 {
		return false
	}
	if slices.Contains(w, "RETURNING") {
		return true // INSERT/UPDATE/DELETE … RETURNING
	}
	switch w[0] {
	case "SELECT", "SHOW", "DESCRIBE", "DESC", "EXPLAIN", "WITH", "CALL", "TABLE", "VALUES", "HELP", "CHECKSUM", "CHECK", "ANALYZE", "OPTIMIZE", "REPAIR":
		return true
	}
	return false
}
