// Package store keeps per-connection query history and saved queries on disk.
//
// History: $XDG_DATA_HOME/omasql/history/<conn>.jsonl (append-only).
// Saved queries: $XDG_CONFIG_HOME/omasql/queries/<conn>/<name>.sql.
package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mattlibera/omasql/internal/config"
)

type HistoryEntry struct {
	At     time.Time `json:"at"`
	SQL    string    `json:"sql"`
	TookMs int64     `json:"took_ms"`
	Rows   int64     `json:"rows"`
	Err    string    `json:"err,omitempty"`
}

func dataDir() string {
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "omasql")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "share", "omasql")
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func safe(s string) string {
	s = unsafeName.ReplaceAllString(s, "_")
	if s == "" || s == "." || s == ".." {
		return "_"
	}
	return s
}

func historyPath(connID string) string {
	return filepath.Join(dataDir(), "history", safe(connID)+".jsonl")
}

const maxHistory = 1000

// AppendHistory records a query. It skips an immediate exact duplicate.
// maxHistorySQL caps a stored statement (a pasted multi-MB script).
const maxHistorySQL = 256 << 10

func AppendHistory(connID string, e HistoryEntry) error {
	p := historyPath(connID)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	if last, _ := History(connID, 1); len(last) == 1 && last[0].SQL == e.SQL && last[0].Err == e.Err {
		return nil
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if len(e.SQL) > maxHistorySQL {
		e.SQL = e.SQL[:maxHistorySQL] + "\n-- (truncated by omasql history)"
	}
	b, _ := json.Marshal(e)
	_, err = f.Write(append(b, '\n'))
	return err
}

// History returns up to limit entries, newest first. Malformed lines are skipped.
func History(connID string, limit int) ([]HistoryEntry, error) {
	f, err := os.Open(historyPath(connID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var all []HistoryEntry
	rd := bufio.NewReaderSize(f, 64*1024)
	var readErr error
	for {
		line, err := rd.ReadBytes('\n') // no line limit: one huge entry mustn't hide the rest
		var e HistoryEntry
		if len(line) > 0 && json.Unmarshal(line, &e) == nil && e.SQL != "" {
			all = append(all, e)
		}
		if err != nil {
			if err != io.EOF {
				readErr = err
			}
			break
		}
	}
	if len(all) > maxHistory {
		all = all[len(all)-maxHistory:]
	}
	out := make([]HistoryEntry, 0, min(limit, len(all)))
	for i := len(all) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, all[i])
	}
	return out, readErr
}

func queriesDir(connID string) string {
	return filepath.Join(config.Dir(), "queries", safe(connID))
}

type SavedQuery struct {
	Name    string // without .sql
	Path    string
	ModTime time.Time
}

// Queries lists saved .sql files for a connection, by name.
func Queries(connID string) ([]SavedQuery, error) {
	ents, err := os.ReadDir(queriesDir(connID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []SavedQuery
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, SavedQuery{
			Name: strings.TrimSuffix(e.Name(), ".sql"), Path: filepath.Join(queriesDir(connID), e.Name()), ModTime: info.ModTime(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// SaveQuery writes name.sql and returns its path. name is sanitised.
func SaveQuery(connID, name, sql string) (string, error) {
	name = strings.TrimSuffix(strings.TrimSpace(name), ".sql")
	if name == "" {
		return "", fmt.Errorf("query name is empty")
	}
	dir := queriesDir(connID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(dir, safe(name)+".sql")
	if !strings.HasSuffix(sql, "\n") {
		sql += "\n"
	}
	return p, os.WriteFile(p, []byte(sql), 0o600)
}

func DeleteQuery(path string) error { return os.Remove(path) }
