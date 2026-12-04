# omasql

[![CI](https://github.com/mattlibera/omasql/actions/workflows/ci.yml/badge.svg)](https://github.com/mattlibera/omasql/actions/workflows/ci.yml)

A lazygit-style MySQL, MariaDB, PostgreSQL and SQLite client for the terminal: numbered panels, vim keys, staged edits you review before committing. It runs on any Linux (and should on macOS), and is at its best on [Omarchy](https://omarchy.org), where its colours follow the Omarchy theme live.

![omasql: browse tables, filter, follow a foreign key, stage and review edits, run a query, roll back a manual transaction](docs/demo.gif)

<sub>Recorded with `make demo` (VHS) on a seeded SQLite database; see `docs/demo/`.</sub>

## Install

Needs Go 1.27+ (`omarchy pkg add go`, your package manager, or [go.dev](https://go.dev/dl/)).

```sh
go install github.com/mattlibera/omasql/cmd/omasql@latest   # into ~/go/bin
```

Or from a checkout:

```sh
git clone https://github.com/mattlibera/omasql && cd omasql
make install     # ~/.local/bin/omasql + launcher entry (no root)
make package     # Arch/Omarchy: build and install a pacman package with makepkg
```

### Platforms

- **Omarchy:** everything, including live theming, notifications that focus the window when clicked, and a launcher entry.
- **Other Linux:** everything except the Omarchy theme; omasql uses your terminal's colours or `~/.config/omasql/theme.toml`. Notifications use `notify-send`, copying uses `wl-copy` or your terminal's clipboard (OSC 52), and passwords go to the desktop keyring (GNOME Keyring, KWallet).
- **macOS:** builds and should work, but is untested. Passwords go to the Keychain, and there are no desktop notifications yet.
- **Windows:** use WSL.

Optional: `omarchy pkg add mariadb-clients` (or mycli) and `postgresql-libs` (or pgcli) for `shell`, `dump` and `restore`. Browsing, editing, `exec`, export and `import` need no client tools.

The launcher entry opens omasql with `omarchy-launch-or-focus-tui`, so it reuses an open window. Its window class is `org.omarchy.omasql` if you want a Hyprland rule for it, or a keybinding like:

```lua
-- ~/.config/hypr/bindings.lua
o.bind("SUPER + ALT + D", "Database", { tui = "omasql", focus = true })
o.bind("SUPER + SHIFT + CTRL + D", "Database (new window)", { tui = "omasql" })
```

The first focuses an open omasql or starts one; the second always opens another window, for keeping a second connection open (local next to production, say). The launcher entry has a "New window" action too, for launchers that show actions. Each window's title names its connection and database, environment first: `PRODUCTION · shop · laravel — omasql`. Under tmux, `set -g set-titles on` passes it to the terminal, and `#{pane_title}` shows it in your status line.

## Connections

Saved in `~/.config/omasql/connections.toml` (press `e` in panel `[1]` to create and edit it). Passwords are never stored there: use `password = "keyring"`, `"prompt"`, `"none"` or `"cmd:<command>"`.

```toml
[[connection]]
id        = "shop"
name      = "shop (Sail)"
transport = "docker"          # tcp | socket | docker | ssh
user      = "sail"
database  = "laravel"
password  = "keyring"
[connection.docker]
compose_project = "shop"
service         = "mysql"
```

`env = "production"` makes a connection read-only (enforced by the server) unless you set `readonly = false`. On staging and production the query editor also starts in manual commit (see [Transactions](#transactions)); `manual_commit = false` turns that off, `manual_commit = true` turns it on for a local connection.

### PostgreSQL

Add `engine = "postgres"` (the port defaults to 5432). Schemas show up where MySQL databases would: `[2]` lists a schema's tables, and `D` switches schema. The database itself comes from `database =` (default: the user name).

```toml
[[connection]]
id        = "app-pg"
name      = "app (Postgres)"
engine    = "postgres"
host      = "127.0.0.1"
user      = "postgres"
database  = "app"
password  = "keyring"
```

Postgres containers are discovered in `[1]` too, `omasql .` understands `DB_CONNECTION=pgsql`, and `postgres://` URLs work anywhere a connection id does. `shell` and `dump` use pgcli or psql, and pg_dump (`omarchy pkg add postgresql-libs`).

### SQLite

A database file is a connection too: `omasql path/to/app.sqlite` (any SQLite file, or an empty `.sqlite`/`.db` one), `sqlite:///abs/path` URLs, and `omasql .` in a Laravel project with `DB_CONNECTION=sqlite` (`DB_DATABASE`, relative to the project, default `database/database.sqlite`). Press `s` in `[1]` to save one, or add it by hand:

```toml
[[connection]]
id     = "app-lite"
name   = "app (SQLite)"
engine = "sqlite"
path   = "~/code/app/database/database.sqlite"
```

There's no host, user or password. `env`, `readonly` (enforced by SQLite), `manual_commit`, `color` and `group` work as for servers, and opening a path that doesn't exist is an error rather than a new empty database.

- Values are shown exactly as stored: dates stay the text (or number) in the file, and floats round-trip. Editing one cell never rewrites the others.
- Tables without a primary key are editable through SQLite's `rowid`, shown as the first column. Updates and deletes also check every other loaded value, so a row that changed (or was renumbered by `VACUUM`) since it was loaded is refused rather than edited.
- `shell` runs litecli or sqlite3, and `dump`/`restore` use sqlite3 (`omarchy pkg add sqlite`). There's no Processes tab or `tunnel`: there's no server.

## Keys

The basics. `?` shows everything for the panel you're in, and every key can be rebound under `[keybinding.<context>]` in `~/.config/omasql/config.toml`.

| | |
|---|---|
| `1` `2` `3` / `h` `l` | sidebar panels |
| `enter` / `0`, `esc` | into the main view, back out |
| `[` `]` | Data · Structure · Query · Processes tabs |
| `:` / `@` | run a SQL one-liner / command log |
| `W` | toggle read-only for this session (production asks you to type the database name) |
| `K` | view the cell in a pager (JSON pretty-printed) |
| `x` `E` | export the whole table (with your filter and sort) or query result to a file: CSV, TSV, JSON, JSON lines or SQL INSERTs |
| `x` `T` / `B` / `R` | dump the table / the database (schema on Postgres) to a file, or restore a dump into it (runs `omasql dump`/`restore` in the terminal) |
| `x` `I` | import a csv/tsv/jsonl file into the table (runs `omasql import` in the terminal) |
| `f` / `s` | filter rows (`WHERE`, prefilled from the cell) / sort by column |
| `gd` / `gr` / `ctrl+o` | follow a foreign key to the row it references / open the rows that reference this one / jump back (across databases and schemas too) |
| `i` `o` `dd` … `c` | edit, add, delete rows; review and commit |
| `n` | new query (vim editor; `enter` runs the statement under the cursor) |
| `ctrl+t` / `c` `D` in query results | manual commit on/off / commit or roll back the editor's transaction (staged result edits first) |

## Editing query results

The result of a single-table `SELECT` that includes the primary key can be edited like the Data tab: `i` edits a cell (`e` in `$EDITOR`, `ctrl+n` NULL), `dd` deletes a row, `z` undoes, `c` reviews and commits, `D` discards. Plain column references and `*` are editable; aliases and expressions stay read-only. Joins, `GROUP BY`, `DISTINCT`, `UNION`, CTEs, views and tables without a primary key are read-only, and the edit keys say why. New rows are added from the Data tab.

When the editor has a transaction open or manual commit is on, the edits join that transaction (`y` to apply; `c` commits it later with the usual review). Otherwise they commit on their own, like the Data tab. Either way every `UPDATE`/`DELETE` must match exactly one row or the batch is undone, and the statement is re-run afterwards so the grid shows what the server has.

## Transactions

With manual commit on, the first statement in the query editor that writes (or `:`) opens a transaction instead of committing. A `TX 2 writes · 1:05` badge stays in the header from every tab. In the query results, `c` shows what the transaction wrote and commits it (on staging and production you type the database name), and `D` rolls it back. `BEGIN`, `COMMIT` and `ROLLBACK` typed yourself work too, with or without manual commit, and keep the badge in sync.

- Inside a transaction, statements that would otherwise need the database name typed (`DELETE` without `WHERE`, and on Postgres `DROP` and `ALTER`) only ask y/n, since you can still roll them back. MySQL DDL commits on its own, so it still asks for the name, and warns that it will commit your open transaction first.
- Postgres statements that can't run in a transaction (`VACUUM`, `CREATE INDEX CONCURRENTLY`, …) are refused while one is open.
- Quitting, switching connection or pressing `W` with a transaction open asks whether to commit or roll back first.
- If the server drops the connection (a timeout, a restarted container), the badge clears within 15 seconds and says the transaction was lost. omasql doesn't keep idle transactions alive.

## Mouse

Click to focus panels and select rows or cells, click a selected item again to open it, and scroll with the wheel. Hold shift to select text in the terminal. To turn it off:

```toml
# ~/.config/omasql/config.toml
[ui]
mouse = false
```

## Notifications

A query that runs for 10 seconds or more notifies you when it finishes, if omasql isn't the focused window. On Omarchy, clicking the notification brings omasql back. To change the threshold:

```toml
# ~/.config/omasql/config.toml
[notify]
after_seconds = 30   # 0 turns notifications off
```

If you run omasql inside tmux, add `set -g focus-events on` to your tmux config so omasql can tell when you've switched away.

## CLI

```sh
omasql [connection]              # TUI (or a project dir, a SQLite file, a mysql://, postgres:// or sqlite:// URL)
omasql ls [--json]               # saved connections
omasql test <connection>         # check a connection
omasql exec <connection> "sql"   # -f table|csv|tsv|json|jsonl, streamed with no row limit (csv/tsv write NULL as \N, --null to change); --yes for destructive SQL
omasql tunnel <connection>       # forward a local port to it (docker/ssh/socket); -p to pick the port
omasql shell <connection>        # mycli, mariadb or mysql over that tunnel; args after -- go to the client
omasql dump <connection> [tables…] [-o file] [-d db] [-- dump tool args]   # SQL to stdout or a file
omasql restore <connection> <file|-> [-d db] [-- client args]   # load a dump (.sql, .gz, pg_dump -Fc)
omasql import <connection> <table> <file|-> [-d db] [--truncate]   # load csv/tsv/jsonl (.gz too) into a table
```

`restore` loads with the server's own client (mysql/mariadb, psql, or pg_restore for `pg_dump -Fc` archives), decompresses `.gz`, shows progress, and stops at the first error. It asks before loading: production connections need the database name typed, `--yes` skips the question. For a Postgres dump that replaces existing tables, dump with `-- --clean --if-exists`.

`import` reads what `exec` and the TUI export write: the header row names the columns (matched case-insensitively; table columns missing from the file get their defaults, and a header the table lacks is an error rather than silently dropped), `\N` is NULL (`--null`, `--empty-null`), `0x…` is hex in binary columns, and jsonl keys are columns. `--no-header` with `--columns id,-,name` maps headerless files (`-` skips a field). It shows the mapping and the first row, asks like `restore` does (production needs the table name typed), then inserts everything in one transaction with batched multi-row `INSERT`s, so a bad row leaves the table untouched. `--truncate` empties the table first in the same transaction. One caveat for csv/tsv: a CR LF line break inside a value comes back as LF, and a value that is literally `\N` comes back as NULL; use jsonl when that matters.

Anywhere a connection id goes, a project directory (`.`) or a `mysql://user@host:port/db` URL works too. Groups from `~/.my.cnf` appear in `[1]` as unsaved connections; `s` saves one. `shell` and `dump` need a client on your PATH (`omarchy pkg add mariadb-clients`, or mycli). The password goes into a temporary 0600 option file, never onto the command line. On read-only connections `shell` starts the session read-only, but `tunnel` can't enforce that, and says so when it starts.

## Development

```sh
make test               # unit tests
make test-integration   # starts MySQL 8.4, MariaDB 10.11 and PostgreSQL 17 containers and runs integration tests
make testdb-down        # removes them
```

See `SPEC.md` for the design.

## License

MIT — see [LICENSE](LICENSE).
