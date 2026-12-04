package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
)

// MaxResultRows caps how many rows a query result keeps in memory.
const MaxResultRows = 1000

var ErrCancelled = errors.New("query cancelled")

type Result struct {
	SQL          string
	Columns      []string
	Rows         [][]Value
	HasRows      bool // a result set (even if empty) rather than an exec
	Truncated    bool
	Affected     int64
	LastInsertID int64
	Took         time.Duration
	// Database is the database (schema, on Postgres) unqualified names
	// resolved in when it ran ("" = none selected).
	Database string
}

// Run executes one statement on a dedicated connection. Cancelling ctx sends
// KILL QUERY for that connection so the server stops work too.
func (s *Session) Run(ctx context.Context, stmt string) (Result, error) {
	start := time.Now()
	res, err := s.run(ctx, stmt, nil, true)
	res.SQL, res.Took = stmt, time.Since(start)
	s.log.add(stmt, res.Took, err)
	return res, err
}

// RowSink receives a streamed result: the column names once, then rows.
type RowSink interface {
	Columns(names []string) error
	Row(row []Value) error
}

// Stream is Run without the in-memory row cap: rows go to sink as they
// arrive. The returned Result carries no rows (HasRows says whether there
// was a result set).
func (s *Session) Stream(ctx context.Context, stmt string, sink RowSink) (Result, error) {
	start := time.Now()
	res, err := s.run(ctx, stmt, sink, false)
	res.SQL, res.Took = stmt, time.Since(start)
	s.log.add(stmt, res.Took, err)
	return res, err
}

// ErrMultipleStatements: Run and Stream take one statement. Postgres would
// otherwise execute every statement in the string while only the first
// was checked for confirmation.
var ErrMultipleStatements = errors.New("one statement at a time (run all to run several)")

// conn returns the connection for a statement and its server-side id: the
// pinned editor connection, or a pooled one. release must be called.
func (s *Session) conn(ctx context.Context, pin bool) (c *sql.Conn, id int64, release func(err error), err error) {
	idSQL := "SELECT CONNECTION_ID()"
	switch {
	case s.isPG():
		idSQL = "SELECT pg_backend_pid()"
	case s.isSQLite():
		idSQL = "SELECT 0" // no server: cancelling interrupts in-process
	}
	if !pin {
		if c, err = s.db.Conn(ctx); err != nil {
			return nil, 0, nil, err
		}
		if err = c.QueryRowContext(ctx, idSQL).Scan(&id); err != nil {
			c.Close()
			return nil, 0, nil, err
		}
		return c, id, func(error) { c.Close() }, nil
	}
	s.pinMu.Lock()
	if s.pinned == nil {
		pc, err := s.db.Conn(ctx)
		if err != nil {
			s.pinMu.Unlock()
			return nil, 0, nil, err
		}
		if err := pc.QueryRowContext(ctx, "SELECT "+s.serverIdent()).Scan(&s.pinnedServer); err != nil {
			pc.Close()
			s.pinMu.Unlock()
			return nil, 0, nil, err
		}
		if err := pc.QueryRowContext(ctx, idSQL).Scan(&s.pinnedID); err != nil {
			pc.Close()
			s.pinMu.Unlock()
			return nil, 0, nil, err
		}
		s.pinned = pc
	}
	c, id = s.pinned, s.pinnedID
	return c, id, func(err error) {
		// A broken connection is replaced next time (any open transaction
		// is gone with it, as in any client).
		if err != nil && isBadConn(err) && s.pinned != nil {
			s.pinned.Close()
			s.pinned = nil
		}
		s.pinMu.Unlock()
	}, nil
}

