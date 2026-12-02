package ui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/export"
)

// exportState tracks the export being set up or running.
type exportState struct {
	kind   string // "export", "dump-table", "dump-db" or "restore"
	what   string // "users" or "query result", for titles
	format string
	// source: a query to stream, or rows already in memory.
	query string
	cols  []string
	rows  [][]db.Value
	table string // INSERT target for the sql format
}

type exportDoneMsg struct {
	path string
	n    int
	err  error
}

var exportExt = map[string]string{"csv": "csv", "tsv": "tsv", "json": "json", "jsonl": "jsonl", "sql": "sql"}

// exportMenuItem is "Export…" for the data view and query results.
func (m Model) exportMenuItem() (menuItem, bool) {
	g := m.activeGrid()
	if m.sess == nil || len(g.cols) == 0 || m.mainTab == mainProcesses || (g.static && m.mainTab != mainQuery) {
		return menuItem{}, false
	}
	label := "Export " + g.table + "…"
	if g.static {
		label = "Export query result…"
	}
	return menuItem{key: "E", label: label, act: func(m Model) (Model, tea.Cmd) { return m.exportFormatMenu(), nil }}, true
}

func (m Model) exportFormatMenu() Model {
	pick := func(f string) func(Model) (Model, tea.Cmd) {
		return func(m Model) (Model, tea.Cmd) { return m.startExportPath(f) }
	}
	return m.openMenu("Export as", []menuItem{
		{key: "c", label: "CSV (NULL as \\N)", act: pick("csv")},
		{key: "t", label: "TSV (NULL as \\N)", act: pick("tsv")},
		{key: "J", label: "JSON array", act: pick("json")},
		{key: "L", label: "JSON lines", act: pick("jsonl")},
		{key: "s", label: "SQL INSERT statements", act: pick("sql")},
	})
}

// startExportPath decides what to export and asks where to.
func (m Model) startExportPath(format string) (Model, tea.Cmd) {
	if m.exCancel != nil {
		return m.flashErr("an export is already running"), nil
	}
	g := m.activeGrid()
	ex := exportState{kind: "export", format: format, table: g.table}
	if !g.static {
		req, ok := g.request(pageFirst)
		if !ok {
			return m, nil
		}
		req.All = true
		ex.what = g.table
		ex.query, _ = db.BuildPageQuery(m.dialect(), req)
	} else {
		ex.what, ex.table = "query result", "result"
		ex.cols = make([]string, len(g.cols))
		for i, c := range g.cols {
			ex.cols[i] = c.Name
		}
		ex.rows = g.rows
		// A truncated read-only result is re-run in full.
		if r := m.q.current(); r != nil && r.Truncated {
			if k, _ := db.Classify(r.SQL); k == db.KindRead {
				ex.query, ex.rows = r.SQL, nil
			}
		}
	}
	m.ex = ex
	m.modal = modalExportPath
	m.input.Prompt = "file: "
	m.input.EchoMode = 0
	m.input.SetValue(defaultExportPath(ex.what, format))
	m.input.CursorEnd()
	return m, m.input.Focus()
}

// defaultExportPath is <downloads>/<name>-<time>.<ext>; downloads is the
// XDG download dir, ~/Downloads, or the working directory.
func defaultExportPath(name, format string) string {
	dir := ""
	if out, err := exec.Command("xdg-user-dir", "DOWNLOAD").Output(); err == nil {
		dir = strings.TrimSpace(string(out))
	}
	home, _ := os.UserHomeDir()
	if dir == "" || dir == home { // unset XDG dirs fall back to $HOME
		dir = filepath.Join(home, "Downloads")
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		dir, _ = os.Getwd()
	}
	safe := strings.Map(func(r rune) rune {
		if r == '/' || r == ' ' || r == '\\' {
			return '-'
		}
		return r
	}, name)
	return filepath.Join(dir, fmt.Sprintf("%s-%s.%s", safe, time.Now().Format("20060102-1504"), exportExt[format]))
}

func (m Model) exportPathKey(k tea.KeyPressMsg) (Model, tea.Cmd) {
	switch k.String() {
	case "esc":
		m.modal = modalNone
		m.input.Blur()
		m.ex = exportState{}
		return m, nil
	case "enter":
		m.modal = modalNone
		m.input.Blur()
		path := expandHome(strings.TrimSpace(m.input.Value()))
		if path == "" {
			return m, nil
		}
		if m.ex.kind != "export" {
			return m.runDumpRestore(path)
		}
		return m.runExport(path)
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	return m, cmd
}

func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, rest)
	}
	return p
}

func (m Model) runExport(path string) (Model, tea.Cmd) {
	ctx, cancel := context.WithCancel(context.Background())
	m.exCancel = cancel
	m.flash = m.st.Muted.Render("exporting " + m.ex.what + "… (ctrl+c cancels)")
	ex, sess, d := m.ex, m.sess, m.dialect()
	return m, func() tea.Msg {
		defer cancel()
		n, err := writeExport(ctx, sess, d, ex, path)
		return exportDoneMsg{path: path, n: n, err: err}
	}
}

func writeExport(ctx context.Context, sess Session, d db.Dialect, ex exportState, path string) (int, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	bw := bufio.NewWriterSize(f, 64<<10)
	w, err := export.New(bw, ex.format, `\N`)
	if err != nil {
		f.Close()
		return 0, err
	}
	w.SQL(d, ex.table)
	fail := func(err error) (int, error) {
		f.Close()
		os.Remove(path) // don't leave a partial file behind
		return w.Count(), err
	}
	if ex.query != "" {
		if _, err := sess.Stream(ctx, ex.query, w); err != nil {
			return fail(err)
		}
	} else {
		if err := w.Columns(ex.cols); err != nil {
			return fail(err)
		}
		for _, r := range ex.rows {
			if err := w.Row(r); err != nil {
				return fail(err)
			}
		}
	}
	if err := w.End(); err != nil {
		return fail(err)
	}
	if err := bw.Flush(); err != nil {
		return fail(err)
	}
	return w.Count(), f.Close()
}

func (m Model) onExportDone(msg exportDoneMsg) (Model, tea.Cmd) {
	m.exCancel = nil
	switch {
	case errors.Is(msg.err, db.ErrCancelled), errors.Is(msg.err, context.Canceled):
		m.flash = m.st.Muted.Render("export cancelled")
	case msg.err != nil:
		return m.showError(fmt.Errorf("export: %w", msg.err)), nil
	default:
		m.flash = m.st.Ok.Render(fmt.Sprintf("exported %d rows to %s", msg.n, msg.path))
	}
	return m, nil
}
