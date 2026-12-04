# Window titles Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The terminal title names the connection, database and non-local env; a second window can be opened from a keybinding or launcher action.

**Architecture:** A pure `windowTitle(c *config.Connection, database string) string` in `internal/ui`, used by `Model.View`. Desktop entry and README changes only otherwise.

**Tech Stack:** Go, bubbletea v2 (`tea.View.WindowTitle`).

**Spec:** `docs/superpowers/specs/2026-12-04-window-titles-design.md`

## Global Constraints

- Separator ` · `, suffix ` — omasql`; env upper-cased, only when not `local`; read-only override doesn't change the title.

## Review Focus

- Connected but no database selected yet (or a connection with no `database =`): no trailing ` · `. Test in Task 1.
- A connection whose `Name` is empty (discovered/URL connections): fall back to `ID`. Test in Task 1.
- `Env` empty (defaults applied elsewhere, but ephemeral connections may skip them): treated as local. Test in Task 1.

---

### Task 1: dynamic window title

**Files:** Modify `internal/ui/app.go` (`View`, ~line 1541); add the function and its test (`internal/ui/title.go`, `internal/ui/title_test.go`).

- [ ] Test `TestWindowTitle`, table-driven:
  - nil connection → `omasql`
  - `{Name: "shop (Sail)", Env: "local"}`, `laravel` → `shop (Sail) · laravel — omasql`
  - `{Name: "shop", Env: "production"}`, `laravel` → `PRODUCTION · shop · laravel — omasql`
  - `{Name: "s", Env: "staging"}`, `""` → `STAGING · s — omasql`
  - `{ID: "app-pg", Env: ""}`, `public` → `app-pg · public — omasql`
- [ ] Implement `windowTitle`; `View` sets `v.WindowTitle = windowTitle(m.active, m.database)` (only when `m.sess != nil`, else `omasql`).
- [ ] `make test` passes; commit.

### Task 2: second window, docs

**Files:** `packaging/omasql.desktop`, `README.md`, `SPEC.md` (launcher bullet).

- [ ] Desktop entry: `Actions=new-window;` and `[Desktop Action new-window]` with `Name=New window`, `Exec=omarchy-launch-tui omasql`. `desktop-file-validate packaging/omasql.desktop` clean if available.
- [ ] README: after the existing binding, the `SUPER + SHIFT + ALT + D` new-window binding; one line that the title names the connection (prod first), and tmux `set -g set-titles on` / `#{pane_title}`. SPEC launcher bullet likewise.
- [ ] Smoke: run in tmux, connect, `tmux display -p '#{pane_title}'` shows the title; commit.
