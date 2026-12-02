package db

import (
	"context"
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
}

// Run executes one statement on a dedicated connection. Cancelling ctx sends
// KILL QUERY for that connection so the server stops work too.
func (s *Session) Run(ctx context.Context, stmt string) (Result, error) {
	start := time.Now()
	res, err := s.run(ctx, stmt, nil)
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
	res, err := s.run(ctx, stmt, sink)
	res.SQL, res.Took = stmt, time.Since(start)
	s.log.add(stmt, res.Took, err)
	return res, err
}

func (s *Session) run(ctx context.Context, stmt string, sink RowSink) (Result, error) {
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
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return Result{}, err
	}
	defer conn.Close()
	var id int64
	idSQL, killSQL := "SELECT CONNECTION_ID()", "KILL QUERY %d"
	if s.isPG() {
		idSQL, killSQL = "SELECT pg_backend_pid()", "SELECT pg_cancel_backend(%d)"
	}
	if err := conn.QueryRowContext(ctx, idSQL).Scan(&id); err != nil {
		return Result{}, err
	}
	if use := s.useSQL(); use != "" {
		if _, err := conn.ExecContext(ctx, use); err != nil {
			return Result{}, err
		}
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
	var res Result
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
