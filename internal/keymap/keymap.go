// Package keymap holds lazygit-style keybindings, overridable from config.toml.
package keymap

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
)

type Context string

const (
	Universal   Context = "universal"
	Connections Context = "connections"
	Tables      Context = "tables"
	Grid        Context = "grid"
	Queries     Context = "queries" // panel [3]
	Query       Context = "query"   // query editor, normal mode
)

type Action string

// binding keeps declaration order so help and footer output is stable.
type binding struct {
	action Action
	keys   []string
	desc   string
}

type Keymap struct {
	ctx map[Context][]binding
}

func b(a Action, desc string, keys ...string) binding { return binding{a, keys, desc} }

func Defaults() Keymap {
	return Keymap{ctx: map[Context][]binding{
		Universal: {
			b("quit", "quit", "q", "ctrl+c"),
			b("down", "down", "j", "down"),
			b("up", "up", "k", "up"),
			b("next_panel", "next panel", "l", "right"),
			b("prev_panel", "previous panel", "h", "left"),
			b("focus_1", "connections", "1"),
			b("focus_2", "tables", "2"),
			b("focus_3", "queries", "3"),
			b("focus_main", "main view", "0"),
			b("enter", "open", "enter"),
			b("back", "back", "esc"),
			b("filter", "filter", "/"),
			b("help", "keybindings", "?"),
			b("refresh", "refresh", "R"),
			b("screen_next", "next screen mode", "+"),
			b("screen_prev", "prev screen mode", "_"),
			b("prev_tab", "previous tab", "["),
			b("next_tab", "next tab", "]"),
			b("command", "run a SQL one-liner", ":"),
			b("toggle_readonly", "toggle read-only for this session", "W"),
			b("toggle_manual_commit", "toggle manual commit for the editor (this session)", "ctrl+t"),
			b("log", "command log", "@"),
		},
		Connections: {
			b("connect", "connect", "space"),
			b("edit_config", "edit connections.toml", "e"),
			b("save_connection", "save discovered connection", "s"),
		},
		Tables: {
			b("open", "open table", "space"),
			b("switch_db", "switch database", "D"),
			b("new_query", "new query for table", "n"),
		},
		Queries: {
			b("open_query", "open in editor", "space"),
			b("new_query", "new query", "n"),
			b("delete_query", "delete saved query", "d"),
		},
		Query: {
			b("run", "run statement under cursor", "enter"),
			b("run_all", "run whole buffer", "ctrl+enter", "ctrl+x"),
			b("explain", "EXPLAIN statement under cursor", "ctrl+e"),
			b("external_editor", "edit in $EDITOR", "E"),
			b("save", "save query", "ctrl+s"),
			b("switch_pane", "results / editor", "tab"),
			b("back", "leave editor", "esc"),
		},
		Grid: {
			b("left", "left", "h", "left"),
			b("right", "right", "l", "right"),
			b("down", "down", "j", "down"),
			b("up", "up", "k", "up"),
			b("word_next", "next column", "w"),
			b("word_prev", "previous column", "b"),
			b("row_start", "first column", "0", "home"),
			b("row_end", "last column", "$", "end"),
			b("top", "first row", "g"),
			b("bottom", "last row", "G"),
			b("scroll_left", "scroll left", "H"),
			b("scroll_right", "scroll right", "L"),
			b("half_down", "half screen down", "ctrl+d"),
			b("half_up", "half screen up", "ctrl+u"),
			b("screen_down", "screen down (loads next page at the end)", "ctrl+f", "pgdown"),
			b("screen_up", "screen up (loads previous page at the start)", "ctrl+b", "pgup"),
			b("page_next", "next page", "."),
			b("page_prev", "previous page", ","),
			b("page_first", "first page", "<"),
			b("page_last", "last page", ">"),
			b("record", "view record", "enter"),
			b("view_cell", "view cell (pager; JSON pretty-printed)", "K"),
			b("filter_rows", "filter rows (WHERE)", "f"),
			b("follow_fk", "follow the foreign key to the referenced row", "gd"),
			b("follow_refs", "open the rows that reference this one", "gr"),
			b("jump_back", "back to where the last gd started", "ctrl+o"),
			b("sort", "sort by column (asc → desc → off)", "s"),
			b("switch_pane", "results / editor", "tab"),
			b("edit_cell", "edit cell", "i"),
			b("edit_cell_external", "edit cell in $EDITOR", "e"),
			b("set_null", "set cell to NULL", "ctrl+n"),
			b("new_row", "new row", "o"),
			b("dup_row", "duplicate row", "O"),
			b("delete_row", "delete row (dd) or selected rows (d)", "d"),
			b("toggle_select", "select row", "space"),
			b("range_select", "range select", "v"),
			b("copy", "copy…", "y"),
			b("commit", "review & commit staged changes", "c"),
			b("undo_change", "undo staged change", "z"),
			b("redo_change", "redo staged change", "ctrl+z"),
			b("discard", "discard all staged changes", "D"),
			b("menu", "actions menu", "x"),
		},
	}}
}

