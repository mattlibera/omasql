// Package db opens MySQL/MariaDB/Postgres sessions over any transport and reads schema and rows.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-sql-driver/mysql"
	"golang.org/x/crypto/ssh"

	"github.com/mattlibera/omasql/internal/config"
	"github.com/mattlibera/omasql/internal/docker"
)

type DockerAPI interface {
	List(ctx context.Context) ([]docker.Container, error)
	Inspect(ctx context.Context, id string) (docker.Container, error)
}

type Deps struct {
	Docker  DockerAPI // may be nil if no daemon
	SSHDial func(ctx context.Context, alias string) (*ssh.Client, error)
}

type Target struct {
	Network, Addr string
	Dial          func(ctx context.Context, addr string) (net.Conn, error)
	Close         func() error
}

// DialContext opens a raw connection to the server over the target's
// transport (used by tunnels).
func (t Target) DialContext(ctx context.Context) (net.Conn, error) {
	if t.Dial != nil {
		return t.Dial(ctx, t.Addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, t.Network, t.Addr)
}

// Describe is a short human form, e.g. "docker 127.0.0.1:33306".
func (t Target) Describe(c config.Connection) string {
	if c.IsSQLite() {
		return t.Addr
	}
	return fmt.Sprintf("%s %s", c.Transport, t.Addr)
}

var socketCandidates = []string{"/run/mysqld/mysqld.sock", "/var/run/mysqld/mysqld.sock", "/tmp/mysql.sock"}

func pgSocketCandidates(port int) []string {
	f := ".s.PGSQL." + strconv.Itoa(port)
	return []string{"/run/postgresql/" + f, "/var/run/postgresql/" + f, "/tmp/" + f}
}

func ResolveTarget(ctx context.Context, c config.Connection, d Deps) (Target, error) {
	if c.IsSQLite() {
		return Target{Network: "file", Addr: c.Path}, nil
	}
	hostport := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	switch c.Transport {
	case config.TCP:
		return Target{Network: "tcp", Addr: hostport}, nil
	case config.Socket:
		if c.Socket != "" {
			return Target{Network: "unix", Addr: c.Socket}, nil
		}
		candidates, kind := socketCandidates, "MySQL"
		if c.IsPostgres() {
			candidates, kind = pgSocketCandidates(c.Port), "PostgreSQL"
		}
		for _, p := range candidates {
			if _, err := os.Stat(p); err == nil {
				return Target{Network: "unix", Addr: p}, nil
			}
		}
		return Target{}, fmt.Errorf("no %s socket found (tried %s); set socket = \"…\"", kind, strings.Join(candidates, ", "))
	case config.Docker:
		if d.Docker == nil {
			return Target{}, errors.New("docker is not available (is the daemon running?)")
		}
		list, err := d.Docker.List(ctx)
		if err != nil {
			return Target{}, err
		}
		ct, err := docker.Find(list, *c.Docker)
		if err != nil {
			return Target{}, err
		}
		if ct.State != "running" {
			return Target{}, &docker.StoppedError{ID: ct.ID, Name: ct.Name}
		}
		full, err := d.Docker.Inspect(ctx, ct.ID)
		if err != nil {
			return Target{}, err
		}
		addr, err := docker.AddrPort(full, docker.ServerPort(c.Engine))
		if err != nil {
			return Target{}, err
		}
		return Target{Network: "tcp", Addr: addr}, nil
	case config.SSH:
		if d.SSHDial == nil {
			return Target{}, errors.New("ssh dialer not configured")
		}
		client, err := d.SSHDial(ctx, c.SSH.Host)
		if err != nil {
			return Target{}, err
		}
		return Target{
			Network: "tcp", Addr: hostport,
			Dial: func(ctx context.Context, addr string) (net.Conn, error) {
				return client.DialContext(ctx, "tcp", addr)
			},
			Close: client.Close,
		}, nil
	}
	return Target{}, fmt.Errorf("unknown transport %q", c.Transport)
}

func tlsMode(ssl string) string {
	switch ssl {
	case "disabled":
		return "false"
	case "required":
		return "skip-verify"
	case "verify-ca", "verify-full":
		return "true"
	}
	return "preferred"
}

type Info struct {
	Dialect       Dialect // nil means MySQL; use DialectOf
	ServerVersion string
	IsMariaDB     bool
	ReadOnly      bool
	Target        string
}

type Session struct {
	db     *sql.DB
	target Target
	info   Info
	log    *cmdLog
	// reopen opens a fresh pool on the same transport (read-only toggle).
	reopen func(ctx context.Context, ro bool) (*sql.DB, error)

	mu  sync.Mutex
	use string // database (schema on Postgres) for unqualified names in Run

	// The editor's statements (Run, RunAll) share one connection, so a
	// BEGIN … COMMIT typed there behaves like a session in any other
	// client instead of leaking an open transaction into the pool.
	pinMu    sync.Mutex
	pinned   *sql.Conn
	pinnedID int64
	// pinnedServer identifies the server the editor's connection is on, so
	// the liveness check can tell when a proxy sent it somewhere else.
	pinnedServer string

	// The editor connection's transaction (tx.go).
	manual        atomic.Bool
	txMu          sync.Mutex
	tx            TxState
	autocommitOff bool // MySQL SET autocommit = 0 on the editor connection (under pinMu)
}

// Use sets the database (the schema, on Postgres) that statements run with
// Run resolve unqualified names in, matching what panel [2] browses.
func (s *Session) Use(database string) {
	s.mu.Lock()
	s.use = database
	s.mu.Unlock()
}

func (s *Session) useSQL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.use == "" || s.isSQLite():
		return ""
	case s.isPG():
		return "SET search_path TO " + Postgres.QuoteIdent(s.use) + ", public"
	}
	return "USE " + QuoteIdent(s.use)
}

