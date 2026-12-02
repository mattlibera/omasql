package db

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// LoadOptions tunes Load.
type LoadOptions struct {
	// Truncate deletes every existing row first, in the same transaction.
	Truncate bool
	// Progress is called after each committed batch with the rows so far.
	Progress func(rows int64)
}

// Load batch limits: rows per INSERT, bind parameters per INSERT (both
// servers cap at 65535) and argument bytes per INSERT (well under MySQL's
// default 64 MB max_allowed_packet).
const (
	loadMaxRows   = 500
	loadMaxParams = 10000
	loadMaxBytes  = 4 << 20
)

// Load inserts rows into table (already qualified and quoted) with
// multi-row INSERTs in one transaction: all rows land or none do. next
// returns one row of arguments per call (nil = NULL) and io.EOF at the end.
func (s *Session) Load(ctx context.Context, table string, cols []string, next func() ([]any, error), o LoadOptions) (int64, error) {
	if len(cols) == 0 {
		return 0, errors.New("no columns to insert")
	}
	d := s.info.DialectOf()
	start := time.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	s.log.add("BEGIN", 0, nil)
	fail := func(err error) (int64, error) {
		tx.Rollback()
		s.log.add("ROLLBACK", 0, nil)
		return 0, err
	}
	if o.Truncate {
		q := "DELETE FROM " + table
		t0 := time.Now()
		_, err := tx.ExecContext(ctx, q)
		s.log.add(q, time.Since(t0), err)
		if err != nil {
			return fail(err)
		}
	}
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = d.QuoteIdent(c)
	}
	head := "INSERT INTO " + table + " (" + strings.Join(quoted, ", ") + ") VALUES "
	perBatch := min(loadMaxRows, max(1, loadMaxParams/len(cols)))

	var done int64
	var args []any
	var b strings.Builder
	rows, size := 0, 0
	flush := func() error {
		if rows == 0 {
			return nil
		}
		t0 := time.Now()
		_, err := tx.ExecContext(ctx, b.String(), args...)
		s.log.add(fmt.Sprintf("%s… (%d rows)", head, rows), time.Since(t0), err)
		if err != nil {
			if rows == 1 {
				return fmt.Errorf("row %d: %w", done+1, err)
			}
			return fmt.Errorf("rows %d–%d: %w", done+1, done+int64(rows), err)
		}
		done += int64(rows)
		if o.Progress != nil {
			o.Progress(done)
		}
		b.Reset()
		args, rows, size = args[:0], 0, 0
		return nil
	}
	for {
		row, err := next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fail(err)
		}
		if len(row) != len(cols) {
			return fail(fmt.Errorf("row %d has %d values, want %d", done+int64(rows)+1, len(row), len(cols)))
		}
		if rows == 0 {
			b.WriteString(head)
		} else {
			b.WriteString(", ")
		}
		b.WriteByte('(')
		for i, v := range row {
			if i > 0 {
				b.WriteString(", ")
			}
			args = append(args, v)
			b.WriteString(d.Placeholder(len(args)))
			switch x := v.(type) {
			case string:
				size += len(x)
			case []byte:
				size += len(x)
			}
		}
		b.WriteByte(')')
		rows++
		if rows >= perBatch || size >= loadMaxBytes {
			if err := flush(); err != nil {
				return fail(err)
			}
		}
	}
	if err := flush(); err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		s.log.add("COMMIT", time.Since(start), err)
		return 0, err
	}
	s.log.add("COMMIT", time.Since(start), nil)
	return done, nil
}
