package db

import (
	"context"
	"fmt"
	"time"
)

// Processes lists server threads, longest-running first.
func (s *Session) Processes(ctx context.Context) (Result, error) {
	start := time.Now()
	rows, err := s.query(ctx, `SELECT ID, USER, HOST, DB, COMMAND, TIME, STATE, INFO
		FROM information_schema.PROCESSLIST WHERE COMMAND <> 'Daemon' ORDER BY TIME DESC, ID`)
	if err != nil {
		return Result{}, err
	}
	defer rows.Close()
	r := Result{HasRows: true}
	r.Columns, r.Rows, r.Truncated, err = scanLimited(rows, MaxResultRows)
	r.Took = time.Since(start)
	return r, err
}

// Kill stops a thread's current statement, or the whole connection.
func (s *Session) Kill(ctx context.Context, id int64, connection bool) error {
	q := fmt.Sprintf("KILL QUERY %d", id)
	if connection {
		q = fmt.Sprintf("KILL %d", id)
	}
	start := time.Now()
	_, err := s.db.ExecContext(ctx, q)
	s.log.add(q, time.Since(start), err)
	return err
}
