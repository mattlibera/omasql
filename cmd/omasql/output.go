package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"omasql/internal/config"
	"omasql/internal/db"
	"omasql/internal/ui"
)

// rowWriter streams one result set in a format. NULL stays distinct from
// the string 'NULL': csv/tsv write nullText (default \N, as LOAD DATA and
// COPY read it), json writes null, and the table quotes a literal 'NULL'.
type rowWriter struct {
	w        io.Writer
	format   string
	nullText string
	cols     []string
	n        int
	csv      *csv.Writer
	tab      *tabwriter.Writer
}

func newRowWriter(w io.Writer, format, nullText string) (*rowWriter, error) {
	switch format {
	case "table", "csv", "tsv", "json", "jsonl":
	default:
		return nil, fmt.Errorf("unknown format %q (want table, csv, tsv, json or jsonl)", format)
	}
	return &rowWriter{w: w, format: format, nullText: nullText}, nil
}

func (r *rowWriter) text(v db.Value) string {
	if v.Null {
		return r.nullText
	}
	if v.Binary {
		return fmt.Sprintf("0x%x", v.Raw)
	}
	return string(v.Raw)
}

func (r *rowWriter) Columns(names []string) error {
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

func (r *rowWriter) Row(row []db.Value) error {
	r.n++
	switch r.format {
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
			rec[i] = ui.CellText(v)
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

// End finishes the result set.
func (r *rowWriter) End() error {
	switch r.format {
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

// dialectFor guesses the SQL dialect for splitting before connecting.
func dialectFor(ctx context.Context, id string) db.Dialect {
	c, err := findConnection(ctx, id)
	if err == nil && c.Engine == config.Postgres {
		return db.Postgres
	}
	return db.MySQL
}
