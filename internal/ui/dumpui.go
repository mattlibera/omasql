package ui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/mattlibera/omasql/internal/db"
)

// Dump and restore from the TUI hand the terminal to `omasql dump|restore
// --pause`, so password prompts, the restore confirmation, progress and
// errors look exactly as on the command line.

type dumpDoneMsg struct {
	kind, path string
	err        error
}

func (ex exportState) title() string {
	switch ex.kind {
	case "dump-table", "dump-db":
		return "Dump " + ex.what + " to"
	case "restore":
		return "Restore a dump into " + ex.what + " from"
	case "import":
		return "Import csv/tsv/jsonl into " + ex.what + " from"
	}
	return "Export " + ex.what + " as " + ex.format
}

// dumpMenuItems are the dump/restore actions for the data view. They need
// a saved connection: the CLI looks connections up by id.
func (m Model) dumpMenuItems() []menuItem {
	g := &m.grid
	if m.sess == nil || m.active == nil || m.mainTab != mainData || g.table == "" || m.database == "" {
		return nil
	}
	if m.active.Ephemeral {
		return []menuItem{{key: "!", label: "Dump/restore: save this connection first (s in [1])", act: func(m Model) (Model, tea.Cmd) { return m, nil }}}
	}
	level := "database"
	if m.dialect() == db.Postgres {
		level = "schema"
	}
	start := func(kind, what, path string) func(Model) (Model, tea.Cmd) {
		return func(m Model) (Model, tea.Cmd) {
			m.ex = exportState{kind: kind, what: what, table: m.grid.table}
			m.modal = modalExportPath
			m.input.Prompt = "file: "
			m.input.EchoMode = 0
			m.input.SetValue(path)
			m.input.CursorEnd()
			return m, m.input.Focus()
		}
	}
	dir := filepath.Dir(defaultExportPath("x", "sql")) + string(filepath.Separator)
	items := []menuItem{
		{key: "T", label: "Dump table " + g.table + " to a file…", act: start("dump-table", g.table, defaultExportPath(m.database+"-"+g.table, "sql"))},
		{key: "B", label: fmt.Sprintf("Dump %s %s to a file…", level, m.database), act: start("dump-db", m.database, defaultExportPath(m.database, "sql"))},
		{key: "R", label: fmt.Sprintf("Restore a dump into %s %s…", level, m.database), act: start("restore", m.database, dir)},
	}
	if g.kind != "view" {
		items = append(items, menuItem{key: "I", label: "Import a csv/tsv/jsonl file into " + g.table + "…", act: start("import", g.table, dir)})
	}
	return items
}

// dumpArgs builds the omasql command line for the pending dump/restore.
func (m Model) dumpArgs(path string) []string {
	id, pg := m.active.ID, m.dialect() == db.Postgres
	q := db.Postgres.QuoteIdent
	if m.dialect() == db.SQLite {
		switch m.ex.kind {
		case "dump-table":
			return []string{"dump", id, m.ex.table, "-o", path, "--pause"}
		case "dump-db":
			return []string{"dump", id, "-o", path, "--pause"}
		case "import":
			return []string{"import", id, m.ex.table, path, "-d", m.database, "--pause"}
		}
		return []string{"restore", id, path, "--pause"}
	}
	switch m.ex.kind {
	case "dump-table":
		if pg {
			return []string{"dump", id, q(m.database) + "." + q(m.ex.table), "-o", path, "--pause"}
		}
		return []string{"dump", id, "-d", m.database, m.ex.table, "-o", path, "--pause"}
	case "import":
		return []string{"import", id, m.ex.table, path, "-d", m.database, "--pause"}
	case "dump-db":
		if pg {
			return []string{"dump", id, "-o", path, "--pause", "--", "-n", q(m.database)}
		}
		return []string{"dump", id, "-d", m.database, "-o", path, "--pause"}
	}
	if pg {
		return []string{"restore", id, path, "--pause"}
	}
	return []string{"restore", id, path, "-d", m.database, "--pause"}
}

func (m Model) runDumpRestore(path string) (Model, tea.Cmd) {
	if m.ex.kind == "restore" || m.ex.kind == "import" {
		if st, err := os.Stat(path); err != nil || st.IsDir() {
			return m.flashErr("no such file: " + path), nil
		}
	} else if _, err := os.Stat(path); err == nil {
		return m.flashErr("already exists: " + path), nil
	}
	self, err := os.Executable()
	if err != nil {
		return m.showError(err), nil
	}
	kind := m.ex.kind
	c := exec.Command(self, m.dumpArgs(path)...)
	m.ex = exportState{}
	return m, tea.ExecProcess(c, func(err error) tea.Msg { return dumpDoneMsg{kind: kind, path: path, err: err} })
}

func (m Model) onDumpDone(msg dumpDoneMsg) (Model, tea.Cmd) {
	if msg.err != nil {
		m.flash = m.st.Error.Render(strings.TrimPrefix(msg.kind, "dump-") + " failed (details were shown in the terminal)")
		return m, nil
	}
	if msg.kind == "import" {
		m.flash = m.st.Ok.Render("imported " + msg.path)
		return m.refetchFirst() // keeps filter, sort and the table list cursor
	}
	if msg.kind == "restore" {
		m.flash = m.st.Ok.Render("restored " + msg.path)
		if m.sess != nil {
			return m, loadTables(m.sess, m.database)
		}
		return m, nil
	}
	m.flash = m.st.Ok.Render("dumped to " + msg.path)
	return m, nil
}
