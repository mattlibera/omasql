package main

import (
	"strings"
	"testing"

	"omasql/internal/db"
)

func TestWriteResultKeepsNullDistinct(t *testing.T) {
	r := db.Result{Columns: []string{"a", "b"}, Rows: [][]db.Value{{{Null: true}, {Raw: []byte("NULL")}}}}
	var b strings.Builder
	writeResult(&b, "table", `\N`, r)
	if !strings.Contains(b.String(), "NULL  'NULL'") {
		t.Fatalf("table: %q", b.String())
	}
	b.Reset()
	writeResult(&b, "csv", `\N`, r)
	if b.String() != "a,b\n\\N,NULL\n" {
		t.Fatalf("csv: %q", b.String())
	}
	b.Reset()
	writeResult(&b, "json", `\N`, r)
	if !strings.Contains(b.String(), `"a": null`) || !strings.Contains(b.String(), `"b": "NULL"`) {
		t.Fatalf("json: %q", b.String())
	}
}
