package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/stdlib"
)

// TxEffect is what a statement does to the editor connection's transaction.
type TxEffect int

const (
	EffRead           TxEffect = iota // reads; never starts a transaction
	EffSession                        // session statements (SET, USE, KILL, savepoints): no effect
	EffWrite                          // writes; joins (or, in manual mode, starts) a transaction
	EffBegin                          // BEGIN, START TRANSACTION, SET autocommit = 0
	EffEnd                            // COMMIT, ROLLBACK
	EffImplicitCommit                 // MySQL: commits an open transaction first, runs outside one
	EffNoTx                           // Postgres: can't run inside a transaction block
)

func (e TxEffect) String() string {
	return [...]string{"read", "session", "write", "begin", "end", "implicit-commit", "no-tx"}[e]
}

// mysqlImplicit are first words of MySQL/MariaDB statements that commit
// an open transaction (DDL and administrative statements).
var mysqlImplicit = map[string]bool{"CREATE": true, "ALTER": true, "DROP": true, "TRUNCATE": true, "RENAME": true,
	"GRANT": true, "REVOKE": true, "LOCK": true, "ANALYZE": true, "OPTIMIZE": true, "REPAIR": true, "CHECK": true,
	"FLUSH": true, "LOAD": true, "CACHE": true, "RESET": true, "INSTALL": true, "UNINSTALL": true}

var (
	forKeyword = regexp.MustCompile(`(?i)\bFOR\b`)
	// autocommit = value in a MySQL SET, with whatever came before the name
	// (@@session., @, GLOBAL …).
	autocommitSet = regexp.MustCompile(`(?i)([@\w.]*?)\s*\bautocommit\s*:?=\s*['"]?([@\w]+)`)
)

// mysqlAutocommit reads SET … autocommit = v anywhere in a SET's
// assignments. ok is false when the session's autocommit isn't set (a
// user variable, GLOBAL).
func mysqlAutocommit(stmt string) (TxEffect, bool) {
	m := autocommitSet.FindStringSubmatch(stmt)
	if m == nil {
		return 0, false
	}
	prefix := strings.ToUpper(m[1])
	before := strings.ToUpper(strings.TrimSpace(stmt[:strings.Index(stmt, m[0])+len(m[1])]))
	switch {
	case prefix == "@": // a user variable named autocommit
		return 0, false
	case strings.Contains(prefix, "GLOBAL") || strings.HasSuffix(before, "GLOBAL"):
		return 0, false
	}
	switch strings.ToUpper(m[2]) {
	case "0", "OFF", "FALSE":
		return EffBegin, true
	}
	return EffImplicitCommit, true // 1, ON, DEFAULT, a variable: assume on
}

// Effect classifies stmt's effect on a transaction for dialect d.
func Effect(d Dialect, stmt string) TxEffect {
	w := words(stmt)
	for len(w) > 0 && (w[0] == "(" || w[0] == ")") {
		w = w[1:]
	}
	if len(w) == 0 {
		return EffSession
	}
	pg := d == Postgres || d == SQLite // transactional DDL, END, no SET autocommit
	at := func(i int, s string) bool { return i < len(w) && w[i] == s }
	has := func(s string) bool {
		for _, x := range w {
			if x == s {
				return true
			}
		}
		return false
	}
	if d == MySQL && at(0, "SET") && at(1, "STATEMENT") {
		// MariaDB SET STATEMENT var=… FOR <statement>: the statement decides.
		if loc := forKeyword.FindStringIndex(stmt); loc != nil {
			return Effect(d, stmt[loc[1]:])
		}
	}
	switch w[0] {
	case "START", "STOP":
		if d == MySQL && (at(1, "REPLICA") || at(1, "SLAVE") || at(1, "GROUP_REPLICATION")) {
			return EffImplicitCommit
		}
		if w[0] == "START" {
			return EffBegin
		}
	case "BEGIN":
		return EffBegin
	case "COMMIT", "END", "ABORT":
		if !pg && w[0] != "COMMIT" {
			break
		}
		return EffEnd
	case "ROLLBACK":
		if has("TO") {
			return EffSession
		}
		return EffEnd
	case "SAVEPOINT", "RELEASE", "USE", "KILL", "SHOW", "HELP", "LISTEN", "UNLISTEN", "DEALLOCATE":
		return EffSession
	case "SET":
		i := 1
		if at(i, "SESSION") || at(i, "LOCAL") || at(i, "GLOBAL") {
			i++
		}
		if !pg {
			if e, ok := mysqlAutocommit(stmt); ok {
				return e
			}
		}
		if !pg && at(1, "PASSWORD") {
			return EffImplicitCommit
		}
		return EffSession
	case "RESET":
		if pg {
			return EffSession
		}
	}
	if d == SQLite {
		switch w[0] {
		case "VACUUM", "ATTACH", "DETACH":
			return EffNoTx
		case "PRAGMA":
			return EffSession
		}
	} else if pg {
		switch {
		case w[0] == "VACUUM",
			(w[0] == "CREATE" || w[0] == "DROP") && (at(1, "DATABASE") || at(1, "TABLESPACE")),
			(w[0] == "CREATE" || w[0] == "DROP") && has("INDEX") && has("CONCURRENTLY"),
			w[0] == "REINDEX" && (has("CONCURRENTLY") || at(1, "DATABASE") || at(1, "SYSTEM") || at(1, "SCHEMA")),
			w[0] == "ALTER" && at(1, "SYSTEM"),
			w[0] == "DISCARD" && at(1, "ALL"):
			return EffNoTx
		}
	} else if mysqlImplicit[w[0]] {
		temporary := (w[0] == "CREATE" || w[0] == "DROP") && at(1, "TEMPORARY")
		table := at(1, "TABLE") || at(2, "TABLE") // ANALYZE [LOCAL] TABLE; not MariaDB's ANALYZE SELECT
		if !temporary && !(w[0] == "LOAD" && at(1, "DATA")) && !((w[0] == "CHECK" || w[0] == "ANALYZE") && !table) {
			return EffImplicitCommit
		}
	}
	if k, _ := classifyWords(w); k == KindRead {
		return EffRead
	}
	return EffWrite
}

