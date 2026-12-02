package db

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/mattlibera/omasql/internal/config"
)

// Postgres is the PostgreSQL dialect. omasql's "database" level (panel [2],
// D) maps to Postgres schemas; the Postgres database is fixed per connection.
var Postgres Dialect = pgDialect{}

type pgDialect struct{}

func (pgDialect) Name() string { return "postgres" }
func (pgDialect) QuoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
func (pgDialect) QuoteLiteral(v Value) string {
	switch {
	case v.Default:
		return "DEFAULT"
	case v.Null:
		return "NULL"
	case v.Binary:
		return `'\x` + hex.EncodeToString(v.Raw) + `'::bytea`
	}
	return "'" + strings.ReplaceAll(string(v.Raw), "'", "''") + "'"
}
func (pgDialect) Placeholder(n int) string { return "$" + strconv.Itoa(n) }
func (pgDialect) LimitOne() string         { return "" }
func (d pgDialect) Qualify(schema, table string) string {
	return d.QuoteIdent(schema) + "." + d.QuoteIdent(table)
}

func (s *Session) isPG() bool { return s.info.DialectOf() == Postgres }

var pgSSL = map[string]string{"disabled": "disable", "preferred": "prefer", "required": "require", "verify-ca": "verify-ca", "verify-full": "verify-full"}

// pgConfig builds the pgx config for c over target t.
func pgConfig(c config.Connection, password string, t Target) (*pgx.ConnConfig, error) {
	mode := pgSSL[c.SSL]
	if mode == "" {
		mode = "prefer"
	}
	// Parse only the sslmode so libpq environment defaults don't leak in
	// for anything else we set explicitly below.
	cc, err := pgx.ParseConfig("sslmode=" + mode)
	if err != nil {
		return nil, err
	}
	cc.User, cc.Password, cc.Database = c.User, password, c.Database
	if cc.Database == "" {
		cc.Database = c.User
	}
	cc.ConnectTimeout = 10 * time.Second
	cc.RuntimeParams["application_name"] = "omasql"
	// The simple protocol sends arguments as literals, so the text values
	// omasql edits with coerce to any column type server-side.
	cc.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	switch {
	case t.Network == "unix":
		dir, port := t.Addr, c.Port
		if b := filepath.Base(t.Addr); strings.HasPrefix(b, ".s.PGSQL.") {
			dir = filepath.Dir(t.Addr)
			if p, err := strconv.Atoi(strings.TrimPrefix(b, ".s.PGSQL.")); err == nil {
				port = p
			}
		}
		cc.Host, cc.Port = dir, uint16(port)
	default:
		host, port, err := net.SplitHostPort(t.Addr)
		if err != nil {
			return nil, err
		}
		p, _ := strconv.Atoi(port)
		cc.Host, cc.Port = host, uint16(p)
	}
	if t.Dial != nil {
		cc.DialFunc = func(ctx context.Context, _, _ string) (net.Conn, error) { return t.Dial(ctx, t.Addr) }
	}
	cc.Fallbacks = nil
	return cc, nil
}

