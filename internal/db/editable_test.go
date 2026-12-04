package db

import (
	"slices"
	"testing"
)

func TestParseSource(t *testing.T) {
	ok := []struct {
		d             Dialect
		sql           string
		schema, table string
	}{
		{MySQL, "SELECT * FROM users", "", "users"},
		{MySQL, "select id, name from `shop`.`users` u where u.id in (select 1 from x join y) order by 1 limit 5", "shop", "users"},
		{MySQL, "SELECT u.* FROM users AS u WHERE name = 'a, FROM b JOIN c'", "", "users"},
		{MySQL, "SELECT id FROM users FOR UPDATE", "", "users"},
		{MySQL, "/* hi */ SELECT id -- x\n FROM users;", "", "users"},
		{Postgres, `SELECT * FROM Users`, "", "users"},
		{Postgres, `SELECT * FROM "Users" OFFSET 3 FETCH FIRST 2 ROWS ONLY`, "", "Users"},
		{Postgres, `SELECT * FROM public."T"`, "public", "T"},
	}
	for _, c := range ok {
		s, why := ParseSource(c.d, c.sql)
		if why != "" || s.Schema != c.schema || s.Table != c.table {
			t.Errorf("%q: got %q.%q, %q", c.sql, s.Schema, s.Table, why)
		}
	}
	bad := []string{
		"SELECT * FROM a JOIN b ON a.id = b.id",
		"SELECT * FROM a, b",
		"SELECT * FROM a LEFT JOIN b USING (id)",
		"SELECT a, count(*) FROM t GROUP BY a",
		"SELECT DISTINCT a FROM t",
		"SELECT a FROM t UNION SELECT a FROM u",
		"WITH x AS (SELECT 1) SELECT * FROM x",
		"SELECT * FROM (SELECT * FROM t) s",
		"SELECT 1",
		"SELECT a INTO @x FROM t",
		"UPDATE t SET a = 1",
		"SELECT * FROM t; SELECT 2",
		"SELECT * FROM t WINDOW w AS (ORDER BY a)",
	}
	for _, q := range bad {
		if _, why := ParseSource(MySQL, q); why == "" {
			t.Errorf("%q: should not be editable", q)
		}
	}
	// SQL the server reads differently from a naive tokenizer: each hides
	// a UNION (or a history clause) the server would run.
	tricky := []struct {
		d   Dialect
		sql string
	}{
		{MySQL, "SELECT id, name FROM t WHERE id=1--1 UNION SELECT id, name FROM u"},
		{MySQL, `SELECT id FROM t WHERE a = 'a\' UNION SELECT id FROM u -- '`},
		{MySQL, "SELECT * FROM t FOR SYSTEM_TIME ALL"},
		{Postgres, "SELECT id, name FROM t WHERE true /* /* */ ' */ UNION SELECT id, name FROM u -- '"},
		{Postgres, `SELECT id, name FROM t WHERE a = E'\'' UNION SELECT id, name FROM u WHERE b = ''`},
		{Postgres, "SELECT id FROM t WHERE a = 'x' /* union */ UNION ALL SELECT id FROM u"},
	}
	for _, c := range tricky {
		if _, why := ParseSource(c.d, c.sql); why == "" {
			t.Errorf("%q: should not be editable", c.sql)
		}
	}
	for _, q := range []string{"SELECT id FROM t FOR UPDATE", "SELECT id FROM t FOR SHARE", "SELECT id FROM t FOR NO KEY UPDATE", "SELECT id FROM t WHERE a = 1 -- note\n"} {
		if _, why := ParseSource(Postgres, q); why != "" {
			t.Errorf("%q: %s", q, why)
		}
	}
}

func TestSourceMap(t *testing.T) {
	cols := []Column{{Name: "id", PK: true}, {Name: "name"}, {Name: "email"}}
	cases := []struct {
		d      Dialect
		sql    string
		result []string
		want   []int
	}{
		{MySQL, "SELECT * FROM users", []string{"id", "name", "email"}, []int{0, 1, 2}},
		{MySQL, "SELECT email, ID FROM users", []string{"email", "ID"}, []int{2, 0}},
		{MySQL, "SELECT u.*, name FROM users u", []string{"id", "name", "email", "name"}, []int{0, 1, 2, -1}},
		{MySQL, "SELECT id, users.name, upper(email) FROM users", []string{"id", "name", "upper(email)"}, []int{0, 1, -1}},
		{MySQL, "SELECT id, name AS name FROM users", []string{"id", "name"}, []int{0, 1}},
		{MySQL, "SELECT id, name AS email, email AS name FROM users", []string{"id", "email", "name"}, []int{0, -1, -1}},
		{MySQL, "SELECT id, name n FROM users", []string{"id", "n"}, []int{0, -1}},
		{Postgres, `SELECT "id", Name FROM users`, []string{"id", "name"}, []int{0, 1}},
	}
	for _, c := range cases {
		s, why := ParseSource(c.d, c.sql)
		if why != "" {
			t.Fatalf("%q: %s", c.sql, why)
		}
		got, why := s.Map(c.d, cols, c.result)
		if why != "" || !slices.Equal(got, c.want) {
			t.Errorf("%q: got %v %q, want %v", c.sql, got, why, c.want)
		}
	}
	fail := []struct {
		sql    string
		result []string
	}{
		{"SELECT name FROM users", []string{"name"}},                 // no primary key
		{"SELECT id AS x, name FROM users", []string{"x", "name"}},   // key only aliased
		{"SELECT * FROM users", []string{"id", "name"}},              // count mismatch
		{"SELECT id, nope FROM users", []string{"id", "nope"}},       // unknown column
		{"SELECT * FROM users", []string{"id", "email", "name"}},     // names don't line up
		{"SELECT x.* FROM users u", []string{"id", "name", "email"}}, // other qualifier
		{"SELECT id, other.name FROM users", []string{"id", "name"}}, // other qualifier
	}
	for _, c := range fail {
		s, why := ParseSource(MySQL, c.sql)
		if why != "" {
			t.Fatalf("%q: %s", c.sql, why)
		}
		if got, why := s.Map(MySQL, cols, c.result); why == "" {
			t.Errorf("%q: should not map, got %v", c.sql, got)
		}
	}
	// Postgres: bare user / current_date are functions, not columns.
	acc := []Column{{Name: "user", PK: true}, {Name: "name"}}
	s0, _ := ParseSource(Postgres, `SELECT user, name FROM accounts`)
	if got, why := s0.Map(Postgres, acc, []string{"user", "name"}); why == "" {
		t.Errorf("bare user mapped to the column: %v", got)
	}
	s1, _ := ParseSource(MySQL, "SELECT id, current_date FROM users")
	if got, _ := s1.Map(MySQL, append(cols, Column{Name: "current_date"}), []string{"id", "current_date"}); len(got) == 2 && got[1] >= 0 {
		t.Errorf("current_date mapped to a column: %v", got)
	}
	// Postgres: case matters for quoted names.
	s, _ := ParseSource(Postgres, `SELECT "ID", name FROM users`)
	if _, why := s.Map(Postgres, cols, []string{"ID", "name"}); why == "" {
		t.Error(`"ID" must not match column id on Postgres`)
	}
}