var dialSeq atomic.Int64

func mysqlConfig(c config.Connection, password string, t Target) *mysql.Config {
	mc := mysql.NewConfig()
	mc.User, mc.Passwd = c.User, password
	mc.Net, mc.Addr = t.Network, t.Addr
	mc.DBName = c.Database
	mc.TLSConfig = tlsMode(c.SSL)
	mc.Timeout = 10 * time.Second
	mc.Params = map[string]string{}
	mc.AllowNativePasswords = true
	// Report matched (not just changed) rows, so an UPDATE that sets a value
	// to what it already was still counts as having found its row.
	mc.ClientFoundRows = true
	if t.Dial != nil {
		name := fmt.Sprintf("omasql-%d", dialSeq.Add(1))
		mysql.RegisterDialContext(name, t.Dial)
		mc.Net = name
	}
	return mc
}

func openDB(ctx context.Context, mc *mysql.Config) (*sql.DB, error) {
	conn, err := mysql.NewConnector(mc)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(conn)
	db.SetMaxOpenConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// Open connects and verifies the session. Read-only connections are enforced
// server-side with transaction_read_only (tx_read_only on older MariaDB).
func Open(ctx context.Context, c config.Connection, password string, t Target) (*Session, error) {
	if c.IsPostgres() {
		return openPostgres(ctx, c, password, t)
	}
	if c.IsSQLite() {
		return openSQLite(ctx, c, t)
	}
	mc := mysqlConfig(c, password, t)
	ro := c.IsReadOnly()
	db, err := openPool(ctx, mc, ro)
	if err != nil {
		if t.Close != nil {
			t.Close()
		}
		return nil, err
	}
	s := &Session{db: db, target: t, info: Info{Dialect: MySQL, ReadOnly: ro, Target: t.Describe(c)}, log: &cmdLog{},
		reopen: func(ctx context.Context, ro bool) (*sql.DB, error) { return openPool(ctx, mc, ro) }}
	if err := db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&s.info.ServerVersion); err != nil {
		s.Close()
		return nil, err
	}
	s.info.IsMariaDB = strings.Contains(strings.ToLower(s.info.ServerVersion), "mariadb")
	return s, nil
}

// openPool opens the pool, read-only when ro: every pooled connection gets
// transaction_read_only (tx_read_only on older MariaDB).
func openPool(ctx context.Context, base *mysql.Config, ro bool) (*sql.DB, error) {
	if !ro {
		return openDB(ctx, base)
	}
	mc := base.Clone()
	mc.Params["transaction_read_only"] = "1"
	db, err := openDB(ctx, mc)
	var me *mysql.MySQLError
	if errors.As(err, &me) && me.Number == 1193 {
		mc = base.Clone()
		mc.Params["tx_read_only"] = "1"
		db, err = openDB(ctx, mc)
	}
	return db, err
}

// WithReadOnly opens a successor session on the same transport with
// read-only switched. Release (not Close) the old one afterwards, so the
// shared transport stays up.
func (s *Session) WithReadOnly(ctx context.Context, ro bool) (*Session, error) {
	db, err := s.reopen(ctx, ro)
	if err != nil {
		return nil, err
	}
	n := &Session{db: db, target: s.target, info: s.info, log: s.log, reopen: s.reopen, use: s.use}
	n.info.ReadOnly = ro
	return n, nil
}

// Release closes the pool but not the transport.
func (s *Session) Release() error {
	s.unpin()
	return s.db.Close()
}

// unpin closes the editor's connection (rolling back an open transaction).
func (s *Session) unpin() {
	s.pinMu.Lock()
	defer s.pinMu.Unlock()
	if s.pinned != nil {
		discard(s.pinned) // an open transaction must not reach the pool
		s.pinned = nil
	}
	s.autocommitOff = false
	s.txSet(false, false, "")
}

func (s *Session) Info() Info { return s.info }

func (s *Session) DB() *sql.DB { return s.db }

// query runs a logged query on the pool.
func (s *Session) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	start := time.Now()
	rows, err := s.db.QueryContext(ctx, q, args...)
	s.log.add(withArgs(q, args), time.Since(start), err)
	return rows, err
}

func withArgs(q string, args []any) string {
	q = strings.Join(strings.Fields(q), " ")
	if len(args) == 0 {
		return q
	}
	parts := make([]string, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case string:
			parts[i] = "'" + v + "'"
		case []byte:
			parts[i] = fmt.Sprintf("0x%x", v)
		default:
			parts[i] = fmt.Sprint(v)
		}
	}
	return q + "  -- args: " + strings.Join(parts, ", ")
}

func (s *Session) Close() error {
	s.unpin()
	err := s.db.Close()
	if s.target.Close != nil {
		s.target.Close()
	}
	return err
}
