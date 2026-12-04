# SQLite support — exploration

SPEC lists other engines as a non-goal unless they clear the bar Postgres
did: added through the dialect seam without changing the design. This note
checks SQLite against that bar. Nothing is built yet.

## Why it might be worth it

- Laravel 11+ defaults to SQLite (`DB_CONNECTION=sqlite`,
  `database/database.sqlite`). `omasql .` in such a project currently fails
  with "DB_CONNECTION is "sqlite"; omasql supports MySQL, MariaDB and
  PostgreSQL".
- Local tooling, app-embedded databases and test fixtures are often SQLite files.

## Spike results (throwaway, outside the repo)

- **Driver:** `modernc.org/sqlite` v1.64 is pure Go, so the release keeps
  `CGO_ENABLED=0` and a single static binary. A hello-world with it is
  10.6 MB; expect omasql (26 MB now) to grow by roughly 8 MB.
  `mattn/go-sqlite3` needs cgo, so it's rejected.
- **Values:** typed scanning gives `int64`/`float64`/`string`/`[]byte`/nil,
  so text and blobs can be told apart even with SQLite's loose typing. This
  is the same typed path Postgres uses, not MySQL's RawBytes.
- **Cancel:** a cancelled context interrupts the running statement (200 ms
  in the spike). There's no `KILL`; `run` would cancel through ctx for SQLite.
- **Locking:** while the editor holds a write transaction, another
  connection's write waits `busy_timeout`, then fails with `SQLITE_BUSY`.
  Reads still work. This is the same "Data-tab commit may wait on the
  editor's locks" case as today, with a clearer error.

## Fit, area by area

| Area | SQLite | Effort |
|---|---|---|
| Config | `engine = "sqlite"`, `path = "…"`. No host, user, password, keyring, TLS or transports. `env` still works (read-only through `mode=ro`). | small |
| Dialect | `"ident"` quoting, `?` placeholders, no `UPDATE … LIMIT 1` (not in default builds), `main` as the one "database". | small |
| Schema, Structure, References | `sqlite_schema` plus the `pragma_table_info`, `index_list`, `foreign_key_list` table functions. The `CREATE` text is stored verbatim, so the Structure tab is easy. | medium (~300 lines, like `pg_structure.go`) |
| Data grid and paging | Keyset paging on the primary key, or on `rowid` for tables without one, which makes those editable too (except `WITHOUT ROWID` tables and views). | small–medium |
| Editor transactions | DDL is transactional, as on Postgres. The driver doesn't expose the autocommit flag, so tracking is statement-based, as on MySQL. No failed state. | medium |
| Liveness check (`TxAlive`), Processes tab, `tunnel` | Don't apply: hidden or refused. | small |
| Export / import | Generic code works (keep each INSERT under 32766 parameters). | small |
| dump / restore / shell | `sqlite3 path .dump`, `sqlite3`/`litecli` for the shell. `VACUUM INTO` needs no client for a backup copy. | small |
| Project `.env` | `DB_CONNECTION=sqlite` with `DB_DATABASE`, resolved against the project directory (default `database/database.sqlite`). | small |

About 29 places branch on the engine today, mostly `isPG()` in
`internal/db`. Postgres went in over three commits (~1,500 lines). SQLite
looks a bit smaller, since there are no transports, auth, processes or
tunnels.

## Verdict

It clears the bar. Everything goes through the existing seams (Dialect,
per-engine schema and structure queries, the typed value path), and no part
of the UI changes shape: the Processes tab and tunnel simply don't apply.
The costs are about 8 MB of binary and a third engine in the integration
matrix. That third engine needs no container: a temp file is enough.

## Open questions for the user

1. Is it worth ~8 MB of binary? It's pure Go, so the build stays static.
2. Should Laravel's `.env` detection be part of the first cut? It's the
   main reason for doing this.
3. Should tables without a primary key be editable through `rowid`? It's a
   small addition, with one risk: a `VACUUM` from another process between
   loading and committing can renumber rows, and the one-row check wouldn't
   catch that. My lean is yes, with the WHERE also matching the row's old
   values.
