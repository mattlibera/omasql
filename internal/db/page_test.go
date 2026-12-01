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
		{"no pk", PageRequest{DB: "f", Table: "log", Columns: []Column{{Name: "msg"}}, Limit: 20, Offset: 40},
			"SELECT `msg` FROM `f`.`log` LIMIT 21 OFFSET 40", nil},
	}
	for _, c := range cases {
		sql, args := BuildPageQuery(c.req)
		if sql != c.sql || !reflect.DeepEqual(args, c.args) {
			t.Errorf("%s:\n got %s %v\nwant %s %v", c.name, sql, args, c.sql, c.args)
		}
	}
}
