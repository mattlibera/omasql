package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var autoincrement = regexp.MustCompile(`(?i)\bAUTOINCREMENT\b`)

func (s *Session) sqliteStructure(ctx context.Context, schema, table string) (*Structure, error) {
	q := SQLite.QuoteIdent(schema)
	st := &Structure{}
	var kind string
	var create sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT type, sql FROM `+q+`.sqlite_schema WHERE name = ? COLLATE NOCASE AND type IN ('table', 'view')`, table).Scan(&kind, &create)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("no table %s.%s", schema, table)
	}
	if err != nil {
		return nil, err
	}
	st.IsView, st.CreateSQL = kind == "view", create.String

	// Indexes first: column keys (UNI, MUL) come from them.
	type idxInfo struct {
		name, origin string
		unique       bool
	}
	var list []idxInfo
	rows, err := s.query(ctx, `SELECT name, "unique", origin FROM pragma_index_list(?, ?) ORDER BY seq DESC`, table, schema)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var in idxInfo
		var u int
		if err := rows.Scan(&in.name, &u, &in.origin); err != nil {
			rows.Close()
			return nil, err
		}
		in.unique = u == 1
		list = append(list, in)
	}
	rows.Close()

	type colRow struct {
		info   ColumnInfo
		pk     int
		hidden int
	}
	var cols []colRow
	rows, err = s.query(ctx, `SELECT name, type, "notnull", dflt_value, pk, hidden FROM pragma_table_xinfo(?, ?) ORDER BY cid`, table, schema)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c colRow
		var notnull int
		var def sql.NullString
		if err := rows.Scan(&c.info.Name, &c.info.Type, &notnull, &def, &c.pk, &c.hidden); err != nil {
			rows.Close()
			return nil, err
		}
		c.info.Nullable = notnull == 0 && c.pk == 0
		if def.Valid {
			d := def.String
			c.info.Default = &d
		}
		if c.hidden == 2 || c.hidden == 3 {
			c.info.Extra = "generated"
		}
		cols = append(cols, c)
	}
	rows.Close()

	key := map[string]string{}
	var pkCols []string
	pkOrder := map[string]int{}
	for _, c := range cols {
		if c.pk > 0 {
			key[c.info.Name] = "PRI"
			pkCols = append(pkCols, c.info.Name)
			pkOrder[c.info.Name] = c.pk
		}
	}
	sort.SliceStable(pkCols, func(i, j int) bool { return pkOrder[pkCols[i]] < pkOrder[pkCols[j]] })
	if len(pkCols) > 0 {
		st.Indexes = append(st.Indexes, Index{Name: "PRIMARY", Primary: true, Unique: true, Columns: pkCols})
	}
	for _, in := range list {
		if in.origin == "pk" {
			continue // shown as PRIMARY
		}
		names, err := s.sqliteIndexColumns(ctx, schema, in.name)
		if err != nil {
			return nil, err
		}
		st.Indexes = append(st.Indexes, Index{Name: in.name, Unique: in.unique, Columns: names})
		if len(names) == 0 || key[names[0]] != "" || strings.HasPrefix(names[0], "<") {
			continue
		}
		switch {
		case in.unique && len(names) == 1:
			key[names[0]] = "UNI"
		default:
			key[names[0]] = "MUL"
		}
	}
	sort.SliceStable(st.Indexes[min(1, len(st.Indexes)):], func(i, j int) bool {
		rest := st.Indexes[min(1, len(st.Indexes)):]
		return rest[i].Name < rest[j].Name
	})
	auto := autoincrement.MatchString(st.CreateSQL)
	for _, c := range cols {
		c.info.Key = key[c.info.Name]
		if auto && c.pk > 0 && strings.EqualFold(c.info.Type, "INTEGER") {
			c.info.Extra = "autoincrement"
		}
		st.Columns = append(st.Columns, c.info)
	}

	fks, err := s.sqliteForeignKeys(ctx, schema, table)
	if err != nil {
		return nil, err
	}
	st.ForeignKeys = fks

	rows, err = s.query(ctx, `SELECT name, sql FROM `+q+`.sqlite_schema WHERE type = 'trigger' AND tbl_name = ? ORDER BY name`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var body sql.NullString
		if err := rows.Scan(&name, &body); err != nil {
			return nil, err
		}
		st.Triggers = append(st.Triggers, sqliteTrigger(name, body.String))
	}
	return st, rows.Err()
}

// sqliteIndexColumns names an index's columns; an expression shows as
// <expression>.
func (s *Session) sqliteIndexColumns(ctx context.Context, schema, index string) ([]string, error) {
	rows, err := s.query(ctx, `SELECT cid, name FROM pragma_index_info(?, ?) ORDER BY seqno`, index, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var cid int
		var name sql.NullString
		if err := rows.Scan(&cid, &name); err != nil {
			return nil, err
		}
		switch {
		case name.Valid:
			out = append(out, name.String)
		case cid == -1:
			out = append(out, "rowid")
		default:
			out = append(out, "<expression>")
		}
	}
	return out, rows.Err()
}

// sqliteTrigger reads timing and event from a CREATE TRIGGER statement.
func sqliteTrigger(name, create string) Trigger {
	t := Trigger{Name: name, Timing: "BEFORE"}
	w := words(create)
	for i, x := range w {
		switch x {
		case "BEFORE", "AFTER":
			t.Timing = x
		case "INSTEAD":
			t.Timing = "INSTEAD OF"
		case "INSERT", "UPDATE", "DELETE":
			t.Event = x
		case "ON":
			if t.Event != "" || i > 0 && w[i-1] == "OF" {
				return t
			}
		}
		if t.Event != "" {
			return t
		}
	}
	return t
}

// sqliteForeignKeys lists table's foreign keys. A reference without
// columns means the parent's primary key.
func (s *Session) sqliteForeignKeys(ctx context.Context, schema, table string) ([]ForeignKey, error) {
	rows, err := s.query(ctx, `SELECT id, "table", "from", "to", on_update, on_delete FROM pragma_foreign_key_list(?, ?) ORDER BY id, seq`, table, schema)
	if err != nil {
		return nil, err
	}
	var out []ForeignKey
	lastID := -1
	missingTo := map[int]bool{}
	for rows.Next() {
		var id int
		var parent, from, upd, del string
		var to sql.NullString
		if err := rows.Scan(&id, &parent, &from, &to, &upd, &del); err != nil {
			rows.Close()
			return nil, err
		}
		if id != lastID {
			out = append(out, ForeignKey{RefSchema: schema, RefTable: parent, OnUpdate: upd, OnDelete: del})
			lastID = id
		}
		fk := &out[len(out)-1]
		fk.Columns = append(fk.Columns, from)
		if to.Valid && to.String != "" {
			fk.RefColumns = append(fk.RefColumns, to.String)
		} else {
			missingTo[len(out)-1] = true
		}
	}
	rows.Close()
	for i := range out {
		fk := &out[i]
		if missingTo[i] {
			// The parent's primary key, in key order.
			pk, err := s.strings(ctx, `SELECT name FROM pragma_table_info(?, ?) WHERE pk > 0 ORDER BY pk`, fk.RefTable, schema)
			if err != nil {
				return nil, err
			}
			fk.RefColumns = pk
		}
		fk.Name = table + "_" + strings.Join(fk.Columns, "_") + "_fkey"
	}
	return out, nil
}

// sqliteReferencedBy scans every table's foreign keys for ones into table.
func (s *Session) sqliteReferencedBy(ctx context.Context, schema, table string) ([]Reference, error) {
	tables, err := s.strings(ctx, `SELECT name FROM `+SQLite.QuoteIdent(schema)+`.sqlite_schema WHERE type = 'table' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var out []Reference
	for _, t := range tables {
		fks, err := s.sqliteForeignKeys(ctx, schema, t)
		if err != nil {
			return nil, err
		}
		for _, fk := range fks {
			if strings.EqualFold(fk.RefTable, table) {
				out = append(out, Reference{Name: fk.Name, Schema: schema, Table: t, Columns: fk.Columns, RefColumns: fk.RefColumns})
			}
		}
	}
	return out, nil
}
