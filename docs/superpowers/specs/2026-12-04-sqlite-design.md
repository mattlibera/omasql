# SQLite — design

Follows `2026-12-04-sqlite-exploration.md`. The user approved the binary
size, Laravel `.env` detection in the first cut, and `rowid` editing with
the old values checked.

## Decided

- **Driver: `github.com/ncruces/go-sqlite3`** (pure Go, through wasm; no
  cgo). The exploration proposed modernc, but a second spike showed that
  both drivers' database/sql layers turn columns declared DATE, DATETIME or
  TIMESTAMP into Go times (and ncruces turns BOOLEAN into bools). That would
  show and write back something other than what is stored. ncruces also
  has a statement API reached through `sql.Conn.Raw`, which gives:
  - each value's storage class and exact bytes;
  - `GetAutocommit` (the exact transaction state, like Postgres's
    TxStatus);
  - `SetInterrupt(ctx)` (cancel without closing the connection).

  Statements that return rows use that API; everything else uses
  database/sql. The cost is ~4 MB more than modernc.
- **Config:** `engine = "sqlite"` and `path = "…"`, where `~` expands.
  There's no transport, host, user, password or ssl (`password` defaults to
  `none`). `env`, `readonly`, `manual_commit`, `color` and `group` still
  apply. A missing file is an error: omasql never creates a database by
  opening it.
- **Read-only:** opened with `mode=ro`, so SQLite enforces it. `W` works as
  for the other engines.
- **"Database" level:** the attached schemas from `PRAGMA database_list`,
  except `temp`, which in practice is `main`.
- **Values:** NULL, INTEGER and FLOAT keep their type: floats are rendered
  with Go's shortest exact form so they round-trip; ints as is. TEXT is
  passed as is, and BLOB is binary. Original values carry their type as
  arguments when they're matched (`Value.Kind`), so comparisons work even
  in columns with no declared type.
- **Tables without a primary key** (always rowid tables, since `WITHOUT
  ROWID` needs one) get a leading `rowid` column marked as the key. It uses
  `_rowid_` or `oid` when a real column is named `rowid`, and isn't
  editable at all when all three names are taken. Updates and deletes keyed
  on it also match every other loaded column (`col IS ?`), so a `VACUUM`
  that renumbered rows can't make an edit land on another row. They fail
  the one-row check instead. Views stay read-only.
- **Editor:** cancel interrupts the statement. Transaction state is read
  from `GetAutocommit` after every statement; there's no failed state, and
  an interrupted write inside a transaction that SQLite rolled back is seen
  as closed. DDL is transactional (writes, like Postgres). `VACUUM`,
  `ATTACH` and `DETACH` can't run inside a transaction and are refused while
  one is open. There's no liveness check: it's a local file.
- **Rows affected** come from `changes()` only when `total_changes()` moved,
  so DDL doesn't report a stale count.
- **Structure:**
  - Columns from `pragma_table_xinfo`; indexes from `pragma_index_list` and
    `pragma_index_info`; foreign keys from `pragma_foreign_key_list` (a
    missing target column means the parent's primary key).
  - Triggers and the `CREATE` text from `sqlite_schema`.
  - ReferencedBy scans `pragma_foreign_key_list` over all tables.
- **Not applicable, and saying so:** the Processes tab, `omasql tunnel`,
  docker and ssh.
- **CLI:**
  - `shell` runs `litecli` if installed, else `sqlite3` (`-readonly` when
    read-only).
  - `dump` runs `sqlite3 <path> .dump`, and `restore` feeds the dump to
    `sqlite3`.
  - `test`, `exec`, `export` and `import` work as for the other engines.
- **Opening a file directly:** `omasql path/to/app.sqlite` (any existing
  file ending `.sqlite`, `.sqlite3` or `.db`) and `sqlite:///abs/path` URLs
  give an unsaved connection. `s` saves it.
- **Laravel `.env`:** `DB_CONNECTION=sqlite` uses `DB_DATABASE`, resolved
  against the project directory, defaulting to
  `database/database.sqlite`.
- **Editable query results:** SQLite identifiers are case-insensitive,
  quoted or not. Quoting is `"…"`, `` `…` `` and `[…]`; strings are `'…'`
  without backslash escapes.

## Left to the builder

- Which file holds what (`internal/db/sqlite*.go`).
- How row-returning queries share the raw path (run, FetchPage, Stream).
