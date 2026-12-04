package db

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver" // also registers "sqlite3"

	"github.com/mattlibera/omasql/internal/config"
)

// SQLite is the SQLite dialect. omasql's "database" level maps to the
// attached schemas (in practice "main").
var SQLite Dialect = sqliteDialect{}

type sqliteDialect struct{}

func (sqliteDialect) Name() string { return "sqlite" }
func (sqliteDialect) QuoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
func (sqliteDialect) QuoteLiteral(v Value) string {
	switch {
	case v.Default:
		return "DEFAULT"
	case v.Null:
		return "NULL"
	case v.Binary:
		return "X'" + hex.EncodeToString(v.Raw) + "'"
	case v.Kind == 'f' && string(v.Raw) == "+Inf":
		return "9e999" // SQLite's spelling of infinity
	case v.Kind == 'f' && string(v.Raw) == "-Inf":
		return "-9e999"
	case v.Kind == 'f' && string(v.Raw) == "NaN":
		return "NULL" // SQLite stores NaN as NULL
	case v.Kind == 'i' || v.Kind == 'f':
		return string(v.Raw)
	}
	return "'" + strings.ReplaceAll(string(v.Raw), "'", "''") + "'"
}
func (sqliteDialect) Placeholder(int) string { return "?" }
func (sqliteDialect) LimitOne() string       { return "" } // UPDATE … LIMIT isn't in default builds
func (d sqliteDialect) Qualify(schema, table string) string {
	return d.QuoteIdent(schema) + "." + d.QuoteIdent(table)
}

func (s *Session) isSQLite() bool { return s.info.DialectOf() == SQLite }

func sqliteDSN(path string, ro bool) string {
	u := url.URL{Scheme: "file", OmitHost: true, Path: path}
	q := url.Values{}
	// mode=rw never creates a missing file; ro is enforced by SQLite.
	q.Set("mode", "rw")
	if ro {
		q.Set("mode", "ro")
	}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	u.RawQuery = q.Encode()
	return u.String()
}

func openSQLiteDB(ctx context.Context, path string, ro bool) (*sql.DB, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("can't open %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s isn't a file", path)
	}
	db, err := driver.Open(sqliteDSN(path, ro), func(c *sqlite3.Conn) error {
		if ro {
			// ATTACH could open the same file (or a new one) writable.
			c.Limit(sqlite3.LIMIT_ATTACHED, 0)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	// Reading the schema makes a file that isn't a database fail now.
	if _, err := db.ExecContext(ctx, "SELECT count(*) FROM sqlite_schema"); err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return db, nil
}

func openSQLite(ctx context.Context, c config.Connection, t Target) (*Session, error) {
	ro := c.IsReadOnly()
	db, err := openSQLiteDB(ctx, c.Path, ro)
	if err != nil {
		return nil, err
	}
	s := &Session{db: db, target: t, log: &cmdLog{},
		info:   Info{Dialect: SQLite, ReadOnly: ro, Target: t.Describe(c)},
		reopen: func(ctx context.Context, ro bool) (*sql.DB, error) { return openSQLiteDB(ctx, c.Path, ro) }}
	var v string
	if err := db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&v); err != nil {
		s.Close()
		return nil, err
	}
	s.info.ServerVersion = "SQLite " + v
	return s, nil
}

// rawConn is the driver's statement-level connection behind c.
type rawConn interface{ Raw() *sqlite3.Conn }

// sqliteQuery runs one statement on c through the driver's statement API,
// so values keep their storage class and exact bytes (database/sql would
// turn DATETIME columns into times). ctx interrupts it. Rows go to row
// (columns first to cols) until row returns errStop.
func sqliteQuery(ctx context.Context, c *sql.Conn, q string, args []any,
	cols func([]string) error, row func([]Value) error) (res Result, err error) {
	err = c.Raw(func(dc any) error {
		rc, ok := dc.(rawConn)
		if !ok {
			return errors.New("not a SQLite connection")
		}
		conn := rc.Raw()
		old := conn.SetInterrupt(ctx)
		defer conn.SetInterrupt(old)
		before := conn.TotalChanges()
		stmt, tail, err := conn.Prepare(q)
		if err != nil {
			return err
		}
		if stmt == nil {
			return nil // only comments
		}
		defer stmt.Close()
		if rest := strings.TrimLeft(tail, "; \t\r\n"); rest != "" && !onlyComments(rest) {
			return ErrMultipleStatements
		}
		for i, a := range args {
			if err := bindSQLite(stmt, i+1, a); err != nil {
				return err
			}
		}
		n := stmt.ColumnCount()
		if n > 0 {
			res.HasRows = true
			names := make([]string, n)
			for i := range names {
				names[i] = stmt.ColumnName(i)
			}
			res.Columns = names
			if cols != nil {
				if err := cols(names); err != nil {
					return err
				}
			}
		}
		for stmt.Step() {
			if n == 0 {
				continue
			}
			vals := make([]Value, n)
			for i := range vals {
				vals[i] = sqliteValue(stmt, i)
			}
			if err := row(vals); err != nil {
				if errors.Is(err, errStop) {
					res.Truncated = true
					return nil
				}
				return err
			}
		}
		if err := stmt.Err(); err != nil {
			return err
		}
		if conn.TotalChanges() != before {
			res.Affected = conn.Changes()
			res.LastInsertID = conn.LastInsertRowID()
		}
		return nil
	})
	if err != nil && ctx.Err() != nil {
		return res, ErrCancelled
	}
	return res, err
}

func bindSQLite(st *sqlite3.Stmt, i int, a any) error {
	switch v := a.(type) {
	case nil:
		return st.BindNull(i)
	case string:
		return st.BindText(i, v)
	case []byte:
		return st.BindBlob(i, v)
	case int64:
		return st.BindInt64(i, v)
	case int:
		return st.BindInt64(i, int64(v))
	case float64:
		return st.BindFloat(i, v)
	case bool:
		return st.BindBool(i, v)
	}
	return st.BindText(i, fmt.Sprint(a))
}

func sqliteValue(st *sqlite3.Stmt, i int) Value {
	switch st.ColumnType(i) {
	case sqlite3.NULL:
		return Value{Null: true}
	case sqlite3.INTEGER:
		return Value{Raw: strconv.AppendInt(nil, st.ColumnInt64(i), 10), Kind: 'i'}
	case sqlite3.FLOAT:
		return Value{Raw: []byte(sqliteFloat(st.ColumnFloat(i))), Kind: 'f'}
	case sqlite3.BLOB:
		return Value{Raw: append([]byte{}, st.ColumnRawBlob(i)...), Binary: true}
	}
	return Value{Raw: append([]byte{}, st.ColumnRawText(i)...)}
}

// sqliteFloat is the shortest form that reads back as the same float, with
// ".0" on whole numbers so they still look like reals.
func sqliteFloat(f float64) string {
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eEnN") {
		s += ".0"
	}
	return s
}

