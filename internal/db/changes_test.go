package db

import (
	"reflect"
	"strings"
	"testing"
)

func v(s string) Value { return Value{Raw: []byte(s)} }

func TestBuildChanges(t *testing.T) {
	cols := []Column{{Name: "order_id", PK: true}, {Name: "line", PK: true}, {Name: "sku"}, {Name: "note"}}
	changes := []RowChange{
		{Kind: ChangeInsert, Set: map[int]Value{0: v("9"), 1: v("1"), 2: v("NEW"), 3: {Default: true}}},
		{Kind: ChangeUpdate, PK: []Value{v("1000"), v("2")}, Set: map[int]Value{2: v("it's"), 3: {Null: true}}},
		{Kind: ChangeDelete, PK: []Value{v("1001"), v("0")}},
	}
	got, err := BuildChanges(MySQL, "f", "order_items", cols, changes)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Kind != ChangeDelete || got[1].Kind != ChangeUpdate || got[2].Kind != ChangeInsert {
		t.Fatalf("order: %+v", got)
	}
	if got[0].SQL != "DELETE FROM `f`.`order_items` WHERE `order_id` = ? AND `line` = ? LIMIT 1" ||
		!reflect.DeepEqual(got[0].Args, []any{"1001", "0"}) {
		t.Errorf("delete: %s %v", got[0].SQL, got[0].Args)
	}
	if got[1].SQL != "UPDATE `f`.`order_items` SET `sku` = ?, `note` = ? WHERE `order_id` = ? AND `line` = ? LIMIT 1" ||
		!reflect.DeepEqual(got[1].Args, []any{"it's", nil, "1000", "2"}) {
		t.Errorf("update: %s %v", got[1].SQL, got[1].Args)
	}
	if !strings.Contains(got[1].Display, `'it\'s'`) || !strings.Contains(got[1].Display, "`note` = NULL") {
		t.Errorf("display: %s", got[1].Display)
	}
	if got[2].SQL != "INSERT INTO `f`.`order_items` (`order_id`, `line`, `sku`) VALUES (?, ?, ?)" {
		t.Errorf("insert: %s", got[2].SQL)
	}
	if _, err := BuildChanges(MySQL, "f", "log", []Column{{Name: "msg"}}, changes); err == nil {
		t.Error("no-PK table must be refused")
	}
}

func TestInsertAllDefaults(t *testing.T) {
	cols := []Column{{Name: "id", PK: true}}
	ch := []RowChange{{Kind: ChangeInsert, Set: map[int]Value{0: {Default: true}}}}
	for d, want := range map[Dialect]string{Postgres: `INSERT INTO "s"."t" DEFAULT VALUES`, MySQL: "INSERT INTO `s`.`t` () VALUES ()"} {
		st, err := BuildChanges(d, "s", "t", cols, ch)
		if err != nil || st[0].SQL != want {
			t.Fatalf("%v %v", st, err)
		}
	}
}
