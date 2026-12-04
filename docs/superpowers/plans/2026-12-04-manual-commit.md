# Manual commit Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The query editor can run in manual-commit mode (auto-`BEGIN` before the first write, `c`/`D` to commit/roll back), and any open editor transaction is shown, reviewed and never lost silently.

**Architecture:** Pure statement analysis (`db.TxEffect`, `db.TxPlan`) decides what a statement does to a transaction. `db.Session` keeps the transaction state of its pinned editor connection, auto-begins in manual mode, and offers Commit/Rollback/Alive. The UI carries a snapshot (`db.TxState`) from every run, draws the badge, ticks its age, and guards quit/connect/`W`.

**Tech Stack:** Go, bubbletea v2, go-sql-driver/mysql, pgx v5 (`stdlib.Conn` → `PgConn().TxStatus()`).

**Spec:** `docs/superpowers/specs/2026-12-04-manual-commit-design.md`

## Global Constraints

- Connection field `manual_commit` (optional bool); default on for env staging/production, off for local. `ctrl+t` toggles for the session.
- Badge: `TX 3 writes · 0:42`; failed: `TX failed — roll back (D)`. Counts are writes only.
- Flash/prompt copy: `this commits your open transaction (N writes) first — continue?`; `can't run inside a transaction — commit (c) or roll back (D) first`; `roll back N writes?`; `the transaction was lost (connection closed by the server)`.
- Alive check every 15s while open, on a pooled connection, never on the pinned one.
- Inside a transaction, rollback-able destructive statements confirm with y/n; typed name moves to commit (`confirmTarget`); MySQL/MariaDB implicit-commit statements keep the typed name.

## Review Focus

- A typo as the first write in manual mode: auto-`BEGIN` rolled back, badge stays off. Test in Task 2.
- MySQL `TRUNCATE` (implicit commit) with a transaction open in "run whole buffer": prompt before anything runs. Test in Task 5.
- Postgres error inside a transaction then `c`: `COMMIT` reports the rollback, badge clears. Test in Task 2.
- `W` with a transaction open: prompt first; manual mode survives the session swap. Test in Task 5.
- The connection killed server-side while idle: alive check clears the badge with the lost flash. Test in Task 2 (db) and Task 4 (UI).

---

### Task 1: statement effects

**Files:** Create `internal/db/tx.go` (effects part), test `internal/db/tx_test.go`.

**Produces:**
```go
type TxEffect int // EffRead, EffSession, EffWrite, EffBegin, EffEnd, EffImplicitCommit, EffNoTx
func Effect(d Dialect, stmt string) TxEffect
// TxPlan simulates stmts from state open (manual = auto-begin on writes):
// commitsAt = index of the first statement that implicitly commits an open
// transaction, noTxAt = first that can't run inside one while open (-1 each).
func TxPlan(d Dialect, stmts []string, open, manual bool) (commitsAt, noTxAt int)
```
- [ ] Table test `TestEffect` (MySQL unless noted): `SELECT 1`→Read; `SET @x=1`, `SET NAMES utf8mb4`, `USE a`, `KILL 3`, `SAVEPOINT a`, `ROLLBACK TO SAVEPOINT a`→Session; `UPDATE t SET a=1`, `CALL p()`, `CREATE TEMPORARY TABLE x (a int)`→Write; `BEGIN`, `START TRANSACTION`, `SET autocommit = 0`→Begin; `COMMIT`, `ROLLBACK`→End; `ALTER TABLE t ADD c int`, `TRUNCATE t`, `GRANT SELECT ON a.* TO u`, `OPTIMIZE TABLE t`, `FLUSH PRIVILEGES`, `LOCK TABLES t WRITE`, `SET autocommit=1`→ImplicitCommit. Postgres: `ALTER TABLE t ADD c int`, `TRUNCATE t`, `DROP TABLE t`→Write; `END`, `ABORT`→End; `VACUUM`, `CREATE INDEX CONCURRENTLY i ON t(a)`, `DROP DATABASE x`, `ALTER SYSTEM SET a = 1`, `REINDEX TABLE CONCURRENTLY t`→NoTx; `SET search_path TO a`→Session.
- [ ] `TestTxPlan`: MySQL `[UPDATE…, TRUNCATE t]` open=false manual=true → commitsAt=1; manual=false → -1; open=true `[TRUNCATE t]` → 0; `[COMMIT, TRUNCATE t]` open=true → -1. Postgres open=true `[VACUUM]` → noTxAt=0; open=false manual=true `[UPDATE…, VACUUM]` → noTxAt=1.
- [ ] Implement on `words()`/`Classify`: Read when `Classify` says read; Write is the fallback. Commit.

### Task 2: transaction state in the session

**Files:** `internal/db/tx.go` (state), `internal/db/run.go` (`run` with pin), `internal/db/session.go` (fields, `Release`/`Close`); tests in `internal/db/db_integration_test.go`, `internal/db/pg_integration_test.go` (`-tags integration`).

