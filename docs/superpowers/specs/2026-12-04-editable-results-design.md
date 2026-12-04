# Editable query results — design

The user asked to keep going through the roadmap; the calls below are mine.

## Why

Today query results are read-only ("open the table from [2] to edit it").
The common case is `SELECT * FROM orders WHERE customer_id = 42`, spotting
a wrong value, and wanting to fix it right there instead of finding the
same rows again in the Data tab with a filter.

## Goals

- Edit cells, set NULL and delete rows in a query result, with the Data
  tab's stage → review → commit flow, keys and undo.
- Never update a row other than the one shown.

## Non-goals

- Results of joins, aggregates, `DISTINCT`, `UNION`, CTEs, views, or tables
  without a primary key (read-only, with the reason shown).
- Adding rows from results (`o`/`O`): that stays in the Data tab.
- Editing computed or aliased columns.

## Anti-goals

- A write to the wrong row or column because a result column was mistaken
  for a table column (aliases, expressions, `*` expansion).
- Staged edits lost silently (re-run, quit, connection switch).

## Approaches

1. **Parse the statement and map columns by position (chosen).** A result is
   editable when its statement is `SELECT <items> FROM <one table> [alias]`
   followed only by `WHERE`/`ORDER BY`/`LIMIT`/`OFFSET`/`FETCH`/`FOR`.
   Each select item is a bare column (`c`, `t.c`, `c AS c`), a star (`*`,
   `t.*`, expanded from the table's columns in order), or anything else
   (read-only). The expansion must match the result's column count and
   names exactly, and include the whole primary key; otherwise the result
   is read-only. Works the same on MySQL, MariaDB and Postgres.
2. Driver metadata (origin table/column per result field). pgx exposes it;
   go-sql-driver/mysql doesn't. Rejected: MySQL would need approach 1
   anyway.
3. Re-open the rows in the Data tab with a generated filter. Rejected: loses
   the query's columns and order; it's what users can already do.

## Behaviour

- After a result with rows arrives, its statement is parsed; if it names a
  single table, the table's columns are loaded (pooled, like the Data tab)
  and mapped. Until then, or if not editable, edit keys flash the reason
  (e.g. `joins can't be edited — open the table from [2]`).
- Unqualified table names resolve against the database (schema) selected
  when the statement ran.
- Editable: edit cell (`i`, `e` for $EDITOR), set NULL, delete rows (`dd`, `d` on a
  selection), undo/redo. Read-only columns flash `<col> isn't a column of
  <table> — read-only`. `o`/`O` flash that rows are added from the Data tab.
- `c` / `D` in the results pane act on staged result edits first; with none
  staged they commit / roll back the editor transaction, as today.
- Commit, following the editor:
  - **Manual mode on, or a transaction open:** the statements join the
    editor's transaction on its connection (auto-`BEGIN` if needed), inside
    a savepoint: if any `UPDATE`/`DELETE` doesn't match exactly one row, the
    savepoint is rolled back and nothing from this batch stays. They count
    as writes on the badge; `c` later commits them with the typed name.
    The review confirms with y/n.
  - **Otherwise:** the Data tab's commit (own transaction on a pooled
    connection, one-row check, typed name off local).
- After a successful apply, the statement is re-run on the editor's
  connection and the result replaced, so what's shown is what the server
  has (inside the transaction, it sees the uncommitted values).
- Staged result edits block, with the Data tab's message: running another
  statement, switching between results, quitting (y/n), switching
  connection and `W`.
- Postgres failed transaction: commit refused with the roll-back hint.

## Left to the builder

- Parser shape (a small tokenizer that keeps quoted identifiers).
- Where the mapping lives (db package, unit-tested).
