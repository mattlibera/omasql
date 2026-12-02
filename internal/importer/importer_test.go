package importer

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/mattlibera/omasql/internal/db"
)

var users = []db.Column{{Name: "id", Type: "int", PK: true}, {Name: "Name", Type: "varchar(20)"}, {Name: "avatar", Type: "blob"},
	{Name: "active", Type: "tinyint(1)"}, {Name: "created_at", Type: "datetime"}}

func all(t *testing.T, r *Reader, m Mapping) [][]any {
	t.Helper()
	var out [][]any
	for {
		rec, err := r.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		a, err := m.Args(rec)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
}

func TestCSVHeaderMapping(t *testing.T) {
	src := "\xef\xbb\xbfID,name,avatar,active\n1,\"a, b\",0x6869,true\n2,\\N,,false\n"
	r, err := NewReader(strings.NewReader(src), Options{Format: "csv"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := Map(r, nil, users)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Columns, []string{"id", "Name", "avatar", "active"}) || !slices.Equal(m.Defaulted, []string{"created_at"}) {
		t.Fatalf("%+v", m)
	}
	rows := all(t, r, m)
	if len(rows) != 2 || rows[0][1] != "a, b" || string(rows[0][2].([]byte)) != "hi" || rows[0][3] != "1" ||
		rows[1][1] != nil || rows[1][2] != "" || rows[1][3] != "0" {
		t.Fatalf("%#v", rows)
	}
}

func TestEmptyNullAndNoHeader(t *testing.T) {
	r, _ := NewReader(strings.NewReader("1\t\n2\tx\n"), Options{Format: "tsv", NoHeader: true, EmptyNull: true})
	m, err := Map(r, nil, users)
	if err != nil || !slices.Equal(m.Columns, []string{"id", "Name"}) {
		t.Fatalf("%+v %v", m, err)
	}
	if rows := all(t, r, m); len(rows) != 2 || rows[0][1] != nil || rows[1][1] != "x" {
		t.Fatalf("%#v", rows)
	}
}

func TestMapErrors(t *testing.T) {
	r, _ := NewReader(strings.NewReader("id,nmae\n"), Options{})
	if _, err := Map(r, nil, users); err == nil || !strings.Contains(err.Error(), "nmae") {
		t.Fatal(err)
	}
	m, err := Map(r, []string{"id", "-"}, users)
	if err != nil || !slices.Equal(m.Columns, []string{"id"}) || len(m.Skipped) != 1 {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := Map(r, []string{"id", "ID"}, users); err == nil {
		t.Fatal("duplicate")
	}
	if _, err := Map(r, []string{"id"}, users); err == nil {
		t.Fatal("count")
	}
	r, _ = NewReader(strings.NewReader("a,b\n1,2,3\n"), Options{})
	if _, err := r.Next(); err == nil || !strings.Contains(err.Error(), "line 2 has 3 fields") {
		t.Fatal(err)
	}
	if _, err := NewReader(strings.NewReader(""), Options{}); err == nil {
		t.Fatal("empty")
	}
}

func TestJSONL(t *testing.T) {
	src := "{\"id\": 1, \"name\": \"x\", \"active\": true, \"created_at\": null}\n\n{\"id\": 2.5}\n{\"name\": {\"a\":[1]}}\n"
	r, err := NewReader(strings.NewReader(src), Options{Format: "jsonl"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := Map(r, nil, users)
	if err != nil {
		t.Fatal(err)
	}
	rows := all(t, r, m)
	want := [][]any{{"1", "x", "1", nil}, {"2.5", nil, nil, nil}, {nil, `{"a":[1]}`, nil, nil}}
	for i := range want {
		if !slices.Equal(rows[i], want[i]) {
			t.Fatalf("row %d: %#v", i, rows[i])
		}
	}
	r, _ = NewReader(strings.NewReader("{\"id\":1}\n{\"zz\":1}\n"), Options{Format: "jsonl"})
	r.Next()
	if _, err := r.Next(); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatal(err)
	}
}

func TestFormatFor(t *testing.T) {
	for p, f := range map[string]string{"a.CSV": "csv", "a.tsv.gz": "tsv", "x.ndjson": "jsonl", "x": "csv"} {
		if FormatFor(p) != f {
			t.Fatal(p)
		}
	}
}
