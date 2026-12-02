package db

import (
	"fmt"
	"strings"
)

// Dialect is the SQL flavour a session speaks. The UI never builds SQL
// without one.
type Dialect interface {
	Name() string // "mysql" or "postgres"
	QuoteIdent(name string) string
	// QuoteLiteral renders a value as a literal, for display and for SQL the
	// user sees and can edit (filters, copy as INSERT).
	QuoteLiteral(v Value) string
	// Placeholder is the n-th (1-based) bind parameter.
	Placeholder(n int) string
	// LimitOne is appended to single-row UPDATE/DELETE ("" when unsupported).
	LimitOne() string
	// Qualify names a table inside its container: the database for MySQL,
	// the schema for Postgres.
	Qualify(container, table string) string
}

// MySQL is the MySQL/MariaDB dialect.
var MySQL Dialect = mysqlDialect{}

type mysqlDialect struct{}

func (mysqlDialect) Name() string                  { return "mysql" }
func (mysqlDialect) QuoteIdent(name string) string { return QuoteIdent(name) }
func (mysqlDialect) QuoteLiteral(v Value) string   { return QuoteLiteral(v) }
func (mysqlDialect) Placeholder(int) string        { return "?" }
func (mysqlDialect) LimitOne() string              { return " LIMIT 1" }
func (d mysqlDialect) Qualify(container, table string) string {
	return d.QuoteIdent(container) + "." + d.QuoteIdent(table)
}

// QuoteIdent backtick-quotes a MySQL identifier.
func QuoteIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

// QuoteLiteral renders a MySQL literal.
func QuoteLiteral(v Value) string {
	switch {
	case v.Default:
		return "DEFAULT"
	case v.Null:
		return "NULL"
	case v.Binary:
		return fmt.Sprintf("X'%x'", v.Raw) // 0x alone (empty) is not a literal
	}
	r := strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\r", `\r`, "\x00", `\0`)
	return "'" + r.Replace(string(v.Raw)) + "'"
}

// DialectOf returns i's dialect, MySQL when unset.
func (i Info) DialectOf() Dialect {
	if i.Dialect == nil {
		return MySQL
	}
	return i.Dialect
}
