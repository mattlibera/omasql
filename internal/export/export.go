// Package export streams result sets to files and stdout in table, csv,
// tsv, json, jsonl and SQL INSERT form.
package export

import (
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"github.com/mattlibera/omasql/internal/db"
)

// Writer streams one result set in a format. NULL stays distinct from
// the string 'NULL': csv/tsv write nullText (default \N, as LOAD DATA and
// COPY read it), json writes null, and the table quotes a literal 'NULL'.
type Writer struct {
	w        io.Writer
	format   string
	nullText string
	cols     []string
	n        int
	csv      *csv.Writer
	tab      *tabwriter.Writer

	// sql format
	dialect db.Dialect
	table   string
	batch   []string
}

// InsertBatch is how many rows go into one INSERT statement.
const InsertBatch = 100

// Formats lists the supported formats.
var Formats = []string{"table", "csv", "tsv", "json", "jsonl", "sql"}

// SQL makes w write INSERT statements into table (already qualified as
// wanted, unquoted) using d's quoting. Use with format "sql".
func (r *Writer) SQL(d db.Dialect, table string) *Writer {
	r.dialect, r.table = d, table
	return r
}

// Count is the number of rows written so far.
func (r *Writer) Count() int { return r.n }

func New(w io.Writer, format, nullText string) (*Writer, error) {
	switch format {
	case "table", "csv", "tsv", "json", "jsonl", "sql":
	default:
		return nil, fmt.Errorf("unknown format %q (want %s)", format, strings.Join(Formats, ", "))
	}
	return &Writer{w: w, format: format, nullText: nullText, dialect: db.MySQL, table: "export"}, nil
}

func (r *Writer) text(v db.Value) string {
	if v.Null {
		return r.nullText
	}
	if v.Binary {
		return fmt.Sprintf("0x%x", v.Raw)
	}
	return string(v.Raw)
}

func (r *Writer) Columns(names []string) error {
	r.cols = names
	switch r.format {
	case "csv", "tsv":
		r.csv = csv.NewWriter(r.w)
		if r.format == "tsv" {
			r.csv.Comma = '\t'
		}
		return r.csv.Write(names)
	case "table":
		r.tab = tabwriter.NewWriter(r.w, 0, 2, 2, ' ', 0)
		_, err := fmt.Fprintln(r.tab, strings.Join(names, "\t"))
		return err
	case "json":
		_, err := io.WriteString(r.w, "[")
		return err
	}
	return nil
}

func (r *Writer) Row(row []db.Value) error {
	r.n++
	switch r.format {
	case "sql":
		lits := make([]string, len(row))
		for i, v := range row {
			lits[i] = r.dialect.QuoteLiteral(v)
		}
		r.batch = append(r.batch, "("+strings.Join(lits, ", ")+")")
		if len(r.batch) >= InsertBatch {
			return r.flushInsert()
		}
		return nil
	case "csv", "tsv":
		rec := make([]string, len(row))
		for i, v := range row {
			rec[i] = r.text(v)
		}
		if err := r.csv.Write(rec); err != nil {
			return err
		}
		if r.n%1000 == 0 { // surface a closed pipe promptly
			r.csv.Flush()
			return r.csv.Error()
		}
		return nil
	case "table":
		rec := make([]string, len(row))
		for i, v := range row {
			rec[i] = cellText(v)
			if !v.Null && !v.Binary && strings.EqualFold(string(v.Raw), "null") {
				rec[i] = "'" + string(v.Raw) + "'"
			}
		}
		_, err := fmt.Fprintln(r.tab, strings.Join(rec, "\t"))
		return err
	}
	// json / jsonl: an object with keys in column order.
	var b strings.Builder
	if r.format == "json" {
		if r.n > 1 {
			b.WriteString(",")
		}
		b.WriteString("\n  ")
	}
	b.WriteString("{")
	for i, v := range row {
		if i > 0 {
			b.WriteString(", ")
		}
		k, _ := json.Marshal(r.cols[i])
		b.Write(k)
		b.WriteString(": ")
		if v.Null {
			b.WriteString("null")
		} else {
			val, _ := json.Marshal(r.text(v))
			b.Write(val)
		}
	}
	b.WriteString("}")
	if r.format == "jsonl" {
		b.WriteString("\n")
	}
	_, err := io.WriteString(r.w, b.String())
	return err
}

func (r *Writer) flushInsert() error {
	if len(r.batch) == 0 {
		return nil
	}
	names := make([]string, len(r.cols))
	for i, c := range r.cols {
		names[i] = r.dialect.QuoteIdent(c)
	}
	_, err := fmt.Fprintf(r.w, "INSERT INTO %s (%s) VALUES\n  %s;\n", r.dialect.QuoteIdent(r.table), strings.Join(names, ", "), strings.Join(r.batch, ",\n  "))
	r.batch = r.batch[:0]
	return err
}

// End finishes the result set.
func (r *Writer) End() error {
	switch r.format {
	case "sql":
		return r.flushInsert()
	case "csv", "tsv":
		r.csv.Flush()
		return r.csv.Error()
	case "table":
		return r.tab.Flush()
	case "json":
		end := "\n]\n"
		if r.n == 0 {
			end = "]\n"
		}
		_, err := io.WriteString(r.w, end)
		return err
	}
	return nil
}

// cellText is a single-line rendering for the aligned table format.
func cellText(v db.Value) string {
	switch {
	case v.Null:
		return "NULL"
	case v.Binary || !utf8.Valid(v.Raw):
		if len(v.Raw) > 64 {
			return fmt.Sprintf("<blob %d bytes>", len(v.Raw))
		}
		return "0x" + hex.EncodeToString(v.Raw)
	}
	return strings.NewReplacer("\r\n", "↵", "\n", "↵", "\r", "↵", "\t", "→").Replace(string(v.Raw))
}
