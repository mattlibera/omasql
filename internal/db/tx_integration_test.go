//go:build integration

package db

import (
	"context"
	"errors"
	"testing"
)

// The editor's statements share a connection: a transaction opened with
// one Run is still open in the next, and isn't committed by anything else.
func testEditorTransaction(t *testing.T, s *Session, table, create string) {
	ctx := context.Background()
	s.DB().ExecContext(ctx, "DROP TABLE IF EXISTS "+table)
	if _, err := s.DB().ExecContext(ctx, create); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB().Exec("DROP TABLE IF EXISTS " + table) })
	count := func() (n int) {
		s.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n)
		return n
	}
	for _, q := range []string{"BEGIN", "INSERT INTO " + table + " VALUES (1)"} {
		if _, err := s.Run(ctx, q); err != nil {
			t.Fatal(q, err)
		}
	}
	// Another connection doesn't see it yet; a staged-edit commit on its
	// own transaction doesn't commit it either.
	if count() != 0 {
		t.Fatal("uncommitted row visible elsewhere")
	}
	if err := s.ApplyChanges(ctx, []Statement{{SQL: "INSERT INTO " + table + " VALUES (2)", Kind: ChangeInsert}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	r, err := s.Run(ctx, "SELECT COUNT(*) FROM "+table)
	if err != nil || string(r.Rows[0][0].Raw) != "1" {
		t.Fatalf("after rollback: %v %v", r.Rows, err)
	}
	if _, err := s.Run(ctx, "SELECT 1; DELETE FROM "+table); !errors.Is(err, ErrMultipleStatements) || count() != 1 {
		t.Fatalf("multi-statement: %v (count %d)", err, count())
	}
}

func TestEditorTransaction(t *testing.T) {
	for _, sv := range servers {
		t.Run(sv.name, func(t *testing.T) {
			testEditorTransaction(t, open(t, sv, "local"), "fixture.rv_tx", "CREATE TABLE fixture.rv_tx (id int PRIMARY KEY)")
		})
	}
	t.Run("postgres", func(t *testing.T) {
		testEditorTransaction(t, openPGTest(t, "local"), "public.rv_tx", "CREATE TABLE public.rv_tx (id int PRIMARY KEY)")
	})
}

func TestPGTimestamptzOffsetMinutes(t *testing.T) {
	ctx := context.Background()
	s := openPGTest(t, "local")
	if _, err := s.Run(ctx, "SET TimeZone = 'Asia/Kolkata'"); err != nil {
		t.Fatal(err)
	}
	r, err := s.Run(ctx, "SELECT '2024-01-01 10:00:00+05:30'::timestamptz AS t, ''::bytea AS b")
	if err != nil || string(r.Rows[0][0].Raw) != "2024-01-01 10:00:00+05:30" {
		t.Fatalf("%v %v", r.Rows, err)
	}
	// The displayed value round-trips, as does an empty binary literal.
	q := "SELECT " + Postgres.QuoteLiteral(r.Rows[0][0]) + "::timestamptz = '2024-01-01 04:30:00Z', " + Postgres.QuoteLiteral(r.Rows[0][1]) + " = ''::bytea"
	if r, err := s.Run(ctx, q); err != nil || string(r.Rows[0][0].Raw) != "t" || string(r.Rows[0][1].Raw) != "t" {
		t.Fatalf("%s: %v %v", q, r.Rows, err)
	}
}

func TestMySQLEmptyBinaryLiteral(t *testing.T) {
	s := open(t, servers[0], "local")
	q := "SELECT " + QuoteLiteral(Value{Binary: true}) + " = ''"
	if r, err := s.Run(context.Background(), q); err != nil || string(r.Rows[0][0].Raw) != "1" {
		t.Fatalf("%s: %v %v", q, r.Rows, err)
	}
}