// Match finds the action for key in ctx, falling back to universal.
func (k Keymap) Match(ctx Context, key string) (Action, bool) {
	for _, c := range []Context{ctx, Universal} {
		for _, bd := range k.ctx[c] {
			for _, kk := range bd.keys {
				if kk == key {
					return bd.action, true
				}
			}
		}
		if ctx == Universal {
			break
		}
	}
	return "", false
}

// MatchOnly finds the action for key in ctx without the universal fallback.
func (k Keymap) MatchOnly(ctx Context, key string) (Action, bool) {
	for _, bd := range k.ctx[ctx] {
		for _, kk := range bd.keys {
			if kk == key {
				return bd.action, true
			}
		}
	}
	return "", false
}

func (k Keymap) Keys(ctx Context, a Action) []string {
	for _, bd := range k.ctx[ctx] {
		if bd.action == a {
			return bd.keys
		}
	}
	return nil
}

// Key returns the first key for an action, looking in ctx then universal.
func (k Keymap) Key(ctx Context, a Action) string {
	if ks := k.Keys(ctx, a); len(ks) > 0 {
		return ks[0]
	}
	if ks := k.Keys(Universal, a); len(ks) > 0 {
		return ks[0]
	}
	return "?"
}

type Entry struct {
	Keys []string
	Desc string
}

// Help lists bindings for a context in declaration order.
func (k Keymap) Help(ctx Context) []Entry {
	var out []Entry
	for _, bd := range k.ctx[ctx] {
		out = append(out, Entry{bd.keys, bd.desc})
	}
	return out
}

// Merge applies overrides of the form {context: {action: "key1,key2"}}.
func (k Keymap) Merge(over map[string]map[string]string) error {
	for ctxName, actions := range over {
		ctx := Context(ctxName)
		list, ok := k.ctx[ctx]
		if !ok {
			return fmt.Errorf("unknown keybinding context %q", ctxName)
		}
		for act, keys := range actions {
			found := false
			for i := range list {
				if string(list[i].action) == act {
					var ks []string
					for _, s := range strings.Split(keys, ",") {
						if s = strings.TrimSpace(s); s != "" {
							ks = append(ks, s)
						}
					}
					list[i].keys = ks
					found = true
				}
			}
			if !found {
				return fmt.Errorf("unknown keybinding %s.%s", ctxName, act)
			}
		}
	}
	return nil
}

// LoadFile reads [keybinding.<context>] tables from config.toml.
func LoadFile(path string) (Keymap, error) {
	k := Defaults()
	var f struct {
		Keybinding map[string]map[string]string `toml:"keybinding"`
	}
	if _, err := toml.DecodeFile(path, &f); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return k, nil
		}
		return k, fmt.Errorf("%s: %w", path, err)
	}
	if err := k.Merge(f.Keybinding); err != nil {
		return k, fmt.Errorf("%s: %w", path, err)
	}
	return k, nil
}