**Produces:**
```go
type TxWrite struct{ SQL string; Affected int64 }
type TxState struct {
    Open, Failed bool
    Since        time.Time
    Writes       []TxWrite
    Lost         string // why an open transaction ended without COMMIT/ROLLBACK from omasql; reported once
}
func (s *Session) SetManualCommit(on bool)
func (s *Session) Tx() TxState              // snapshot; clears Lost
func (s *Session) Commit(ctx context.Context) (rolledBack bool, err error) // rolledBack: Postgres failed state
func (s *Session) Rollback(ctx context.Context) error
func (s *Session) TxAlive(ctx context.Context) error // pooled check; marks Lost when the pinned connection is gone
```
- [ ] Integration tests, each engine (`TestManualCommit*`): manual on, `UPDATE` → `Tx().Open`, 1 write with Affected; a second pooled read (`FetchPage`/`query`) doesn't see it; `Rollback` → value unchanged, closed. Manual on, `UPDATE nosuch SET a=1` (error) → closed. Manual off, typed `BEGIN`, `UPDATE`, `COMMIT` → open then closed, value changed. Reads in manual mode don't open. Postgres: in tx, `SELECT 1/0` → `Failed`; `Commit` → `rolledBack=true`, closed. Kill the pinned connection from the pool (`KILL <id>` / `pg_terminate_backend`) → `TxAlive` → `Tx().Lost != ""`, closed.
- [ ] Implement: in `run` when pin: compute `Effect`; manual && !open && Write → exec `BEGIN` first (remember auto); skip `useSQL` when `Failed`; after the statement: Postgres reads `TxStatus` via `conn.Raw` (`'I'` closed, `'T'` open, `'E'` failed); MySQL updates from the effect (Begin→open, End/ImplicitCommit→closed; `SET autocommit=0` keeps it open across COMMIT until `autocommit=1`); MySQL error 1213 → closed with Lost `deadlock — the server rolled the transaction back`; append a `TxWrite` for Write effects while open; auto-begun + error → `ROLLBACK`, closed; broken pinned connection → closed with Lost. `Commit`/`Rollback` run on the pinned connection under `pinMu`. `TxAlive` uses `pinMu.TryLock` (skip while a statement runs) and `SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE ID = ?` / `SELECT count(*) FROM pg_stat_activity WHERE pid = $1`.
- [ ] `make test` and `make test-integration` pass; commit.

### Task 3: config

**Files:** `internal/config/config.go`, its test.
- [ ] `ManualCommit *bool \`toml:"manual_commit"\`` and `func (c Connection) UsesManualCommit() bool` (explicit value, else `Env` is staging or production). Test the three envs and an explicit false on production. Commit with Task 4.

### Task 4: UI — badge, toggle, commit and roll back

**Files:** create `internal/ui/tx.go`, test `internal/ui/tx_test.go`; modify `backend.go` (Session gains `SetManualCommit`, `Tx`, `Commit`, `Rollback`, `TxAlive`), `app.go` (Model fields `tx db.TxState`, `manual bool`, `txTicking bool`; header; modal kinds `modalTxCommit`, `modalTxRollback`; `act` routing), `query.go` (`queryDoneMsg` carries `tx db.TxState`), `keymap.go` (Universal `toggle_manual_commit` `ctrl+t`, listed in `editorUniversal`), `app_test.go` fake (records statements, scripted `TxState`).
- [ ] Tests (`TestTx*`): run result with `tx.Open` shows `TX 1 writes · 0:00` in the header; `c` in the results pane opens the review listing the write and, on staging, needs the typed name; confirming calls `Commit` and clears the badge; `D` → `roll back 1 writes?` → `y` calls `Rollback`; `ctrl+t` flashes `manual commit on`/`off` and calls `SetManualCommit`; connect to a staging connection calls `SetManualCommit(true)`, local `false`; Query tab title shows `· manual`; a run returning `Lost` flashes it; failed state badge text.
- [ ] Implement; tick every second while open (re-render, and every 15th tick runs `TxAlive` then `Tx()`). `make test`; commit.

### Task 5: UI — guards and confirmations

**Files:** `internal/ui/tx.go`, `query.go` (`startRun`), `app.go` (quit, connect, render of `modalCommit`), `readonly.go` (`W`; re-apply `SetManualCommit` on the successor).
- [ ] Tests: open tx + quit → guard `c review & commit · r roll back · esc cancel`; `r` rolls back then quits; open tx + connect → guard before dialling; `W` → guard, and after the swap `SetManualCommit` called on the new session; manual on, staging, `DELETE FROM t` → y/n not typed; same with MySQL `DROP TABLE t` → typed; MySQL open tx + run-all `[UPDATE…; TRUNCATE t]` → confirm shows the implicit-commit line before anything runs; Postgres open tx + `VACUUM` → refusal flash, nothing run; Data-tab commit review shows the lock warning while open.
- [ ] Implement; `make test`; commit.

### Task 6: docs, smoke, release

- [ ] README (Keys row for `ctrl+t` and `c`/`D` in results, a short "Transactions" section, `manual_commit` in Connections), SPEC (query editor paragraph, keys table, connection field). Commit.
- [ ] tmux smoke on MySQL and Postgres test containers: manual on via `ctrl+t`, UPDATE, badge, `D`, UPDATE, `c`, typed `BEGIN`, quit guard.
- [ ] Push; CI green; tag `v0.4.0`; `go install …@v0.4.0` reports it.