// TxPlan simulates stmts starting from open (manual: writes auto-begin).
// commitsAt is the first statement that would implicitly commit an open
// transaction, noTxAt the first that can't run inside one while open;
// -1 when there is none.
func TxPlan(d Dialect, stmts []string, open, manual bool) (commitsAt, noTxAt int) {
	commitsAt, noTxAt = -1, -1
	for i, s := range stmts {
		switch Effect(d, s) {
		case EffBegin:
			// MySQL's BEGIN commits an open transaction; SET autocommit = 0
			// and Postgres's BEGIN (a warning) don't.
			if open && d == MySQL && words(s)[0] != "SET" && commitsAt < 0 {
				commitsAt = i
			}
			open = true
		case EffEnd:
			open = false
		case EffWrite:
			open = open || manual
		case EffImplicitCommit:
			if open && commitsAt < 0 {
				commitsAt = i
			}
			open = false
		case EffNoTx:
			if open && noTxAt < 0 {
				noTxAt = i
			}
		}
	}
	return commitsAt, noTxAt
}

// TxWrite is a write run inside the editor's transaction.
type TxWrite struct {
	SQL      string
	Affected int64
}

// TxState is the editor connection's transaction, as last seen.
type TxState struct {
	Open, Failed bool   // Failed: Postgres refuses everything until ROLLBACK
	Seq          uint64 // grows with every change, so older snapshots can be told apart
	Since        time.Time
	Writes       []TxWrite
	// Lost says why an open transaction ended without omasql committing or
	// rolling it back (connection closed, deadlock). Reported once by Tx.
	Lost string
}

const lostClosed = "the transaction was lost (connection closed by the server)"

// SetManualCommit makes editor statements that write start a transaction
// (BEGIN) when none is open.
func (s *Session) SetManualCommit(on bool) { s.manual.Store(on) }

// Tx returns the editor transaction's state, clearing Lost.
func (s *Session) Tx() TxState {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	st := s.tx
	st.Writes = append([]TxWrite(nil), s.tx.Writes...)
	s.tx.Lost = ""
	return st
}

func (s *Session) txPeek() (open, failed bool) {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	return s.tx.Open, s.tx.Failed
}

// txSet moves to open/closed; opening from closed starts a fresh record.
func (s *Session) txSet(open, failed bool, lost string) {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	seq := s.tx.Seq + 1
	defer func() { s.tx.Seq = seq }()
	if open && !s.tx.Open {
		s.tx = TxState{Open: true, Since: time.Now()}
	}
	if !open {
		if !s.tx.Open {
			lost = ""
		}
		s.tx = TxState{Lost: lost}
		return
	}
	s.tx.Failed = failed
}

// txRestart ends the transaction (lost says why, reported once); under
// MySQL's SET autocommit = 0 the next one has already begun, and the
// notice carries over to it.
func (s *Session) txRestart(lost string) {
	s.txSet(false, false, lost)
	if s.autocommitOff {
		s.txSet(true, false, "")
		s.txMu.Lock()
		s.tx.Lost = lost
		s.txMu.Unlock()
	}
}

func (s *Session) txRecord(stmt string, affected int64) {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	if s.tx.Open {
		s.tx.Writes = append(s.tx.Writes, TxWrite{SQL: strings.TrimSpace(stmt), Affected: affected})
		s.tx.Seq++
	}
}

// Commit commits the editor transaction. rolledBack: it had failed
// (Postgres), so the server rolled it back instead.
func (s *Session) Commit(ctx context.Context) (rolledBack bool, err error) {
	_, failed := s.txPeek()
	_, err = s.Run(ctx, "COMMIT")
	return failed && err == nil, err
}

// Rollback rolls the editor transaction back.
func (s *Session) Rollback(ctx context.Context) error {
	_, err := s.Run(ctx, "ROLLBACK")
	return err
}