func openPG(ctx context.Context, cc *pgx.ConnConfig, ro bool) (*sql.DB, error) {
	cc = cc.Copy()
	if ro {
		cc.RuntimeParams["default_transaction_read_only"] = "on"
	}
	db := stdlib.OpenDB(*cc)
	db.SetMaxOpenConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func openPostgres(ctx context.Context, c config.Connection, password string, t Target) (*Session, error) {
	cc, err := pgConfig(c, password, t)
	if err != nil {
		return nil, err
	}
	ro := c.IsReadOnly()
	db, err := openPG(ctx, cc, ro)
	if err != nil {
		if t.Close != nil {
			t.Close()
		}
		return nil, err
	}
	s := &Session{db: db, target: t, log: &cmdLog{},
		info:   Info{Dialect: Postgres, ReadOnly: ro, Target: t.Describe(c)},
		reopen: func(ctx context.Context, ro bool) (*sql.DB, error) { return openPG(ctx, cc, ro) }}
	var v string
	if err := db.QueryRowContext(ctx, "SHOW server_version").Scan(&v); err != nil {
		s.Close()
		return nil, err
	}
	s.info.ServerVersion = "PostgreSQL " + strings.Fields(v)[0]
	return s, nil
}

// pgCancelled reports a statement stopped by pg_cancel_backend.
func pgCancelled(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "57014"
}

// ---- schema ----

func (s *Session) pgSchemas(ctx context.Context) ([]string, error) {
	return s.strings(ctx, `SELECT nspname FROM pg_namespace
		WHERE nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
		  AND nspname NOT LIKE 'pg\_temp\_%' AND nspname NOT LIKE 'pg\_toast\_temp\_%'
		ORDER BY nspname <> 'public', nspname`)
}

func (s *Session) strings(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := s.query(ctx, q, args...)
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
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Session) pgTables(ctx context.Context, schema string) ([]Table, error) {
	rows, err := s.query(ctx, `SELECT c.relname, c.relkind::text, GREATEST(c.reltuples, 0)::bigint
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
		ORDER BY c.relname`, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Table
	for rows.Next() {
		var t Table
		var kind string
		if err := rows.Scan(&t.Name, &kind, &t.ApproxRows); err != nil {
			return nil, err
		}
		t.Kind = "table"
		if kind == "v" || kind == "m" {
			t.Kind = "view"
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

const pgColumnsSQL = `SELECT a.attname, format_type(a.atttypid, a.atttypmod), NOT a.attnotnull,
		COALESCE(a.attnum = ANY(i.indkey), false)
	FROM pg_attribute a
	JOIN pg_class c ON c.oid = a.attrelid
	JOIN pg_namespace n ON n.oid = c.relnamespace
	LEFT JOIN pg_index i ON i.indrelid = c.oid AND i.indisprimary
	WHERE n.nspname = $1 AND c.relname = $2 AND a.attnum > 0 AND NOT a.attisdropped
	ORDER BY a.attnum`

func (s *Session) pgColumns(ctx context.Context, schema, table string) ([]Column, error) {
	rows, err := s.query(ctx, pgColumnsSQL, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Column
	for rows.Next() {
		var c Column
		if err := rows.Scan(&c.Name, &c.Type, &c.Nullable, &c.PK); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Session) pgSchemaColumns(ctx context.Context, schema string) (map[string][]string, error) {
	rows, err := s.query(ctx, `SELECT c.relname, a.attname FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'v', 'm', 'f') AND a.attnum > 0 AND NOT a.attisdropped
		ORDER BY c.relname, a.attnum`, schema)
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

// ---- values ----

// pgText renders a value decoded by pgx in Postgres's own text form, so the
// grid shows (and edits round-trip) what psql would.
func pgText(v any, typ string) ([]byte, bool) {
	switch x := v.(type) {
	case nil:
		return nil, false
	case []byte:
		return x, typ == "BYTEA"
	case string:
		return []byte(x), false
	case bool:
		if x {
			return []byte("t"), false
		}
		return []byte("f"), false
	case int64:
		return strconv.AppendInt(nil, x, 10), false
	case float64:
		return strconv.AppendFloat(nil, x, 'g', -1, 64), false
	case float32:
		return strconv.AppendFloat(nil, float64(x), 'g', -1, 32), false
	case time.Time:
		switch typ {
		case "DATE":
			return []byte(x.Format("2006-01-02")), false
		case "TIMESTAMP":
			return []byte(x.Format("2006-01-02 15:04:05.999999")), false
		}
		// Keep the offset's minutes (+05:30) and seconds (LMT), which
		// PG prints only when non-zero; dropping them changes the value.
		layout := "2006-01-02 15:04:05.999999-07"
		if _, off := x.Zone(); off%3600 != 0 {
			layout += ":00"
			if off%60 != 0 {
				layout += ":00"
			}
		}
		return []byte(x.Format(layout)), false
	case *big.Int:
		return []byte(x.String()), false
	case fmt.Stringer:
		return []byte(x.String()), false
	}
	return []byte(fmt.Sprint(v)), false
}

// ---- processes ----

func (s *Session) pgProcesses(ctx context.Context) (*sql.Rows, error) {
	return s.query(ctx, `SELECT pid, usename, COALESCE(client_addr::text, 'local'), datname, state,
			COALESCE(EXTRACT(EPOCH FROM now() - query_start)::bigint, 0) AS seconds, wait_event, query
		FROM pg_stat_activity
		WHERE pid <> pg_backend_pid() AND backend_type = 'client backend'
		ORDER BY seconds DESC, pid`)
}

func pgKillSQL(id int64, connection bool) string {
	if connection {
		return fmt.Sprintf("SELECT pg_terminate_backend(%d)", id)
	}
	return fmt.Sprintf("SELECT pg_cancel_backend(%d)", id)
}
