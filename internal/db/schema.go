package db

import (
	"context"
	"database/sql"
	"strings"
)

var systemDBs = map[string]bool{"information_schema": true, "performance_schema": true, "mysql": true, "sys": true}

// Databases lists databases (schemas, on Postgres) the user can browse.
func (s *Session) Databases(ctx context.Context) ([]string, error) {
	if s.isPG() {
		return s.pgSchemas(ctx)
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
}

func (s *Session) Columns(ctx context.Context, db, table string) ([]Column, error) {
	if s.isPG() {
		return s.pgColumns(ctx, db, table)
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

// SchemaColumns returns column names per table for a whole database, for
// editor completion.
func (s *Session) SchemaColumns(ctx context.Context, db string) (map[string][]string, error) {
	if s.isPG() {
		return s.pgSchemaColumns(ctx, db)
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

// scanLimited reads at most limit rows (limit < 0 = all) and reports whether
// more were available.
func (s *Session) scanLimited(rows *sql.Rows, limit int) ([]string, [][]Value, bool, error) {
	if s.isPG() {
		return scanPG(rows, limit)
	}
	names, err := rows.Columns()
	if err != nil {
		return nil, nil, false, err
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, nil, false, err
	}
	bin := make([]bool, len(types))
	for i, t := range types {
		bin[i] = binaryTypes[strings.ToUpper(t.DatabaseTypeName())]
	}
	raw := make([]sql.RawBytes, len(names))
	dest := make([]any, len(names))
	for i := range raw {
		dest[i] = &raw[i]
	}
	var out [][]Value
	for rows.Next() {
		if limit >= 0 && len(out) == limit {
			return names, out, true, nil
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, nil, false, err
		}
		row := make([]Value, len(raw))
		for i, r := range raw {
			if r == nil {
				row[i] = Value{Null: true}
			} else {
				row[i] = Value{Raw: append([]byte(nil), r...), Binary: bin[i]}
			}
		}
		out = append(out, row)
	}
	return names, out, false, rows.Err()
}

// scanPG is scanLimited for pgx, which hands back typed values.
func scanPG(rows *sql.Rows, limit int) ([]string, [][]Value, bool, error) {
	names, err := rows.Columns()
	if err != nil {
		return nil, nil, false, err
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, nil, false, err
	}
	typ := make([]string, len(types))
	for i, t := range types {
		typ[i] = strings.ToUpper(t.DatabaseTypeName())
	}
	vals := make([]any, len(names))
	dest := make([]any, len(names))
	for i := range vals {
		dest[i] = &vals[i]
	}
	var out [][]Value
	for rows.Next() {
		if limit >= 0 && len(out) == limit {
			return names, out, true, nil
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, nil, false, err
		}
		row := make([]Value, len(vals))
		for i, v := range vals {
			if v == nil {
				row[i] = Value{Null: true}
				continue
			}
			raw, bin := pgText(v, typ[i])
			row[i] = Value{Raw: raw, Binary: bin}
		}
		out = append(out, row)
	}
	return names, out, false, rows.Err()
}
