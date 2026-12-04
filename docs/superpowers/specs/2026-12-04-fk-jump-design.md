# Foreign-key jump (forward) — design

## Why

Walking a Laravel schema in the Data tab should feel like following links:
on `orders.user_id = 42`, one key shows that user; another comes back.
Today that means copying the id, switching tables, and typing a filter.

## Goals

- `gd` on a foreign-key cell opens the referenced table filtered to the
  referenced row(s), cursor on the first.
- `ctrl+o` returns to the previous table with its filter, sort, page and
  cursor as they were. Jumps stack (orders → users → teams, then back twice).
- Works on MySQL, MariaDB and Postgres, including composite foreign keys
  and keys into another database/schema.

## Non-goals

- The reverse direction (rows referencing this one). Sized separately next.
- Guessing relations from names (`user_id` → `users`): only real
  constraints count, so a jump never lands somewhere wrong.
- Jumping from query results (`[3]` grids have no table identity).

## Approaches

1. **Fetch the table's structure when `gd` is pressed (chosen).** One
   extra round-trip on the first jump from a table, cached per db.table
   for the session. Reuses `Session.Structure`, so nothing new to test
   against three servers beyond a schema field.
2. Load foreign keys with the columns on every table open. Costs a query
   on every open, even though most opens never jump.
3. A dedicated foreign-keys-only query. Faster than full Structure, but a
   second copy of the MySQL and Postgres catalog SQL to keep in sync.

## Behaviour

- **Which key:** the foreign key containing the cursor column. If several
  do, the first by name. Composite keys filter on every column, taking
  each value from the current row.
- **Filter:** built with the dialect's `QuoteIdent` and `QuoteLiteral`
  (`"id" = 42 AND …`), so it shows in the filter bar and `f` can edit it.
  Sort is cleared.
- **Other schema:** `ForeignKey` gains `RefSchema` (MySQL
  `REFERENCED_TABLE_SCHEMA`; Postgres the referenced relation's namespace,
  with `RefTable` becoming the bare name). If it differs from the current
  database/schema, the jump switches to it, and `ctrl+o` switches back.
- **Refused, with a flash message:** a NULL cell ("user_id is NULL"); a
  column that isn't part of a foreign key; staged edits (same message as
  switching tables); a static grid; anything while a commit or read-only
  switch is running (`busy()`).
- **Back stack:** a slice of {db, table, kind, where, sort, page request,
  cursor row/col, scroll}. Cleared on connection switch. Going back reloads
  the page from the saved request (data may have changed), then restores
  the cursor clamped to the rows that came back. Opening a table normally
  from `[2]` doesn't clear the stack (as with vim's jump list).
- **Keys:** `gd` and `ctrl+o` in the grid context, rebindable as
  `follow_fk` and `jump_back`; listed in `?` help and the README.

## Left to the builder

Where the stack lives (on `Model` next to `grid`), how the `g` prefix
dispatches `d`, how the referenced table's `kind` is found (from the
table list when it's loaded, else "table"), and tests: unit tests through
the fake backend for jump/back/refusals, and an integration test for
`RefSchema` on all three servers.
