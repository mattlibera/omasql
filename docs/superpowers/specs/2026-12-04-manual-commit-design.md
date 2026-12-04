# Manual commit in the query editor — design

## Why

"Run it, look at the result, then decide" should be the default way to
change data from the editor on anything that isn't local, the same habit
the Data tab already has (stage → review → commit). Today the editor runs
on one pinned connection, so a typed `BEGIN … COMMIT` works, but nothing
shows a transaction is open, there are no keys for it, and quitting,
switching connection or `W` silently roll it back.

## Goals

- A manual-commit mode: the editor opens a transaction before the first
  write; `c` reviews and commits, `D` rolls back.
- Any open editor transaction (manual mode or a typed `BEGIN`) is visible
  everywhere and never lost without asking.

## Non-goals

- Savepoints; a timeout or nag for long-open transactions (the badge shows
  the age instead).
- Manual commit for the Data tab (it already stages), `omasql exec`, or any
  pooled work (exports, dumps, structure, processes).

## Anti-goals

- A transaction rolled back or committed without the user knowing.
- A badge that says "no transaction" while one is open (or the reverse)
  for anything typed in the editor or `:`.

## Constraints

- MySQL and MariaDB: go-sql-driver doesn't expose the server's
  in-transaction flag; DDL and some statements commit implicitly.
- Postgres: pgx reports the exact state (`PgConn().TxStatus()`: idle, in
  transaction, failed). After an error inside a transaction Postgres
  refuses everything until `ROLLBACK` ("failed" state).
- Statements already classify as read / write / destructive
  (`db.Classify`); reuse it.

## Approaches

1. **State in `db.Session`, next to the pinned connection (chosen).** The
   session tracks open/since/statements, auto-`BEGIN`s in manual mode, and
   exposes Commit/Rollback/state. Postgres asks the driver; MySQL tracks
   statements.
2. Track it in the UI: misses `:` one-liners unless duplicated, and
   splits connection lifecycle knowledge across layers. Rejected.
3. Poll the server (`information_schema.innodb_trx`): needs PROCESS on
   MySQL and shows nothing until a row is touched. Rejected.

## Decided (with the user)

- Setting: connection field `manual_commit` (bool, optional). Default on
  for `env` staging and production, off for local. `ctrl+t` in the Query
  tab toggles it for the session (flash says which).
- Reads never start a transaction. The first statement `Classify` calls
  write or destructive, run from the editor or `:` while manual mode is on
  and nothing is open, is preceded by `BEGIN` on the pinned connection.
- Badge in the header, visible from every tab:
  `TX 3 writes · 0:42` (write count, age m:ss); `TX failed — roll back
  (D)` in the error colour for Postgres's failed state.
- `c` / `D` in the Query tab's results pane commit / roll back. `c` shows
  a review first: the statements run in the transaction with rows
  affected, like the Data tab's commit review; confirm runs `COMMIT`. `D`
  asks `roll back N writes?` (y/n). Typed `BEGIN`, `START
  TRANSACTION`, `COMMIT`, `ROLLBACK` keep working and keep the badge in
  sync.
- DDL: on Postgres it's transactional, so it counts as a write and joins
  (or starts) the transaction. On MySQL/MariaDB, DDL with a transaction
  open asks `this commits your open transaction (N statements) first —
  continue?`; with none open it runs as today (no `BEGIN`).
