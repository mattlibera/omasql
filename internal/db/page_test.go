package db

import (
	"reflect"
	"testing"
)

func TestQuoteIdent(t *testing.T) {
	for in, want := range map[string]string{"users": "`users`", "we`ird name": "`we``ird name`", "select": "`select`", "山田": "`山田`"} {
		if got := QuoteIdent(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

var userCols = []Column{{Name: "id", PK: true}, {Name: "email"}}
var sortCols = []Column{{Name: "id", PK: true}, {Name: "name"}, {Name: "note", Nullable: true}}
var itemCols = []Column{{Name: "order_id", PK: true}, {Name: "line", PK: true}, {Name: "sku"}}

func TestBuildPageQuery(t *testing.T) {
	cases := []struct {
		name string
		req  PageRequest
		sql  string
		args []any
	}{
		{"keyset first", PageRequest{DB: "f", Table: "users", Columns: userCols, Limit: 100},
			"SELECT `id`, `email` FROM `f`.`users` ORDER BY `id` LIMIT 101", nil},
		{"keyset composite after", PageRequest{DB: "f", Table: "order_items", Columns: itemCols, Limit: 50,
			After: []Value{{Raw: []byte("1012")}, {Raw: []byte("3")}}},
			"SELECT `order_id`, `line`, `sku` FROM `f`.`order_items` WHERE (`order_id`, `line`) > (?, ?) ORDER BY `order_id`, `line` LIMIT 51",
			[]any{"1012", "3"}},
		{"last", PageRequest{DB: "f", Table: "users", Columns: userCols, Limit: 100, Last: true},
			"SELECT `id`, `email` FROM `f`.`users` ORDER BY `id` DESC LIMIT 101", nil},
		{"before", PageRequest{DB: "f", Table: "users", Columns: userCols, Limit: 100, Before: []Value{{Raw: []byte("151")}}},
			"SELECT `id`, `email` FROM `f`.`users` WHERE (`id`) < (?) ORDER BY `id` DESC LIMIT 101", []any{"151"}},
		{"where", PageRequest{DB: "f", Table: "users", Columns: userCols, Limit: 10, Where: "email like '%x' -- hi", After: []Value{{Raw: []byte("5")}}},
			"SELECT `id`, `email` FROM `f`.`users` WHERE (\nemail like '%x' -- hi\n) AND (`id`) > (?) ORDER BY `id` LIMIT 11", []any{"5"}},
		{"sort asc next", PageRequest{DB: "f", Table: "u", Columns: sortCols, Limit: 10, Sort: "name", After: []Value{{Raw: []byte("bob")}, {Raw: []byte("7")}}},
			"SELECT `id`, `name`, `note` FROM `f`.`u` WHERE (`name`, `id`) > (?, ?) ORDER BY `name`, `id` LIMIT 11", []any{"bob", "7"}},
		{"sort desc next", PageRequest{DB: "f", Table: "u", Columns: sortCols, Limit: 10, Sort: "name", Desc: true, After: []Value{{Raw: []byte("bob")}, {Raw: []byte("7")}}},
			"SELECT `id`, `name`, `note` FROM `f`.`u` WHERE (`name`, `id`) < (?, ?) ORDER BY `name` DESC, `id` DESC LIMIT 11", []any{"bob", "7"}},
		{"sort desc prev", PageRequest{DB: "f", Table: "u", Columns: sortCols, Limit: 10, Sort: "name", Desc: true, Before: []Value{{Raw: []byte("bob")}, {Raw: []byte("7")}}},
			"SELECT `id`, `name`, `note` FROM `f`.`u` WHERE (`name`, `id`) > (?, ?) ORDER BY `name`, `id` LIMIT 11", []any{"bob", "7"}},
		{"sort desc last", PageRequest{DB: "f", Table: "u", Columns: sortCols, Limit: 10, Sort: "name", Desc: true, Last: true},
			"SELECT `id`, `name`, `note` FROM `f`.`u` ORDER BY `name`, `id` LIMIT 11", nil},
		{"sort pk desc", PageRequest{DB: "f", Table: "u", Columns: sortCols, Limit: 10, Sort: "id", Desc: true},
			"SELECT `id`, `name`, `note` FROM `f`.`u` ORDER BY `id` DESC LIMIT 11", nil},
		{"sort nullable falls back to offset", PageRequest{DB: "f", Table: "u", Columns: sortCols, Limit: 10, Sort: "note", Offset: 20},
			"SELECT `id`, `name`, `note` FROM `f`.`u` ORDER BY `note`, `id` LIMIT 11 OFFSET 20", nil},
		{"no pk", PageRequest{DB: "f", Table: "log", Columns: []Column{{Name: "msg"}}, Limit: 20, Offset: 40},
			"SELECT `msg` FROM `f`.`log` LIMIT 21 OFFSET 40", nil},
	}
	for _, c := range cases {
		sql, args := BuildPageQuery(MySQL, c.req)
		if sql != c.sql || !reflect.DeepEqual(args, c.args) {
			t.Errorf("%s:\n got %s %v\nwant %s %v", c.name, sql, args, c.sql, c.args)
		}
	}
}

func TestKeyValues(t *testing.T) {
	r := PageRequest{Columns: sortCols, Sort: "name"}
	row := []Value{{Raw: []byte("7")}, {Raw: []byte("bob")}, {Null: true}}
	got := KeyValues(r, row)
	if len(got) != 2 || string(got[0].Raw) != "bob" || string(got[1].Raw) != "7" {
		t.Fatal(got)
	}
	if _, ks := KeyColumns(PageRequest{Columns: []Column{{Name: "a"}}, Sort: "a"}); ks {
		t.Fatal("no pk: no keyset")
	}
}

func TestKeysetUnsafeTypes(t *testing.T) {
	cols := []Column{{Name: "id", Type: "int", PK: true}, {Name: "f", Type: "float"}, {Name: "e", Type: "enum('z','a')"}, {Name: "n", Type: "decimal(10,2)"}}
	for sort, want := range map[string]bool{"": true, "f": false, "e": false, "n": true} {
		if _, ks := KeyColumns(PageRequest{Columns: cols, Sort: sort}); ks != want {
			t.Errorf("sort %q: keyset %v", sort, ks)
		}
	}
	if _, ks := KeyColumns(PageRequest{Columns: []Column{{Name: "f", Type: "double", PK: true}}}); ks {
		t.Error("float PK")
	}
}
