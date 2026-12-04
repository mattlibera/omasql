package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/spf13/cobra"

	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/importer"
)

type importFlags struct {
	format, nullText, database string
	columns                    []string
	emptyNull, noHeader        bool
	truncate, yes, pause       bool
}

func newImportCmd() *cobra.Command {
	var f importFlags
	cmd := &cobra.Command{
		Use:   "import <connection-id | project-dir> <table> <file | ->",
		Short: "Load a csv, tsv or jsonl file (optionally .gz) into an existing table",
		Long: "Matches the file's header to the table's columns (case-insensitively); table\n" +
			"columns missing from the file get their defaults. \\N is NULL, as exec and the\n" +
			"TUI export it. All rows are inserted in one transaction, so a bad row leaves\n" +
			"the table untouched. Shows the column mapping and the first row, then asks:\n" +
			"production needs the table name typed; --yes skips the question.",
		Args: cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			return pauseAfter(f.pause, func() error { return runImport(cmd.Context(), args, f) })
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&f.format, "format", "f", "", "csv | tsv | jsonl (default: from the file name, else csv)")
	fl.StringVar(&f.nullText, "null", `\N`, "csv/tsv field that means NULL")
	fl.BoolVar(&f.emptyNull, "empty-null", false, "read empty csv/tsv fields as NULL too")
	fl.BoolVar(&f.noHeader, "no-header", false, "the first csv/tsv row is data (columns: --columns, else the table's in order)")
	fl.StringSliceVar(&f.columns, "columns", nil, "table column for each file field, in order; - skips a field")
	fl.StringVarP(&f.database, "database", "d", "", "the table's database (schema on Postgres; default public)")
	fl.BoolVar(&f.truncate, "truncate", false, "delete the table's rows first (in the same transaction)")
	fl.BoolVarP(&f.yes, "yes", "y", false, "don't ask for confirmation")
	fl.BoolVar(&f.pause, "pause", false, "wait for enter before exiting (used by the TUI)")
	fl.MarkHidden("pause")
	return cmd
}

func runImport(ctx context.Context, args []string, f importFlags) error {
	connID, table, file := args[0], args[1], args[2]
	if f.format == "" {
		f.format = importer.FormatFor(file)
	}
	in, err := openDump(file)
	if err != nil {
		return err
	}
	defer in.close()
	rd, err := importer.NewReader(in.r, importer.Options{Format: f.format, NullText: f.nullText, EmptyNull: f.emptyNull, NoHeader: f.noHeader})
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	us, c, err := connectCLI(ctx, connID)
	if err != nil {
		return err
	}
	s, ok := us.(*db.Session)
	if !ok {
		us.Close()
		return errors.New("unsupported session")
	}
	defer func() { s.Close() }()
	d := s.Info().DialectOf()
	container := f.database
	switch {
	case container == "" && d == db.Postgres:
		container = "public"
	case container == "" && d == db.SQLite:
		container = "main"
	case container == "":
		container = c.Database
	}
	if container == "" {
		return errors.New("the connection has no database; pass -d")
	}
	cols, err := s.Columns(ctx, container, table)
	if err != nil {
		return err
	}
	if len(cols) == 0 {
		return fmt.Errorf("no table %s in %s", table, container)
	}
	// SQLite's rowid key isn't a column to fill from a file.
	cols = slices.DeleteFunc(cols, func(c db.Column) bool { return c.Rowid })
	m, err := importer.Map(rd, f.columns, cols)
	if err != nil {
		return err
	}
	first, err := rd.Next()
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}

	where := container + "." + table
	fmt.Fprint(os.Stderr, describeImport(file, f, where, rd.Header, m, first))
	if !f.yes {
		if err := confirm(c, fmt.Sprintf("Import into %s on %s", where, c.DisplayName()), table, "not imported"); err != nil {
			return err
		}
	}
	if s.Info().ReadOnly {
		rw, err := s.WithReadOnly(ctx, false)
		if err != nil {
			return err
		}
		s.Release()
		s = rw
	}

	var rows atomic.Int64
	pending := first
	next := func() ([]any, error) {
		rec := pending
		pending = nil
		if rec == nil {
			var err error
			if rec, err = rd.Next(); err != nil {
				if !errors.Is(err, io.EOF) {
					err = fmt.Errorf("%s: %w", file, err)
				}
				return nil, err
			}
		}
		args, err := m.Args(rec)
		if err != nil {
			return nil, fmt.Errorf("%s line %d: %w", file, rd.Line, err)
		}
		return args, nil
	}
	if first == nil {
		next = func() ([]any, error) { return nil, io.EOF }
	}
	stopProgress := progress(in, "importing", &rows)
	n, err := s.Load(ctx, d.Qualify(container, table), m.Columns, next,
		db.LoadOptions{Truncate: f.truncate, Progress: func(r int64) { rows.Store(r) }})
	stopProgress()
	if err != nil {
		if ctx.Err() != nil {
			return errors.New("cancelled; nothing was imported")
		}
		return fmt.Errorf("nothing was imported: %w", err)
	}
	fmt.Fprintf(os.Stderr, "imported %s into %s\n", plural(n, "row"), where)
	return nil
}

// describeImport is the preview shown before confirming.
func describeImport(file string, f importFlags, where string, header []string, m importer.Mapping, first []importer.Field) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Import %s (%s) into %s\n", file, f.format, where)
	w := 0
	for _, c := range m.Columns {
		w = max(w, len(c))
	}
	for i, c := range m.Columns {
		sample := "(no rows)"
		if first != nil {
			sample = fieldText(first[m.Fields[i]])
		}
		src := fmt.Sprintf("field %d", m.Fields[i]+1)
		if header != nil {
			src = header[m.Fields[i]]
		}
		fmt.Fprintf(&b, "  %-*s ← %s  e.g. %s\n", w, c, src, sample)
	}
	if len(m.Skipped) > 0 {
		fmt.Fprintf(&b, "  skipped: %s\n", strings.Join(m.Skipped, ", "))
	}
	if len(m.Defaulted) > 0 {
		fmt.Fprintf(&b, "  left to defaults: %s\n", strings.Join(m.Defaulted, ", "))
	}
	if f.truncate {
		fmt.Fprintf(&b, "  existing rows in %s will be deleted first\n", where)
	}
	return b.String()
}

func fieldText(f importer.Field) string {
	if f.Null {
		return "NULL"
	}
	if r := []rune(f.Text); len(r) > 40 {
		return fmt.Sprintf("%q…", string(r[:40]))
	}
	return fmt.Sprintf("%q", f.Text)
}

func plural(n int64, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}
