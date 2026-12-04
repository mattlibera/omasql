# Foreign-key references Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `gr` lists the foreign keys pointing at the current table and opens the rows that reference the current row.

**Architecture:** `Session.ReferencedBy` (MySQL and Postgres catalog queries) → cached in the UI per table → menu → `openMark` with a fresh mark, as `gd` does.

**Tech Stack:** Go, bubbletea v2.

**Spec:** `docs/superpowers/specs/2026-12-04-fk-references-design.md`

## Global Constraints

- Key `gr`, action `follow_refs`. No COUNT queries. Same refusals and stack as `gd`.

## Review Focus

- A menu choice after the grid reloaded or the cursor moved: no jump, flash. Test in Task 2.
- A composite incoming key: filter on every column. Test in Task 2.
- References from another schema (fixture `fixture_b.refs`, Postgres `other.refs`): listed with schema, and the jump switches schema. Tests in Tasks 1 and 2.
- A self-reference: listed. Covered by the fake in Task 2.
- Postgres quoted table names (`we"ird name` is referenced by `other.refs`): `Table`/`Schema` are bare names. Test in Task 1.

---

### Task 1: `db.Reference` and `Session.ReferencedBy`

**Files:** Create `internal/db/references.go`; Test: add to `internal/db/db_integration_test.go`, `internal/db/pg_integration_test.go`.

- Produces: `type Reference struct { Name, Schema, Table string; Columns, RefColumns []string }`, `func (s *Session) ReferencedBy(ctx context.Context, database, table string) ([]Reference, error)`.
- [ ] Tests: MySQL/MariaDB `ReferencedBy("fixture","users")` = `[{fixture orders [user_id] [id]}, {fixture_b refs [user_id] [id]}]` (sorted by schema, table). Postgres `ReferencedBy("public","users")` contains `other.refs(user_id)` and `public.orders(user_id)`; `ReferencedBy("public", "we\"ird name")` = `other.refs(w_id)`.
- [ ] Implement; integration tests pass; commit.

### Task 2: `gr` in the UI

**Files:** Modify `internal/ui/fkjump.go`, `internal/ui/backend.go` (Session interface), `internal/ui/app.go` (fkMsg/refsMsg routing, act), `internal/keymap/keymap.go`; Test `internal/ui/fkjump_test.go` (fake `ReferencedBy` from a `refs map[string][]db.Reference`).

- Produces: `type refsMsg struct{ sess Session; key string; seq, gen, cur, col int; refs []db.Reference; err error }`, `func (m Model) followRefs() (Model, tea.Cmd)`, `func (m Model) refsChosen(refs []db.Reference, seq, gen, cur int) (Model, tea.Cmd)` (one ref → jump; several → menu), `func (m Model) jumpRef(r db.Reference, seq, gen, cur int) (Model, tea.Cmd)`.
- [ ] Tests (`TestFKRefs*`): one ref jumps directly (`where` = `` `user_id` = '3' ``, table `orders`); two refs open the menu with labels `orders.user_id` and `other.refs.user_id`, key `2` jumps to `other.refs` with database switched; none flashes `nothing references users`; menu choice after cursor moved flashes `the rows changed — press gr again`; composite filter; `ctrl+o` returns.
- [ ] Implement; `make test` with `-race`; commit.

### Task 3: docs, release

- [ ] README keys row and SPEC paragraph for `gr`; commit; push; CI green; tag `v0.3.0`.
