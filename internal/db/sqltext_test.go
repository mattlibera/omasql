package db

import "testing"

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
	}
	for sql, want := range cases {
		if got, why := Classify(sql); got != want {
			t.Errorf("%q: got %v (%s) want %v", sql, got, why, want)
		}
	}
}