func (s *Session) run(ctx context.Context, stmt string, sink RowSink, pin bool) (res Result, err error) {
	if len(Split(s.info.DialectOf(), stmt)) > 1 {
		return Result{}, ErrMultipleStatements
	}
	// A sink that fails (e.g. a closed pipe) stops the query server-side
	// too, instead of draining the rest of the result.
	ctx, stopQuery := context.WithCancel(ctx)
	defer stopQuery()
	var sinkErr error
	if sink != nil {
		inner := sink
		sink = sinkFunc{inner.Columns, func(row []Value) error {
			if err := inner.Row(row); err != nil {
				sinkErr = err
				stopQuery()
				return err
			}
			return nil
		}}
	}
	conn, id, release, err := s.conn(ctx, pin)
	if err != nil {
		return Result{}, err
	}
	defer func() { release(err) }()
	skipUse := false
	if pin {
		eff := Effect(s.info.DialectOf(), stmt)
		open, failed := s.txPeek()
		autoBegun := false
		if s.manual.Load() && !open && eff == EffWrite {
			_, berr := conn.ExecContext(ctx, "BEGIN")
			s.log.add("BEGIN", 0, berr)
			if berr != nil {
				return Result{}, berr
			}
			autoBegun = true
			s.txSet(true, false, "")
		}
		defer func() {
			if autoBegun && err != nil && !isBadConn(err) {
				_, rerr := conn.ExecContext(context.Background(), "ROLLBACK")
				s.log.add("ROLLBACK", 0, rerr)
				s.txSet(false, false, "")
				// A FATAL error (the backend was terminated) closes the
				// connection without a driver-level bad-connection error.
				if rerr != nil && s.pinned != nil && (isBadConn(rerr) || s.isPG() && pgClosed(conn)) {
					discard(s.pinned)
					s.pinned = nil
				}
				return
			}
			if s.afterStmt(conn, eff, stmt, res.Affected, err) && s.pinned != nil {
				discard(s.pinned)
				s.pinned = nil
			}
		}()
		// Postgres refuses everything in a failed transaction, the
		// search_path too; let the statement itself say so.
		skipUse = failed
	}
	killSQL := "KILL QUERY %d"
	if s.isPG() {
		killSQL = "SELECT pg_cancel_backend(%d)"
	}
	s.mu.Lock()
	useDB := s.use
	s.mu.Unlock()
	if use := s.useSQL(); use != "" && !skipUse {
		if _, err := conn.ExecContext(ctx, use); err != nil {
			return Result{}, err
		}
	}
	defer func() { res.Database = useDB }()
	if s.isSQLite() {
		res, err = s.sqliteRun(ctx, conn, stmt, sink)
		if sinkErr != nil {
			return res, sinkErr // the sink stopped it, not the user
		}
		return res, err
	}
	done := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(done) }) }
	defer finish()
	killed := false
	var mu sync.Mutex
	go func() {
		select {
		case <-done:
		case <-ctx.Done():
			mu.Lock()
			killed = true
			mu.Unlock()
			kctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s.db.ExecContext(kctx, fmt.Sprintf(killSQL, id))
			s.log.add(fmt.Sprintf(killSQL, id), 0, nil)
		}
	}()
	// The statement itself runs without ctx: cancellation goes through KILL
	// so the connection stays usable and the server actually stops.
	bg := context.Background()
	if returnsRows(stmt) {
		rows, err := conn.QueryContext(bg, stmt)
		if err == nil {
			res.HasRows = true
			if sink == nil {
				res.Columns, res.Rows, res.Truncated, err = s.scanLimited(rows, MaxResultRows)
			} else if res.Columns, err = rows.Columns(); err == nil {
				if err = sink.Columns(res.Columns); err == nil {
					_, err = s.scanEach(rows, sink.Row)
				}
			}
			rows.Close()
		}
		if sinkErr != nil {
			return res, sinkErr
		}
		if err != nil {
			return res, cancelErr(err, &mu, &killed)
		}
	} else {
		r, err := conn.ExecContext(bg, stmt)
		if err != nil {
			return res, cancelErr(err, &mu, &killed)
		}
		res.Affected, _ = r.RowsAffected()
		res.LastInsertID, _ = r.LastInsertId()
	}
	finish()
	// Some statements (e.g. SLEEP) return normally when killed.
	mu.Lock()
	defer mu.Unlock()
	if killed {
		return res, ErrCancelled
	}
	return res, nil
}

func cancelErr(err error, mu *sync.Mutex, killed *bool) error {
	mu.Lock()
	defer mu.Unlock()
	var me *mysql.MySQLError
	if *killed || (errors.As(err, &me) && me.Number == 1317) || pgCancelled(err) {
		return ErrCancelled
	}
	return err
}

// RunAll runs every statement in src in order, stopping at the first error.
// It returns one result per statement that ran (plus the failing one).
func (s *Session) RunAll(ctx context.Context, src string) ([]Result, error) {
	var out []Result
	for i, st := range Split(s.info.DialectOf(), src) {
		if ctx.Err() != nil {
			return out, ErrCancelled // cancelled between statements
		}
		r, err := s.Run(ctx, st.Text)
		if err != nil {
			return out, fmt.Errorf("statement %d: %w", i+1, err)
		}
		out = append(out, r)
	}
	return out, nil
}

// ---- command log ----

type LogEntry struct {
	At   time.Time
	SQL  string
	Took time.Duration
	Err  string
}

type cmdLog struct {
	mu      sync.Mutex
	entries []LogEntry
}

const maxLog = 500

func (l *cmdLog) add(sql string, took time.Duration, err error) {
	if l == nil {
		return
	}
	e := LogEntry{At: time.Now(), SQL: strings.TrimSpace(sql), Took: took}
	if err != nil {
		e.Err = err.Error()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, e)
	if len(l.entries) > maxLog {
		l.entries = l.entries[len(l.entries)-maxLog:]
	}
}

// Log returns a copy of the command log, oldest first.
func (s *Session) Log() []LogEntry {
	s.log.mu.Lock()
	defer s.log.mu.Unlock()
	return append([]LogEntry(nil), s.log.entries...)
}

type sinkFunc struct {
	cols func([]string) error
	row  func([]Value) error
}

func (f sinkFunc) Columns(n []string) error { return f.cols(n) }
func (f sinkFunc) Row(r []Value) error      { return f.row(r) }
