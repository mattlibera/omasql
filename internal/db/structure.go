package db

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

type ColumnInfo struct {
	Name, Type string
	Nullable   bool
	Key        string // PRI, UNI, MUL or ""
	Default    *string
	Extra      string
	Comment    string
}

type Index struct {
	Name    string
	Primary bool
	Unique  bool
	Type    string
	Columns []string
}

type ForeignKey struct {
	Name               string
	Columns            []string
	RefSchema          string // MySQL database / Postgres schema of RefTable
	RefTable           string
	RefColumns         []string
	OnUpdate, OnDelete string
}

type Trigger struct {
	Name, Timing, Event string
}

type Structure struct {
	Columns     []ColumnInfo
	Indexes     []Index
	ForeignKeys []ForeignKey
	Triggers    []Trigger
	CreateSQL   string
	IsView      bool
}

// Structure loads columns, indexes, foreign keys, triggers and the CREATE
// statement for a table or view.
func (s *Session) Structure(ctx context.Context, db, table string) (*Structure, error) {
	if s.isPG() {
		return s.pgStructure(ctx, db, table)
	}
	if s.isSQLite() {
		return s.sqliteStructure(ctx, db, table)
	}
	st := &Structure{}

	rows, err := s.query(ctx, `SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_KEY, COLUMN_DEFAULT, EXTRA, COLUMN_COMMENT
		FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY ORDINAL_POSITION`, db, table)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c ColumnInfo
		var nullable string
		var def sql.NullString
		if err := rows.Scan(&c.Name, &c.Type, &nullable, &c.Key, &def, &c.Extra, &c.Comment); err != nil {
			rows.Close()
			return nil, err
		}
		c.Nullable = nullable == "YES"
		if def.Valid {
			d := def.String
			c.Default = &d
		}
		st.Columns = append(st.Columns, c)
	}
	rows.Close()

	rows, err = s.query(ctx, `SELECT INDEX_NAME, NON_UNIQUE, COLUMN_NAME, INDEX_TYPE
		FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY INDEX_NAME = 'PRIMARY' DESC, INDEX_NAME, SEQ_IN_INDEX`, db, table)
	if err != nil {
		return nil, err
	}
	idx := map[string]*Index{}
	var order []string
	for rows.Next() {
		var name, col, typ string
		var nonUnique int
		if err := rows.Scan(&name, &nonUnique, &col, &typ); err != nil {
			rows.Close()
			return nil, err
		}
		in, ok := idx[name]
		if !ok {
			in = &Index{Name: name, Primary: name == "PRIMARY", Unique: nonUnique == 0, Type: typ}
			idx[name] = in
			order = append(order, name)
		}
		in.Columns = append(in.Columns, col)
	}
	rows.Close()
	for _, n := range order {
		st.Indexes = append(st.Indexes, *idx[n])
	}

	rows, err = s.query(ctx, `SELECT k.CONSTRAINT_NAME, k.COLUMN_NAME, k.REFERENCED_TABLE_SCHEMA, k.REFERENCED_TABLE_NAME, k.REFERENCED_COLUMN_NAME, r.UPDATE_RULE, r.DELETE_RULE
		FROM information_schema.KEY_COLUMN_USAGE k
		JOIN information_schema.REFERENTIAL_CONSTRAINTS r
		  ON r.CONSTRAINT_SCHEMA = k.CONSTRAINT_SCHEMA AND r.CONSTRAINT_NAME = k.CONSTRAINT_NAME AND r.TABLE_NAME = k.TABLE_NAME
		WHERE k.TABLE_SCHEMA = ? AND k.TABLE_NAME = ? AND k.REFERENCED_TABLE_NAME IS NOT NULL
		ORDER BY k.CONSTRAINT_NAME, k.ORDINAL_POSITION`, db, table)
	if err != nil {
		return nil, err
	}
	fks := map[string]*ForeignKey{}
	var fkOrder []string
	for rows.Next() {
		var name, col, rs, rt, rc, upd, del string
		if err := rows.Scan(&name, &col, &rs, &rt, &rc, &upd, &del); err != nil {
			rows.Close()
			return nil, err
		}
		fk, ok := fks[name]
		if !ok {
			fk = &ForeignKey{Name: name, RefSchema: rs, RefTable: rt, OnUpdate: upd, OnDelete: del}
			fks[name] = fk
			fkOrder = append(fkOrder, name)
		}
		fk.Columns = append(fk.Columns, col)
		fk.RefColumns = append(fk.RefColumns, rc)
	}
	rows.Close()
	sort.Strings(fkOrder)
	for _, n := range fkOrder {
		st.ForeignKeys = append(st.ForeignKeys, *fks[n])
	}

	rows, err = s.query(ctx, `SELECT TRIGGER_NAME, ACTION_TIMING, EVENT_MANIPULATION FROM information_schema.TRIGGERS
		WHERE EVENT_OBJECT_SCHEMA = ? AND EVENT_OBJECT_TABLE = ? ORDER BY TRIGGER_NAME`, db, table)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var t Trigger
		if err := rows.Scan(&t.Name, &t.Timing, &t.Event); err != nil {
			rows.Close()
			return nil, err
		}
		st.Triggers = append(st.Triggers, t)
	}
	rows.Close()

	// SHOW CREATE works for tables and views; its second column is the DDL.
	q := fmt.Sprintf("SHOW CREATE TABLE %s.%s", QuoteIdent(db), QuoteIdent(table))
	rows, err = s.query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	if rows.Next() {
		vals := make([]sql.RawBytes, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		if len(vals) > 1 {
			st.CreateSQL = string(vals[1])
		}
		st.IsView = len(cols) > 0 && strings.EqualFold(cols[0], "View")
	}
	return st, rows.Err()
}
