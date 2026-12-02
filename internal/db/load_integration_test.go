//go:build integration

package db

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
)

// rowsOf feeds n generated rows to Load; bad makes row bad fail on the server.
func rowsOf(n, bad int) func() ([]any, error) {
	i := 0
	return func() ([]any, error) {
		if i == n {
			return nil, io.EOF
		}
		i++
		if i == bad {
			return []any{"not a number", "x", nil, nil}, nil
		}
		var note any = fmt.Sprintf("row %d", i)
		if i%3 == 0 {
			note = nil
		}
		return []any{fmt.Sprint(i), fmt.Sprintf("name-%d", i), note, []byte{0, byte(i)}}, nil
	}
}

func testLoad(t *testing.T, s *Session, table, create string) {
	ctx := context.Background()
	exec := func(q string) {
		if _, err := s.DB().ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec("DROP TABLE IF EXISTS " + table)
	exec(create)
	t.Cleanup(func() { s.DB().Exec("DROP TABLE IF EXISTS " + table) })
	cols := []string{"id", "name", "note", "data"}
	count := func() (n int) {
		s.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n)
		return n
	}

	var progress []int64
	n, err := s.Load(ctx, table, cols, rowsOf(1234, 0), LoadOptions{Progress: func(r int64) { progress = append(progress, r) }})
	if err != nil || n != 1234 || count() != 1234 {
		t.Fatalf("load: %d %v (count %d)", n, err, count())
	}
	if len(progress) != 3 || progress[2] != 1234 {
		t.Fatalf("progress %v", progress)
	}
	var note *string
	var data []byte
	s.DB().QueryRowContext(ctx, "SELECT note, data FROM "+table+" WHERE id = 3").Scan(&note, &data)
	if note != nil || len(data) != 2 || data[1] != 3 {
		t.Fatalf("row 3: %v %v", note, data)
	}

	// A bad row rolls everything back, truncate included.
	_, err = s.Load(ctx, table, cols, rowsOf(700, 650), LoadOptions{Truncate: true})
	if err == nil || !strings.Contains(err.Error(), "rows 501–700") || count() != 1234 {
		t.Fatalf("bad row: %v (count %d)", err, count())
	}
	if n, err := s.Load(ctx, table, cols, rowsOf(10, 0), LoadOptions{Truncate: true}); err != nil || n != 10 || count() != 10 {
		t.Fatalf("truncate: %v %d", err, count())
	}
}

func TestLoad(t *testing.T) {
	for _, sv := range servers {
		t.Run(sv.name, func(t *testing.T) {
			testLoad(t, open(t, sv, "local"), "fixture.load_t",
				"CREATE TABLE fixture.load_t (id int PRIMARY KEY, name varchar(20) NOT NULL, note text, data varbinary(8), created_at timestamp DEFAULT CURRENT_TIMESTAMP)")
		})
	}
	t.Run("postgres", func(t *testing.T) {
		testLoad(t, openPGTest(t, "local"), "public.load_t",
			"CREATE TABLE public.load_t (id int PRIMARY KEY, name varchar(20) NOT NULL, note text, data bytea, created_at timestamptz DEFAULT now())")
	})
}
