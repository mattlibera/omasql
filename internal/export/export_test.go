package export

import (
	"strings"
	"testing"

	"github.com/mattlibera/omasql/internal/db"
)

func TestSQLInserts(t *testing.T) {
	var b strings.Builder
	w, _ := New(&b, "sql", "")
	w.SQL(db.Postgres, "users")
	w.Columns([]string{"id", "name"})
	for i := 0; i < InsertBatch+1; i++ {
		w.Row([]db.Value{{Raw: []byte("1")}, {Raw: []byte("it's")}})
	}
	w.Row([]db.Value{{Raw: []byte("2")}, {Null: true}})
	w.End()
	got := b.String()
	if strings.Count(got, `INSERT INTO "users" ("id", "name") VALUES`) != 2 || !strings.Contains(got, "('1', 'it''s')") ||
		!strings.HasSuffix(got, "('1', 'it''s'),\n  ('2', NULL);\n") || w.Count() != InsertBatch+2 {
		t.Fatalf("%s", got[len(got)-200:])
	}
}