// sqliteRun is run() for SQLite on the statement's connection c.
func (s *Session) sqliteRun(ctx context.Context, c *sql.Conn, stmt string, sink RowSink) (Result, error) {
	var rows [][]Value
	cols := func([]string) error { return nil }
	row := func(r []Value) error {
		if len(rows) == MaxResultRows {
			return errStop
		}
		rows = append(rows, r)
		return nil
	}
	if sink != nil {
		cols, row = sink.Columns, sink.Row
	}
	res, err := sqliteQuery(ctx, c, stmt, nil, cols, row)
	res.Rows = rows
	return res, err
}

// sqliteFetch runs a row query on a pooled connection.
func (s *Session) sqliteFetch(ctx context.Context, q string, args []any) ([][]Value, error) {
	start := time.Now()
	c, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	var out [][]Value
	_, err = sqliteQuery(ctx, c, q, args, nil, func(r []Value) error { out = append(out, r); return nil })
	s.log.add(withArgs(q, args), time.Since(start), err)
	return out, err
}

// autocommit reports SQLite's own transaction flag on the editor's
// connection (true: no transaction open).
func (s *Session) autocommit() bool {
	if s.pinned == nil {
		return true
	}
	return sqliteAutocommit(s.pinned)
}

func sqliteAutocommit(c *sql.Conn) bool {
	ac := true
	c.Raw(func(dc any) error {
		if rc, ok := dc.(rawConn); ok {
			ac = rc.Raw().GetAutocommit()
		}
		return nil
	})
	return ac
}

// ---- schema ----

func (s *Session) sqliteSchemas(ctx context.Context) ([]string, error) {
	return s.strings(ctx, `SELECT name FROM pragma_database_list WHERE name <> 'temp' ORDER BY seq`)
}

func (s *Session) sqliteTables(ctx context.Context, schema string) ([]Table, error) {
	rows, err := s.query(ctx, `SELECT name, type FROM `+SQLite.QuoteIdent(schema)+`.sqlite_schema
		WHERE type IN ('table', 'view') AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Table
	for rows.Next() {
		var t Table
		if err := rows.Scan(&t.Name, &t.Kind); err != nil {
			return nil, err
		}
		t.ApproxRows = -1 // SQLite keeps no estimate
		out = append(out, t)
	}
	return out, rows.Err()
}

// sqliteColumns lists a table's columns. A rowid table without a primary
// key gets a leading rowid column as its key (named _rowid_ or oid when a
// real column takes the name).
func (s *Session) sqliteColumns(ctx context.Context, schema, table string) ([]Column, error) {
	var kind string
	err := s.db.QueryRowContext(ctx, `SELECT type FROM `+SQLite.QuoteIdent(schema)+`.sqlite_schema
		WHERE name = ? COLLATE NOCASE AND type IN ('table', 'view')`, table).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.query(ctx, `SELECT name, type, "notnull", pk FROM pragma_table_xinfo(?, ?) WHERE hidden IN (0, 2, 3) ORDER BY cid`, table, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Column
	taken := map[string]bool{}
	pk := false
	for rows.Next() {
		var c Column
		var notnull, key int
		if err := rows.Scan(&c.Name, &c.Type, &notnull, &key); err != nil {
			return nil, err
		}
		// Key columns are treated as NOT NULL (SQLite reports INTEGER
		// PRIMARY KEY as nullable: NULL there means "assign a rowid").
		c.Nullable, c.PK = notnull == 0 && key == 0, key > 0
		pk = pk || c.PK
		taken[strings.ToLower(c.Name)] = true
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !pk && kind == "table" {
		for _, alias := range []string{"rowid", "_rowid_", "oid"} {
			if !taken[alias] {
				out = append([]Column{{Name: alias, Type: "INTEGER", PK: true, Rowid: true}}, out...)
				break
			}
		}
	}
	return out, nil
}

func (s *Session) sqliteSchemaColumns(ctx context.Context, schema string) (map[string][]string, error) {
	rows, err := s.query(ctx, `SELECT m.name, p.name FROM `+SQLite.QuoteIdent(schema)+`.sqlite_schema m
		JOIN pragma_table_info(m.name, ?) p
		WHERE m.type IN ('table', 'view') ORDER BY m.name, p.cid`, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var t, c string
		if err := rows.Scan(&t, &c); err != nil {
			return nil, err
		}
		out[t] = append(out[t], c)
	}
	return out, rows.Err()
}
