package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/export"
	"github.com/mattlibera/omasql/internal/importer"
)

func write(t *testing.T, format string, cols []string, rows ...[]db.Value) string {
	t.Helper()
	var b strings.Builder
	w, err := export.New(&b, format, `\N`)
	if err != nil {
		t.Fatal(err)
	}
	w.Columns(cols)
	for _, r := range rows {
		if err := w.Row(r); err != nil {
			t.Fatal(err)
		}
	}
	w.End()
	return b.String()
}

func TestRowWriterKeepsNullDistinct(t *testing.T) {
	row := []db.Value{{Null: true}, {Raw: []byte("NULL")}}
	if got := write(t, "table", []string{"a", "b"}, row); !strings.Contains(got, "NULL  'NULL'") {
		t.Fatalf("table: %q", got)
	}
	if got := write(t, "csv", []string{"a", "b"}, row); got != "a,b\n\\N,NULL\n" {
		t.Fatalf("csv: %q", got)
	}
	if got := write(t, "json", []string{"b", "a"}, row, row); got != "[\n  {\"b\": null, \"a\": \"NULL\"},\n  {\"b\": null, \"a\": \"NULL\"}\n]\n" {
		t.Fatalf("json (column order kept): %q", got)
	}
	if got := write(t, "json", []string{"a"}); got != "[]\n" {
		t.Fatalf("empty json: %q", got)
	}
	if got := write(t, "jsonl", []string{"a"}, []db.Value{{Raw: []byte("x")}}); got != "{\"a\": \"x\"}\n" {
		t.Fatalf("jsonl: %q", got)
	}
	if _, err := export.New(nil, "xml", ""); err == nil {
		t.Fatal("unknown format")
	}
}

func TestOpenDumpSniffs(t *testing.T) {
	dir := t.TempDir()
	plain := dir + "/a.sql"
	os.WriteFile(plain, []byte("SELECT 1;\n"), 0o600)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("PGDMP\x01\x0e rest"))
	zw.Close()
	packed := dir + "/b.dump.gz"
	os.WriteFile(packed, gz.Bytes(), 0o600)

	in, err := openDump(plain)
	if err != nil || in.gz || in.custom || in.size != 10 {
		t.Fatalf("%+v %v", in, err)
	}
	b, _ := io.ReadAll(in.r)
	if string(b) != "SELECT 1;\n" || in.read.Load() != 10 {
		t.Fatalf("%q %d", b, in.read.Load())
	}
	in, err = openDump(packed)
	if err != nil || !in.gz || !in.custom {
		t.Fatalf("%+v %v", in, err)
	}
	if b, _ := io.ReadAll(in.r); !strings.HasPrefix(string(b), "PGDMP") {
		t.Fatalf("%q", b)
	}
}

func TestDescribeImport(t *testing.T) {
	m := importer.Mapping{Columns: []string{"id", "name"}, Fields: []int{0, 2}, Skipped: []string{"field 2"}, Defaulted: []string{"created_at"}}
	first := []importer.Field{{Text: "1"}, {Text: "x"}, {Null: true}}
	got := describeImport("u.csv", importFlags{format: "csv", truncate: true}, "shop.users", []string{"ID", "junk", "Name"}, m, first)
	for _, want := range []string{"Import u.csv (csv) into shop.users", "  id   ← ID  e.g. \"1\"", "  name ← Name  e.g. NULL",
		"skipped: field 2", "left to defaults: created_at", "will be deleted first"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in\n%s", want, got)
		}
	}
}