// TxAlive checks, on a pooled connection, that the editor's connection
// still exists while a transaction is open, and marks the transaction lost
// when it doesn't. It never touches the editor's connection, so it doesn't
// keep an idle transaction (or its locks) alive. While a statement runs it
// does nothing.
func (s *Session) TxAlive(ctx context.Context) error {
	if s.isSQLite() {
		return nil // a local file: the connection can't be dropped under us
	}
	if open, _ := s.txPeek(); !open {
		return nil
	}
	if !s.pinMu.TryLock() {
		return nil
	}
	defer s.pinMu.Unlock()
	if s.pinned == nil {
		s.txSet(false, false, lostClosed)
		return nil
	}
	q := "SELECT " + s.serverIdent() + ", (SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE ID = ? AND COMMAND <> 'Killed')"
	if s.isPG() {
		q = "SELECT " + s.serverIdent() + ", (SELECT count(*) FROM pg_stat_activity WHERE pid = $1)"
	}
	var server string
	var n int
	if err := s.db.QueryRowContext(ctx, q, s.pinnedID).Scan(&server, &n); err != nil {
		return err
	}
	if server != s.pinnedServer {
		return nil // another server behind a proxy: can't tell
	}
	if n == 0 {
		discard(s.pinned)
		s.pinned = nil
		s.autocommitOff = false // a new connection starts with autocommit on
		s.txSet(false, false, lostClosed)
	}
	return nil
}

// discard closes c's server connection instead of returning it to the
// pool (sql.Conn.Close would hand a dead or mid-transaction connection to
// the next pooled query).
func discard(c *sql.Conn) {
	c.Raw(func(any) error { return driver.ErrBadConn })
	c.Close()
}

// serverIdent is an SQL expression naming the server a connection is on.
func (s *Session) serverIdent() string {
	if s.isSQLite() {
		return "'file'"
	}
	if s.isPG() {
		return "coalesce(inet_server_addr()::text, '') || ':' || coalesce(inet_server_port()::text, '') || ':' || pg_postmaster_start_time()::text"
	}
	return "CONCAT(@@hostname, ':', @@port)"
}

func isBadConn(err error) bool {
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, mysql.ErrInvalidConn) || errors.Is(err, sql.ErrConnDone)
}

// afterStmt updates the transaction state after stmt ran on the editor's
// connection c, and reports whether c is broken.
func (s *Session) afterStmt(c *sql.Conn, eff TxEffect, stmt string, affected int64, err error) (broken bool) {
	if s.isSQLite() {
		was, _ := s.txPeek()
		open := !sqliteAutocommit(c)
		lost := ""
		if was && !open && err != nil {
			lost = "SQLite rolled the transaction back after the error"
		}
		s.txSet(open, false, lost)
		if err == nil && eff == EffWrite {
			s.txRecord(stmt, affected)
		}
		return false
	}
	if s.isPG() {
		status, closed := pgTxStatus(c)
		if closed || isBadConn(err) {
			s.txSet(false, false, lostClosed)
			return true
		}
		switch status {
		case 'T':
			s.txSet(true, false, "")
		case 'E':
			s.txSet(true, true, "")
		default:
			s.txSet(false, false, "")
		}
		if err == nil && eff == EffWrite {
			s.txRecord(stmt, affected)
		}
		return false
	}
	if isBadConn(err) {
		s.txSet(false, false, lostClosed)
		s.autocommitOff = false
		return true
	}
	var me *mysql.MySQLError
	if errors.As(err, &me) && me.Number == 1213 {
		s.txRestart("deadlock — the server rolled the transaction back")
		return false
	}
	if err != nil {
		// DDL and the like commit before they execute, so one that fails
		// (a missing table, a duplicate key) has still committed; a parse
		// error (1064) never got that far.
		if eff == EffImplicitCommit && !(errors.As(err, &me) && me.Number == 1064) {
			s.txSet(false, false, "")
			if s.autocommitOff {
				s.txSet(true, false, "")
			}
		}
		return false
	}
	switch eff {
	case EffBegin:
		if words(stmt)[0] == "SET" {
			s.autocommitOff = true
		} else {
			s.txSet(false, false, "") // BEGIN commits an open transaction
		}
		s.txSet(true, false, "")
	case EffEnd, EffImplicitCommit:
		if eff == EffImplicitCommit && words(stmt)[0] == "SET" {
			s.autocommitOff = false
		}
		s.txSet(false, false, "")
		if s.autocommitOff {
			s.txSet(true, false, "")
		}
	case EffWrite:
		s.txRecord(stmt, affected)
	}
	return false
}

func pgClosed(c *sql.Conn) bool {
	_, closed := pgTxStatus(c)
	return closed
}

// pgTxStatus is the Postgres connection's transaction status ('I' idle,
// 'T' in a transaction, 'E' failed) and whether it is closed.
func pgTxStatus(c *sql.Conn) (status byte, closed bool) {
	c.Raw(func(dc any) error {
		if sc, ok := dc.(*stdlib.Conn); ok {
			pc := sc.Conn().PgConn()
			status, closed = pc.TxStatus(), pc.IsClosed()
		}
		return nil
	})
	return status, closed
}
