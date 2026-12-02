package db

import (
	"strings"
	"testing"
)

func TestSplitStatements(t *testing.T) {
	src := "select 1;\n-- a; comment\nselect 'a;b', `c;d`, \"e;\"\"f\";\n/* x; */ update t set a=1 where id=2;\n\n  ;"
	got := SplitStatements(src)
	want := []string{"select 1", "-- a; comment\nselect 'a;b', `c;d`, \"e;\"\"f\"", "/* x; */ update t set a=1 where id=2"}
	if len(got) != len(want) {
		t.Fatalf("got %d stmts: %#v", len(got), got)
	}
	for i := range want {
		if got[i].Text != want[i] {
			t.Errorf("%d: %q", i, got[i].Text)
		}
	}
	if s, _ := StatementAt(src, 3); s.Text != "select 1" {
		t.Error("at 3:", s.Text)
	}
	if s, _ := StatementAt(src, len(src)); s.Text != want[2] {
		t.Error("at end should pick the last statement:", s.Text)
	}
	if got := SplitStatements("-- just a comment\n"); len(got) != 0 {
		t.Error("comment-only buffer", got)
	}
}

func TestClassify(t *testing.T) {
	cases := map[string]StmtKind{
		"select * from t":                      KindRead,
		"  -- hi\n SHOW TABLES":                KindRead,
		"update t set a = 1 where id = 3":      KindWrite,
		"update t set a = 'where'":             KindDestructive,
		"DELETE FROM t":                        KindDestructive,
		"delete from t where id in (1,2)":      KindWrite,
		"drop table t":                         KindDestructive,
		"truncate t":                           KindDestructive,
		"alter table t add c int":              KindDestructive,
		"insert into t values (1)":             KindWrite,
		"with x as (select 1) delete from t":   KindDestructive,
		"with x as (select 1) select * from x": KindRead,
		"/* note */ delete from t where a = 1": KindWrite,
		// Review findings: a WHERE only in a subquery doesn't count.
		"UPDATE users SET plan = (SELECT id FROM plans WHERE name='free')":   KindDestructive,
		"update t set a = 1 where id in (select id from u)":                  KindWrite,
		"delete from t where a = (select max(a) from t)":                     KindWrite,
		"EXPLAIN ANALYZE DELETE FROM users":                                  KindDestructive,
		"explain (analyze, buffers) update t set a = 1 where id = 1":         KindWrite,
		"explain delete from t":                                              KindRead,
		"analyze delete from t":                                              KindDestructive,
		"analyze table t":                                                    KindWrite,
		"/*!50000 DROP TABLE users */":                                       KindDestructive,
		"with s as (select 1) insert into t select * from s returning *":     KindWrite,
		"with d as (delete from t returning *) select * from d":              KindDestructive,
		"with d as (delete from t where id = 1 returning *) select * from d": KindWrite,
		"select * from t where id in (select id from (select 1 as id) x)":    KindRead,
		"create or replace table t (a int)":                                  KindDestructive,
		"(select 1) union (select 2)":                                        KindRead,
	}
	for sql, want := range cases {
		if got, why := Classify(sql); got != want {
			t.Errorf("%q: got %v (%s) want %v", sql, got, why, want)
		}
	}
}

func TestSplitPostgres(t *testing.T) {
	src := `CREATE FUNCTION f() RETURNS int LANGUAGE plpgsql AS $$ BEGIN RETURN 1; END $$;
SELECT 'C:\' AS path; SELECT E'it\'s;' AS e;
SELECT $tag$ ; $$ ; $tag$; SELECT $1::int; SELECT 5 # 3; -- tail ; comment
SELECT "a;b" FROM t`
	var got []string
	for _, s := range Split(Postgres, src) {
		got = append(got, s.Text)
	}
	if len(got) != 7 || !strings.HasSuffix(got[0], "END $$") || got[1] != `SELECT 'C:\' AS path` ||
		got[2] != `SELECT E'it\'s;' AS e` || got[3] != `SELECT $tag$ ; $$ ; $tag$` || got[5] != "SELECT 5 # 3" {
		t.Fatalf("%d %q", len(got), got)
	}
	// The same buffer split as MySQL treats # as a comment.
	if n := len(SplitStatements("SELECT 1 # ; not a statement\n")); n != 1 {
		t.Fatal(n)
	}
}

func TestReturnsRows(t *testing.T) {
	for sql, want := range map[string]bool{"insert into t values (1) returning id": true, "insert into t values (1)": false,
		"delete from t where a = 1 RETURNING *": true, "(select 1)": true, "update t set a = 'returning' where id = 1": false} {
		if returnsRows(sql) != want {
			t.Errorf("%q", sql)
		}
	}
}
