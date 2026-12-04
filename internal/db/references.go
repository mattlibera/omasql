package db

import (
	"context"
	"fmt"
	"strings"
)

// Reference is a foreign key in another table (or this one) that points
// at a table: Columns are the referencing table's, RefColumns the
// referenced table's, in key order.
type Reference struct {
	Name          string
	Schema, Table string
	Columns       []string
	RefColumns    []string
}

// ReferencedBy lists the foreign keys that reference database.table,
// sorted by schema, table and constraint name.
func (s *Session) ReferencedBy(ctx context.Context, database, table string) ([]Reference, error) {
	if s.isPG() {
		return s.pgReferencedBy(ctx, database, table)
	}
	if s.isSQLite() {
		return s.sqliteReferencedBy(ctx, database, table)
	}
	rows, err := s.query(ctx, `SELECT CONSTRAINT_NAME, TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, REFERENCED_COLUMN_NAME
		FROM information_schema.KEY_COLUMN_USAGE
		WHERE REFERENCED_TABLE_SCHEMA = ? AND REFERENCED_TABLE_NAME = ?
		ORDER BY TABLE_SCHEMA, TABLE_NAME, CONSTRAINT_NAME, ORDINAL_POSITION`, database, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Reference
	for rows.Next() {
		var name, schema, tbl, col, refCol string
		if err := rows.Scan(&name, &schema, &tbl, &col, &refCol); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].Name != name || out[n-1].Schema != schema || out[n-1].Table != tbl {
			out = append(out, Reference{Name: name, Schema: schema, Table: tbl})
		}
		r := &out[len(out)-1]
		r.Columns = append(r.Columns, col)
		r.RefColumns = append(r.RefColumns, refCol)
	}
	return out, rows.Err()
}

func (s *Session) pgReferencedBy(ctx context.Context, schema, table string) ([]Reference, error) {
	rows, err := s.query(ctx, `SELECT con.conname, n.nspname, c.relname,
			(SELECT string_agg(a.attname, E'\n' ORDER BY k.i) FROM unnest(con.conkey) WITH ORDINALITY k(n, i)
			 JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.n),
			(SELECT string_agg(a.attname, E'\n' ORDER BY k.i) FROM unnest(con.confkey) WITH ORDINALITY k(n, i)
			 JOIN pg_attribute a ON a.attrelid = con.confrelid AND a.attnum = k.n)
		FROM pg_constraint con
		JOIN pg_class c ON c.oid = con.conrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE con.contype = 'f' AND con.confrelid = (
			SELECT rc.oid FROM pg_class rc JOIN pg_namespace rn ON rn.oid = rc.relnamespace
			WHERE rn.nspname = $1 AND rc.relname = $2)
		ORDER BY n.nspname, c.relname, con.conname`, schema, table)
	if err != nil {
		return nil, fmt.Errorf("%s.%s: %w", schema, table, err)
	}
	defer rows.Close()
	var out []Reference
	for rows.Next() {
		var r Reference
		var cols, refCols string
		if err := rows.Scan(&r.Name, &r.Schema, &r.Table, &cols, &refCols); err != nil {
			return nil, err
		}
		r.Columns, r.RefColumns = strings.Split(cols, "\n"), strings.Split(refCols, "\n")
		out = append(out, r)
	}
	return out, rows.Err()
}
