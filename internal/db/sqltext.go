package db

import (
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
			escapes := !pg || (i > 0 && (src[i-1] == 'E' || src[i-1] == 'e') && (i < 2 || !isIdentByte(src[i-2])))
			i = skipQuoted(src, i, c, escapes)
		case c == '"':
			i = skipQuoted(src, i, c, !pg)
		case c == '`' && !pg:
			i = skipQuoted(src, i, c, false)
		case c == '$' && pg:
			if tag, ok := dollarTag(src, i); ok {
				if j := strings.Index(src[i+len(tag):], tag); j >= 0 {
					i += len(tag) + j + len(tag) - 1
				} else {
					i = len(src)
				}
			}
		case (c == '#' && !pg) || (c == '-' && strings.HasPrefix(src[i:], "--") && (pg || strings.HasPrefix(src[i:], "-- ") || strings.HasPrefix(src[i:], "--\n"))):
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
			emit(i)
			start = i + 1
		}
	}
	emit(len(src))
	return out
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

// words returns upper-cased bare words outside quotes and comments.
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
		case c == '/' && strings.HasPrefix(s[i:], "/*"):
			flush()
			if j := strings.Index(s[i+2:], "*/"); j >= 0 {
				i += j + 3
			} else {
				i = len(s)
			}
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9':
			cur.WriteByte(c)
		default:
			flush()
		}
	}
	flush()
	return out
}

// Classify reports whether a statement only reads, writes, or is destructive
// enough to need confirmation (with a reason).
func Classify(stmt string) (StmtKind, string) {
	w := words(stmt)
	if len(w) == 0 {
		return KindRead, ""
	}
	has := func(k string) bool {
		for _, x := range w[1:] {
			if x == k {
				return true
			}
		}
		return false
	}
	switch w[0] {
	case "SELECT", "SHOW", "DESCRIBE", "DESC", "EXPLAIN", "USE", "HELP", "CHECKSUM", "TABLE", "VALUES":
		return KindRead, ""
	case "WITH":
		for _, k := range []string{"UPDATE", "DELETE"} {
			if has(k) {
				return Classify(strings.Join(w[indexOf(w, k):], " "))
			}
		}
		return KindRead, ""
	case "UPDATE":
		if !has("WHERE") {
			return KindDestructive, "UPDATE without WHERE affects every row"
		}
		return KindWrite, ""
	case "DELETE":
		if !has("WHERE") {
			return KindDestructive, "DELETE without WHERE removes every row"
		}
		return KindWrite, ""
	case "DROP":
		return KindDestructive, "DROP permanently removes " + strings.ToLower(strings.Join(w[1:min(len(w), 2)], " "))
	case "TRUNCATE":
		return KindDestructive, "TRUNCATE removes every row"
	case "ALTER":
		return KindDestructive, "ALTER changes the schema"
	}
	return KindWrite, ""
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
	if len(w) == 0 {
		return false
	}
	switch w[0] {
	case "SELECT", "SHOW", "DESCRIBE", "DESC", "EXPLAIN", "WITH", "CALL", "TABLE", "VALUES", "HELP", "CHECKSUM", "CHECK", "ANALYZE", "OPTIMIZE", "REPAIR":
		return true
	}
	return false
}