- Confirmations (user's choice of three): inside a transaction, a
  statement `Classify` calls destructive that can still be rolled back
  (any DML; DDL on Postgres) asks y/n instead of the typed database
  name. The typed name moves to `c`: committing on a non-local
  connection asks for it, the same rule (`confirmTarget`) as the Data
  tab's commit review. MySQL/MariaDB DDL can't be rolled back, so it
  keeps the typed name. Outside a transaction nothing changes.
  Rejected: typing the name both before and at commit (twice the typing
  for the same safety); no pre-run prompt at all (a runaway `UPDATE` on
  production holds locks until noticed).
- Quit, switching connection and `W` with a transaction open ask:
  commit / roll back / cancel.
- A Data-tab commit while the editor holds a transaction flashes a
  warning that it may wait on the editor's locks, then proceeds.

## Behaviour details (my calls, check them)

- MySQL/MariaDB tracking, by first keyword(s) of each successful statement
  on the pinned connection: `BEGIN`, `START TRANSACTION` → open;
  `COMMIT`, `ROLLBACK` (not `ROLLBACK TO`) → closed; DDL (`CREATE`,
  `ALTER`, `DROP`, `TRUNCATE`, `RENAME`), `LOCK TABLES`, `SET autocommit
  = 1` → closed (implicit commit). `SET autocommit = 0` → the session is
  "in a transaction" from the next statement on until autocommit=1
  (rare; shown as open).
- The statement that triggered an auto-`BEGIN` failing: roll back
  immediately, so a typo doesn't leave an empty transaction open.
- Other errors inside a transaction leave it open (MySQL keeps it usable;
  Postgres shows the failed badge until rolled back).
- `ctrl+c` cancel inside a transaction: same as an error (open on MySQL,
  failed on Postgres).
- "Run whole buffer" in manual mode: one transaction across all
  statements; stops at the first error and leaves it open.
- Turning manual mode off with a transaction open doesn't commit it; it
  stays open and the badge stays until `c`/`D`.
- Read-only connections: manual mode still applies (writes will fail at
  the server anyway; the failed statement then rolls back the auto-begun
  transaction per above).
- The Query tab title shows `· manual` while the mode is on.
- A broken pinned connection (already replaced on the next statement):
  state resets to closed and the flash says the transaction was lost.
- The review list is what omasql ran in the transaction; statements
  typed before a manual `BEGIN` aren't in it.
- Counts and review cover writes only (what commit makes permanent):
  `TX 3 writes · 0:42`, `roll back 3 writes?`. Reads inside the
  transaction run but aren't listed or counted.
- Session statements don't auto-`BEGIN`: `SET` (except `SET autocommit`),
  `USE`, `KILL`, `SHOW`, `EXPLAIN` without `ANALYZE`. `CALL` does
  auto-`BEGIN` (it may write); a procedure that commits internally can't
  be seen, which is a known limit.
- MySQL/MariaDB implicit commits use the full list, for both tracking and
  the "this commits your open transaction first — continue?" prompt: DDL
  (`CREATE`, `ALTER`, `DROP`, `TRUNCATE`, `RENAME`), `GRANT`, `REVOKE`,
  `CREATE/DROP/ALTER USER`, `SET PASSWORD`, `LOCK TABLES`, `UNLOCK
  TABLES` (when tables were locked), `ANALYZE/OPTIMIZE/REPAIR/CHECK
  TABLE`, `FLUSH`, `LOAD INDEX`, `CACHE INDEX`, `RESET`, `SET autocommit
  = 1`. With no transaction open they run as today.
- Postgres statements that can't run in a transaction (`VACUUM`,
  `CREATE/DROP DATABASE`, `CREATE/DROP INDEX CONCURRENTLY`, `REINDEX …
  CONCURRENTLY`, `ALTER SYSTEM`, `CREATE/DROP TABLESPACE`): with none open
  they run without `BEGIN`; with one open omasql refuses before sending
  (`can't run inside a transaction — commit (c) or roll back (D) first`),
  since Postgres would reject it and fail the transaction.
- A MySQL deadlock (error 1213) rolls the transaction back server-side:
  state becomes closed and the flash says so.
- A transaction that dies while idle (`wait_timeout`,
  `idle_in_transaction_session_timeout`, a dropped tunnel): every 15s
  while one is open, a pooled connection checks the pinned connection's
  id is still alive (MySQL `information_schema.PROCESSLIST`, Postgres
  `pg_stat_activity`; both show one's own sessions without extra
  privileges). If it's gone: badge cleared, flash `the transaction was
  lost (connection closed by the server)`. The check never touches the
  pinned connection, so it doesn't keep the transaction or its locks
  alive past the server's own timeouts.
- On Postgres in the failed state, `COMMIT`/`ROLLBACK` skip the
  `SET search_path` that precedes each statement (it would fail too).
  `COMMIT` there is a rollback server-side; omasql says so.
- The connection-switch prompt comes before dialling the new connection.
  Manual mode survives `W` replacing the session.

## Left to the builder

- Session API names and shape; how the UI learns the state after each
  statement (returned with the result vs. a getter).
- Where the badge sits in the header line and its exact styling.
- The commit/rollback/cancel prompt widget (reuse the existing menu or
  confirm).
