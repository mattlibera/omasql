# Editable query results Implementation Plan

**Goal:** Query results from single-table SELECTs that include the primary key can be edited with the Data tab's stage → review → commit flow.

**Spec:** `docs/superpowers/specs/2026-12-04-editable-results-design.md`

## Review Focus

- `SELECT name AS id, id AS name FROM t`: aliases must never map to the table column of the alias name.
- `SELECT *, name FROM t`: duplicate column — second occurrence read-only, mapping still exact.
- Postgres unquoted `FROM Users` folds to `users`; quoted `"Users"` doesn't.
- Edits joined to the editor transaction where one row no longer matches: savepoint rolled back, the earlier writes of the transaction kept.
- Re-running a statement with staged result edits: refused, edits kept.

### Task 1: source parsing and mapping (`internal/db/editable.go`)

```go
type ResultSource struct{ Schema, Table string; items []selItem }
func ParseSource(d Dialect, stmt string) (ResultSource, string) // reason when not editable
func (s ResultSource) Map(d Dialect, table []Column, result []string) ([]int, string) // result col → table col or -1
```
Table tests: editable shapes (`*`, `t.*`, alias, quoted idents, WHERE with subquery, ORDER/LIMIT, FOR UPDATE); rejected (JOIN, comma join, GROUP BY, DISTINCT, UNION, WITH, subquery in FROM, INTO); Map: alias swap read-only, duplicate, missing PK, count mismatch.

### Task 2: `Session.ApplyInEditor(ctx, stmts []Statement) error`

On the pinned connection: refuse when failed; auto-`BEGIN` when none open; `SAVEPOINT omasql_edit`; one-row check; on failure `ROLLBACK TO SAVEPOINT` (or `ROLLBACK` when auto-begun); records writes. Integration tests on MySQL and Postgres.

### Task 3: UI

Source loading after results, `editBlocked`/column checks, `c`/`D` routing, commit path (join vs own), re-run after apply, guards (run, switch result, quit, connect, `W`). Tests in `internal/ui/results_edit_test.go`.

### Task 4: docs, smoke, release v0.5.0
