package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var systemDBs = map[string]bool{"information_schema": true, "performance_schema": true, "mysql": true, "sys": true}

// Databases lists databases (schemas, on Postgres) the user can browse.
func (s *Session) Databases(ctx context.Context) ([]string, error) {
	if s.isPG() {
		return s.pgSchemas(ctx)
	}
	if s.isSQLite() {
		return s.sqliteSchemas(ctx)
	}
	rows, err := s.query(ctx, "SHOW DATABASES")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		if !systemDBs[strings.ToLower(n)] {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

type Table struct {
	Name       string
	Kind       string // "table" | "view"
	ApproxRows int64
}

func (s *Session) Tables(ctx context.Context, db string) ([]Table, error) {
	if s.isPG() {
		return s.pgTables(ctx, db)
	}
	if s.isSQLite() {
		return s.sqliteTables(ctx, db)
	}
	rows, err := s.query(ctx, `SELECT TABLE_NAME, TABLE_TYPE, COALESCE(TABLE_ROWS, 0)
		FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? ORDER BY TABLE_NAME`, db)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Table
	for rows.Next() {
		var t Table
		var typ string
		if err := rows.Scan(&t.Name, &typ, &t.ApproxRows); err != nil {
			return nil, err
		}
		t.Kind = "table"
		if typ == "VIEW" {
			t.Kind = "view"
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

type Column struct {
	Name, Type string
	Nullable   bool
	PK         bool
	// Rowid: SQLite's rowid, standing in as the key of a table without a
	// primary key (not a real column; SELECT * leaves it out).
	Rowid bool
}

func (s *Session) Columns(ctx context.Context, db, table string) ([]Column, error) {
	if s.isPG() {
		return s.pgColumns(ctx, db, table)
	}
	if s.isSQLite() {
		return s.sqliteColumns(ctx, db, table)
	}
	pk := map[string]int{}
	pkRows, err := s.query(ctx, `SELECT COLUMN_NAME, ORDINAL_POSITION FROM information_schema.KEY_COLUMN_USAGE
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? AND CONSTRAINT_NAME = 'PRIMARY'`, db, table)
	if err != nil {
		return nil, err
	}
	for pkRows.Next() {
		var n string
		var pos int
		if err := pkRows.Scan(&n, &pos); err != nil {
			pkRows.Close()
			return nil, err
		}
		pk[n] = pos
	}
	pkRows.Close()

	rows, err := s.query(ctx, `SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY ORDINAL_POSITION`, db, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Column
	for rows.Next() {
		var c Column
		var nullable string
		if err := rows.Scan(&c.Name, &c.Type, &nullable); err != nil {
			return nil, err
		}
		c.Nullable = nullable == "YES"
		_, c.PK = pk[c.Name]
		out = append(out, c)
	}
	return out, rows.Err()
}

// ResultColumns is Columns for a query result's table. On Postgres an
// unqualified name the editor resolved could be a temporary table hiding
// this one; that's checked on the editor's own connection.
func (s *Session) ResultColumns(ctx context.Context, db, table string, qualified bool) ([]Column, error) {
	if (s.isPG() || s.isSQLite()) && !qualified {
		c, _, release, err := s.conn(ctx, true)
		if err != nil {
			return nil, err
		}
		var temp bool
		q := `SELECT EXISTS (SELECT 1 FROM pg_class WHERE relnamespace = pg_my_temp_schema() AND relname = $1)`
		if s.isSQLite() {
			q = `SELECT EXISTS (SELECT 1 FROM temp.sqlite_schema WHERE name = ? COLLATE NOCASE AND type IN ('table', 'view'))`
		}
		err = c.QueryRowContext(ctx, q, table).Scan(&temp)
		release(err)
		if err != nil {
			return nil, err
		}
		if temp {
			return nil, fmt.Errorf("a temporary table %s hides %s.%s — qualify the name", table, db, table)
		}
	}
	return s.Columns(ctx, db, table)
}

// SchemaColumns returns column names per table for a whole database, for
// editor completion.
func (s *Session) SchemaColumns(ctx context.Context, db string) (map[string][]string, error) {
	if s.isPG() {
		return s.pgSchemaColumns(ctx, db)
	}
	if s.isSQLite() {
		return s.sqliteSchemaColumns(ctx, db)
	}
	rows, err := s.query(ctx, `SELECT TABLE_NAME, COLUMN_NAME FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = ? ORDER BY TABLE_NAME, ORDINAL_POSITION`, db)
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

// PrimaryKey returns PK column names in key order.
func PrimaryKey(cols []Column) []string {
	var out []string
	for _, c := range cols {
		if c.PK {
			out = append(out, c.Name)
		}
	}
	return out
}

var binaryTypes = map[string]bool{"BLOB": true, "TINYBLOB": true, "MEDIUMBLOB": true, "LONGBLOB": true,
	"BINARY": true, "VARBINARY": true, "BIT": true, "GEOMETRY": true}

func (s *Session) scanAll(rows *sql.Rows) ([]string, [][]Value, error) {
	names, vals, _, err := s.scanLimited(rows, -1)
	return names, vals, err
}

// errStop ends a scan early without an error.
var errStop = errors.New("stop")

// scanLimited reads at most limit rows (limit < 0 = all) and reports whether
// more were available.
func (s *Session) scanLimited(rows *sql.Rows, limit int) ([]string, [][]Value, bool, error) {
	var out [][]Value
	more := false
	names, err := s.scanEach(rows, func(row []Value) error {
		if limit >= 0 && len(out) == limit {
			more = true
			return errStop
		}
		out = append(out, row)
		return nil
	})
	if err != nil {
		return nil, nil, false, err
	}
	return names, out, more, nil
}

// scanEach calls fn for every row, in the engine's text form. fn may return
// errStop to end early.
func (s *Session) scanEach(rows *sql.Rows, fn func(row []Value) error) ([]string, error) {
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, err
	}
	typ := make([]string, len(types))
	for i, t := range types {
		typ[i] = strings.ToUpper(t.DatabaseTypeName())
	}
	pg := s.isPG()
	raw := make([]sql.RawBytes, len(names)) // MySQL: the driver's text
	vals := make([]any, len(names))         // Postgres: pgx's typed values
	dest := make([]any, len(names))
	for i := range dest {
		if pg {
			dest[i] = &vals[i]
		} else {
			dest[i] = &raw[i]
		}
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row := make([]Value, len(names))
		for i := range row {
			switch {
			case pg && vals[i] == nil, !pg && raw[i] == nil:
				row[i] = Value{Null: true}
			case pg:
				b, bin := pgText(vals[i], typ[i])
				row[i] = Value{Raw: b, Binary: bin}
			default:
				row[i] = Value{Raw: append([]byte(nil), raw[i]...), Binary: binaryTypes[typ[i]]}
			}
		}
		if err := fn(row); err != nil {
			if errors.Is(err, errStop) {
				return names, nil
			}
			return nil, err
		}
	}
	return names, rows.Err()
}
