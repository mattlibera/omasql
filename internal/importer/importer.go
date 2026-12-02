// Package importer reads csv, tsv and jsonl files and maps their columns
// onto a table's, reading back what package export writes: \N is NULL in
// csv/tsv, null in jsonl, and 0x… hex is binary for binary columns.
package importer

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mattlibera/omasql/internal/db"
)

// Formats are the readable formats.
var Formats = []string{"csv", "tsv", "jsonl"}

// FormatFor guesses the format from a file name (csv when unsure).
func FormatFor(path string) string {
	name := strings.ToLower(strings.TrimSuffix(path, ".gz"))
	switch filepath.Ext(name) {
	case ".tsv", ".tab":
		return "tsv"
	case ".jsonl", ".ndjson":
		return "jsonl"
	}
	return "csv"
}

// Options control how a file is read.
type Options struct {
	Format   string
	NullText string // csv/tsv field meaning NULL (default \N)
	// EmptyNull reads empty csv/tsv fields as NULL too.
	EmptyNull bool
	// NoHeader means the first csv/tsv row is data.
	NoHeader bool
}

// Field is one value read from the file.
type Field struct {
	Text string
	Null bool
}

// Reader yields records from a file. Header is the file's column names
// (nil for a headerless csv/tsv, which then has Width fields per row).
type Reader struct {
	Header []string
	Width  int
	// Line is the file line (csv/tsv: record) of the last record read.
	Line int
	next func() ([]Field, error)
}

// Next returns the next record, or io.EOF.
func (r *Reader) Next() ([]Field, error) { return r.next() }

// NewReader starts reading src. It consumes the header (or, without one,
// peeks the first record for its width).
func NewReader(src io.Reader, o Options) (*Reader, error) {
	if o.NullText == "" {
		o.NullText = `\N`
	}
	br := bufio.NewReaderSize(src, 64<<10)
	if bom, _ := br.Peek(3); bytes.Equal(bom, []byte{0xef, 0xbb, 0xbf}) {
		br.Discard(3) // Excel's UTF-8 marker
	}
	switch o.Format {
	case "csv", "tsv", "":
		return csvReader(br, o)
	case "jsonl":
		return jsonlReader(br)
	}
	return nil, fmt.Errorf("can't import %q (want %s)", o.Format, strings.Join(Formats, ", "))
}

func csvReader(br io.Reader, o Options) (*Reader, error) {
	cr := csv.NewReader(br)
	if o.Format == "tsv" {
		cr.Comma = '\t'
	}
	cr.FieldsPerRecord = 0 // every record as wide as the first
	r := &Reader{}
	first, err := cr.Read()
	if errors.Is(err, io.EOF) {
		return nil, errors.New("the file is empty")
	}
	if err != nil {
		return nil, err
	}
	r.Width = len(first)
	r.Line = 1
	conv := func(rec []string) []Field {
		out := make([]Field, len(rec))
		for i, s := range rec {
			out[i] = Field{Text: s, Null: s == o.NullText || (o.EmptyNull && s == "")}
		}
		return out
	}
	var pending []string
	if o.NoHeader {
		pending = first
	} else {
		r.Header = first
	}
	r.next = func() ([]Field, error) {
		if pending != nil {
			rec := pending
			pending = nil
			return conv(rec), nil
		}
		rec, err := cr.Read()
		if err != nil {
			if errors.Is(err, csv.ErrFieldCount) {
				line, _ := cr.FieldPos(0)
				return nil, fmt.Errorf("line %d has %d fields, the first row has %d", line, len(rec), r.Width)
			}
			return nil, err
		}
		r.Line++
		return conv(rec), nil
	}
	return r, nil
}

// jsonlReader reads one JSON object per line. The first object's keys,
// in order, are the header; later objects may omit keys (NULL) but not add
// new ones.
func jsonlReader(br *bufio.Reader) (*Reader, error) {
	r := &Reader{}
	readObj := func() ([]string, map[string]Field, error) {
		for {
			line, err := br.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) == 0 {
				if err != nil {
					if errors.Is(err, io.EOF) {
						return nil, nil, io.EOF
					}
					return nil, nil, err
				}
				r.Line++
				continue
			}
			r.Line++
			keys, obj, perr := parseObject(line)
			if perr != nil {
				return nil, nil, fmt.Errorf("line %d: %w", r.Line, perr)
			}
			return keys, obj, nil
		}
	}
	keys, obj, err := readObj()
	if errors.Is(err, io.EOF) {
		return nil, errors.New("the file is empty")
	}
	if err != nil {
		return nil, err
	}
	r.Header, r.Width = keys, len(keys)
	index := map[string]int{}
	for i, k := range keys {
		index[k] = i
	}
	pending := obj
	r.next = func() ([]Field, error) {
		o := pending
		pending = nil
		if o == nil {
			var err error
			if _, o, err = readObj(); err != nil {
				return nil, err
			}
		}
		row := make([]Field, len(keys))
		for i := range row {
			row[i].Null = true
		}
		for k, v := range o {
			i, ok := index[k]
			if !ok {
				return nil, fmt.Errorf("line %d: key %q isn't in the first line", r.Line, k)
			}
			row[i] = v
		}
		return row, nil
	}
	return r, nil
}

