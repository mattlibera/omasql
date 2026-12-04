package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Processes lists server threads, longest-running first.
func (s *Session) Processes(ctx context.Context) (Result, error) {
	if s.isSQLite() {
		return Result{}, errNoServer
	}
	start := time.Now()
	var rows *sql.Rows
	var err error
	if s.isPG() {
		rows, err = s.pgProcesses(ctx)
	} else {
		rows, err = s.query(ctx, `SELECT ID, USER, HOST, DB, COMMAND, TIME, STATE, INFO
		FROM information_schema.PROCESSLIST WHERE COMMAND <> 'Daemon' ORDER BY TIME DESC, ID`)
	}
	if err != nil {
		return Result{}, err
	}
	defer rows.Close()
	r := Result{HasRows: true}
	r.Columns, r.Rows, r.Truncated, err = s.scanLimited(rows, MaxResultRows)
	r.Took = time.Since(start)
	return r, err
}

// Kill stops a thread's current statement, or the whole connection.
var errNoServer = errors.New("SQLite has no server processes: it's a file")

func (s *Session) Kill(ctx context.Context, id int64, connection bool) error {
	if s.isSQLite() {
		return errNoServer
	}
	q := fmt.Sprintf("KILL QUERY %d", id)
	if connection {
		q = fmt.Sprintf("KILL %d", id)
	}
	if s.isPG() {
		q = pgKillSQL(id, connection)
	}
	start := time.Now()
	_, err := s.db.ExecContext(ctx, q)
	s.log.add(q, time.Since(start), err)
	return err
}