// parseObject decodes a JSON object keeping key order. Strings are taken
// as is, numbers as written, booleans as true/false, null as NULL, and
// nested objects/arrays as their JSON text.
func parseObject(line []byte) ([]string, map[string]Field, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, nil, errors.New("not a JSON object")
	}
	var keys []string
	obj := map[string]Field{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		k := t.(string)
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, nil, err
		}
		var f Field
		switch {
		case string(raw) == "null":
			f.Null = true
		case raw[0] == '"':
			json.Unmarshal(raw, &f.Text)
		default:
			f.Text = string(raw)
		}
		if _, dup := obj[k]; !dup {
			keys = append(keys, k)
		}
		obj[k] = f
	}
	return keys, obj, nil
}

// Mapping says which file field feeds which table column.
type Mapping struct {
	Columns []string // table columns to insert, in INSERT order
	Fields  []int    // file field index for each of Columns
	binary  []bool
	bools   []bool
	// Skipped are file columns not imported; Defaulted are table columns
	// left to their defaults.
	Skipped, Defaulted []string
}

// Map matches file columns to table columns. names overrides the file's
// header, one per field ("-" skips a field); without either, fields map to
// the table's columns in order. Header names match case-insensitively; a
// header name the table lacks is an error, so typos don't drop data.
func Map(r *Reader, names []string, table []db.Column) (Mapping, error) {
	var m Mapping
	src := names
	if src == nil {
		src = r.Header
	}
	if src == nil {
		if r.Width > len(table) {
			return m, fmt.Errorf("the file has %d fields but the table only %d columns; name them with --columns", r.Width, len(table))
		}
		for _, c := range table[:r.Width] {
			src = append(src, c.Name)
		}
	} else if len(src) != r.Width {
		return m, fmt.Errorf("%d column names for %d fields", len(src), r.Width)
	}
	byName := map[string]int{}
	for i, c := range table {
		byName[strings.ToLower(c.Name)] = i
	}
	used := map[int]bool{}
	var unknown []string
	for i, n := range src {
		if n == "-" {
			m.Skipped = append(m.Skipped, fmt.Sprintf("field %d", i+1))
			continue
		}
		ti, ok := byName[strings.ToLower(strings.TrimSpace(n))]
		if !ok {
			unknown = append(unknown, n)
			continue
		}
		if used[ti] {
			return m, fmt.Errorf("column %s appears twice", table[ti].Name)
		}
		used[ti] = true
		m.Columns = append(m.Columns, table[ti].Name)
		m.Fields = append(m.Fields, i)
		m.binary = append(m.binary, isBinaryType(table[ti].Type))
		m.bools = append(m.bools, isBoolType(table[ti].Type))
	}
	if len(unknown) > 0 {
		return m, fmt.Errorf("not columns of the table: %s (skip a field with - in --columns)", strings.Join(unknown, ", "))
	}
	if len(m.Columns) == 0 {
		return m, errors.New("no file column matches the table")
	}
	for i, c := range table {
		if !used[i] {
			m.Defaulted = append(m.Defaulted, c.Name)
		}
	}
	return m, nil
}

// Args turns a record into INSERT arguments: nil for NULL, []byte for hex
// in binary columns, 1/0 for true/false in MySQL boolean columns.
func (m Mapping) Args(rec []Field) ([]any, error) {
	out := make([]any, len(m.Fields))
	for i, fi := range m.Fields {
		f := rec[fi]
		switch {
		case f.Null:
			out[i] = nil
		case m.binary[i] && len(f.Text) >= 2 && (f.Text[:2] == "0x" || f.Text[:2] == "0X"):
			b, err := hex.DecodeString(f.Text[2:])
			if err != nil {
				return nil, fmt.Errorf("%s: bad hex: %w", m.Columns[i], err)
			}
			out[i] = b
		case m.bools[i] && (f.Text == "true" || f.Text == "false"):
			out[i] = strconv.Itoa(map[bool]int{true: 1}[f.Text == "true"])
		default:
			out[i] = f.Text
		}
	}
	return out, nil
}

func isBinaryType(t string) bool {
	t = strings.ToLower(t)
	for _, p := range []string{"binary", "varbinary", "bit", "geometry", "point", "linestring", "polygon", "multi"} {
		if strings.HasPrefix(t, p) {
			return true // what export writes as 0x hex
		}
	}
	return t == "bytea" || strings.HasSuffix(t, "blob")
}

// isBoolType: MySQL's BOOLEAN is tinyint(1), which won't take 'true'.
func isBoolType(t string) bool {
	t = strings.ToLower(t)
	return t == "tinyint(1)"
}
