# omasql — spec

A keyboard-driven TUI MySQL/MariaDB, PostgreSQL and SQLite client for Omarchy. Basically TablePlus in a terminal: a saved list of connections, a table browser, a data grid you can edit, and a query editor. It uses the Omarchy theme and follows theme changes live.

## 1. Positioning and non-goals

**What it is:** a MySQL/MariaDB client that also speaks PostgreSQL, with first-class support for local, Docker, and SSH-tunnelled connections.

**Postgres (`engine = "postgres"`):** the same UI over a `Dialect` seam, which covers quoting, placeholders, statement splitting and qualification. Postgres *schemas* sit where MySQL *databases* do: `[2]` browses a schema and `D` switches schema. The Postgres database is fixed per connection, as in TablePlus. Everything else works on both engines:
  - keyset paging, filter and sort, and edits with commit review (no `LIMIT 1`, so the exactly-one-row check does the guarding);
  - cancel (`pg_cancel_backend`), and read-only (`default_transaction_read_only`) with `W`;
  - the Structure tab (built from the catalog, with a `CREATE TABLE` that replays) and the Processes tab (`pg_stat_activity`);
  - Docker discovery (postgres, postgis, timescaledb and pgvector images, with `POSTGRES_*` credentials), `.env` (`DB_CONNECTION=pgsql`), `postgres://` URLs, and Unix sockets in `/run/postgresql`;
  - `shell` and `dump` (pgcli or psql, and pg_dump, with a temporary `PGPASSFILE` and read-only via `PGOPTIONS`).

**SQLite (`engine = "sqlite"`, `path = …`, or a file/`sqlite://` URL/Laravel `.env` directly):** the same UI again through the seam (design: `docs/superpowers/specs/2026-12-04-sqlite-design.md`). The driver is `ncruces/go-sqlite3`, which is pure Go, so the build stays static.
  - Row queries use its statement API, so values keep their stored type and bytes; its database/sql layer would turn DATETIME columns into times.
  - The editor's transaction state comes from `sqlite3_get_autocommit`, cancel interrupts in-process, and read-only is `mode=ro`.
  - Tables without a primary key are keyed on `rowid`, with every other loaded value matched on update and delete.
  - `main` sits where a MySQL database would. There's no Processes tab, tunnel or liveness check.

**Non-goals for v1:**
- Engines beyond MySQL/MariaDB, PostgreSQL and SQLite. sqlit goes multi-engine and ends up as a lowest-common-denominator UI. Postgres and SQLite were added through the dialect seam without changing the design, and any further engine has to clear the same bar.
- Schema design or ERD tooling.
- Being a general shell REPL. `mycli` already does that, and we can hand off to it (see §8).

## 2. Stack

| Concern | Choice | Why |
|---|---|---|
| Language | **Go** | Single static binary that starts fast. Mature pure-Go MySQL driver, so no libmysqlclient. Docker and SSH libraries are first-party quality. Go is already installed. |
| TUI | **Bubble Tea + Lip Gloss + Bubbles** (charm v2) | Same family as `gum`, which Omarchy already uses. Good table, textarea and viewport primitives. |
| MySQL | `github.com/go-sql-driver/mysql` | Supports TLS, unix sockets and custom dialers (needed for SSH and Docker). |
| SSH | `golang.org/x/crypto/ssh` + `ssh_config` parser + ssh-agent | Reuses `~/.ssh/config` hosts, keys, `ProxyJump`. |
| Docker | Docker Engine API over `/var/run/docker.sock` | Container discovery and IP/port resolution. Doesn't shell out. |
| Secrets | Secret Service (`go-keyring` → gnome-keyring, already installed) | Passwords never touch the config file. |
| Config | TOML | Matches Omarchy (`colors.toml`, `shell.toml`). |
| Syntax highlighting | `chroma` (MySQL lexer) with a style built from theme colors | |
| File watching | `fsnotify` | Live theme reload. |

Rust + ratatui would also work. Go is the faster path to a polished v1 because of the driver, SSH and Docker libraries.

## 3. Connections

### 3.1 Storage

`~/.config/omasql/connections.toml`, so it's hand-editable and dotfile-friendly:

```toml
[[connection]]
id       = "acme-prod"
name     = "Acme — Production"
group    = "Acme"
color    = "red"            # theme color key, used as the env badge and border tint
env      = "production"     # local | staging | production → drives safety rules (§7)
readonly = true
manual_commit = true        # editor writes wait for c / D (default: on for staging and production)

transport = "ssh"
host      = "127.0.0.1"     # as seen from the bastion
port      = 3306
user      = "app"
database  = "acme"
password  = "keyring"       # keyring | prompt | cmd:<shell cmd> | none
ssl       = "preferred"     # disabled | preferred | required | verify-ca | verify-full

[connection.ssh]
host = "acme-bastion"       # resolved through ~/.ssh/config (user, key, ProxyJump)

[[connection]]
id        = "shop-local"
name      = "shop (Sail)"
transport = "docker"
user      = "sail"
database  = "laravel"
password  = "keyring"

[connection.docker]
container = "shop-mysql-1"       # or match by label:
# compose_project = "shop"
# service         = "mysql"
```

`password = "cmd:op read op://Dev/acme-db/password"` lets 1Password, pass and similar tools work without special-casing.

### 3.2 Transports

| Transport | How it connects |
|---|---|
| `tcp` | Plain host:port. |
| `socket` | Unix socket path, auto-detected from common locations (`/run/mysqld/mysqld.sock`). |
| `docker` | Resolves the container **at connect time** by name, or by compose project + service, since IDs change between `up`s. Uses the published host port if there is one, otherwise the container's bridge IP (routable from the host on Linux). If the container is stopped, it offers to `docker start` it. |
| `ssh` | Opens an in-process SSH tunnel and passes the MySQL driver a custom dialer. No local port is opened. Supports the agent, keys, `ProxyJump`, and keepalive with auto-reconnect. |

### 3.3 Discovery and import (where it beats TablePlus)

- **Docker auto-discovery.** `[1]` lists running `mysql`/`mariadb`/`percona` containers that no saved connection already covers (a saved docker connection resolving to it, or a saved tcp connection to its published port) as dim "unsaved docker" entries. Credentials come from the container env, root first (`MYSQL_ROOT_PASSWORD`, `MYSQL_USER`/`MYSQL_PASSWORD`, `MYSQL_DATABASE`, `MARIADB_*`). `space` connects; `s` appends it to `connections.toml` with `password = "cmd:docker exec <container> printenv <VAR>"`, so no secret is written. `R` rediscovers.
- **Project detection.** `omasql .` (or any directory path; also `omasql test .` / `omasql exec .`) reads the project's `.env` (`DB_URL`, or `DB_CONNECTION`/`DB_HOST`/`DB_PORT`/`DB_DATABASE`/`DB_USERNAME`/`DB_PASSWORD`/`DB_SOCKET`) and opens an unsaved connection. A non-local `DB_HOST` such as Sail's `mysql` resolves to the running compose service from that directory. `s` in `[1]` saves it, with the password going to the keyring. It never writes to `.env`, and only runs when you ask for a directory, never automatically.
- **Imports:**
  - `~/.my.cnf`: `[client]`, with `[mysql]` filling gaps, and each `[client<suffix>]` group appear in `[1]` as unsaved entries, like discovered containers. `s` saves one, and its password goes to the keyring. `host=localhost` means the socket, as with the mysql client. Entries that a saved connection already reaches are hidden.
  - `.env`: covered by `omasql .`.
  - URLs: `mysql://user[:pass]@host:port/db?ssl=…&socket=…` works anywhere a connection id does (TUI, `exec`, `tunnel`, …).
  - TablePlus exports are encrypted, so importing from TablePlus is out of scope.
- **Data import:** `omasql import` (and `x` → `I`) loads csv/tsv/jsonl into an existing table. File columns map to table columns by header, case-insensitively; a header the table lacks is an error, and table columns not in the file keep their defaults. `\N` is NULL and `0x…` is hex in binary columns, so what export writes reads back exactly (MySQL `CHECKSUM TABLE` matches after a round trip), except that csv/tsv turn CR LF inside a value into LF and read a literal `\N` string as NULL (jsonl has neither problem). Rows go in through multi-row parameterised `INSERT`s (≤500 rows, ≤10k parameters, ≤4 MB each) in one transaction, so a failure rolls everything back, including `--truncate`'s `DELETE`. No `LOAD DATA LOCAL INFILE` or `COPY`: those need server settings or protocol support that a tunnelled, possibly read-only-by-default session can't count on.

## 4. UI

### 4.0 Design stance: "lazygit for MySQL"

omasql should feel like a sibling of lazygit and lazydocker. If you know lazygit, you should already know most of omasql. That means copying its model wholesale:

- **Numbered panels.** Stacked panels down the left (`1`–`3`) with one big main view on the right (`0`). `h`/`l` cycle the sidebar panels only, and `j`/`k` move within one. The main view is never in the `h`/`l` cycle: you enter it with `⏎` on a table (or `0`), use `hjkl` inside it, and leave with `esc`.
- **Instant preview.** Moving onto a table shows its rows in the main view without opening anything, the way moving onto a file shows its diff.
- **Drill in, then back out.** `⏎` on a table focuses its grid, the way `⏎` on a file opens the staging view. Inside the grid, keys are grid-specific. `esc` goes back to the sidebar.
- **Contextual single-letter verbs** with lazygit's meanings wherever an analogue exists: `c` commits, `d` deletes or discards, `e` edits, `n` creates, `y` opens the copy menu, `z` undoes, `space` toggles, `v` range-selects.
- **`x` opens the menu and `?` lists every binding for the context.** The footer shows the most important keys.
- **An `@` command log**, which shows every SQL statement omasql ran on your behalf, just as lazygit shows the git commands it ran.
- **Keybinding config shaped like lazygit's:** `[keybinding.universal]`, `[keybinding.tables]`, `[keybinding.grid]`, and so on.

**Compared with the existing tools:** sqlit (Python/Textual, multi-engine) is the one that hasn't clicked. lazysql is lazygit-inspired, but it uses lazygit's look more than its key grammar. Neither has a staged edit → review → commit flow, Docker discovery, keyring-backed secrets, or a command log. Those, plus being *actually* lazygit-shaped, are omasql's reason to exist.

### 4.1 Layout

```
┌ omasql ─ ● Acme — Production [PROD · RO] ──────────────────────────────────┐
╭─[1] Connections ───────╮╭─[0] Data ─ Structure ─ Query 1 ─────────────────────╮
│ ● Acme — Production    ││ status = paid ▸ created_at > 2026-11-01            │
│   shop (Sail) 🐳       ││ id    customer_id  total    status     created_at  │
╰────────────────────────╯│ 9812  441          129.00   paid       2026-11-30  │
╭─[2] Tables: acme ──────╮│ 9811  17            64.50 ● refunded   2026-11-30  │  ← ● pending edit
│ ⌕                      ││ ...                                                │
│   customers       12k  ││                                                    │
│ ▸ orders          1.2M ││                                                    │
│   order_items     3.4M ││                                                    │
│   users            9k  ││                                                    │
╰────────────────────────╯│                                                    │
╭─[3] Queries ─ History ─╮│                                                    │
│   daily revenue.sql    ││                                                    │
╰────────────────────────╯╰────────────────────────────────────────────────────╯
 ⏎ browse  / filter  [ ] tab  n new query  y copy  c commit (1)  x menu  ? keys  @ log
```

- **Left panels, top to bottom:** `[1]` Connections (collapsed to the active one when not focused), `[2]` Tables (the database is switched from the panel's `x` menu or with `D`; fuzzy filter with `/`; approximate row counts), `[3]` Queries/History (two tabs switched with `[`/`]`, like lazygit's Files/Worktrees/Submodules). The focused panel has an `accent` border.
- **Main view `[0]`:** shows Data, Structure, or a Query result, switched with `[`/`]`. It always reflects the item selected in the sidebar until you drill in.
- **Screen modes:** `+`/`_` cycle normal → half → fullscreen main view, as in lazygit.
- **The env badge and top border use the connection's color.** Production looks visibly different at a glance.
- **Footer:** context key hints, plus the pending-change count.
- **Mouse:** click to focus a panel or select an item or cell. Clicking the selected item again opens it, like `enter`. The wheel scrolls whatever is under the pointer, including the pager and the record view, without moving focus. Like lazygit, it's supported, never required, and can be turned off with `[ui] mouse = false` in `config.toml` (shift-drag still selects text in most terminals while it's on).

### 4.2 Screens

1. **Connection picker** (launch screen, and the expanded Connections panel): grouped saved connections, discovered Docker containers, and recent connections. Fuzzy search with `/`. `n` new, `e` edit, `d` delete, `t` test, `space` connect. `⌃r` switches between recent connections, like lazygit's recent repos.
2. **Data view:** a paginated grid using keyset pagination when a PK exists, with LIMIT/OFFSET as the fallback. `,`/`.` page, `<`/`>` jump to the top or bottom. `f` opens the filter bar, a raw `WHERE` condition prefilled with `` `col` = <value under the cursor> `` (or the current filter), so the common case is `f` then `enter`. An empty filter clears it, and it survives `R`. `gd` on a foreign-key cell opens the referenced table filtered to that row (composite keys filter on every column; a key into another database or schema switches to it). `ctrl+o` goes back, restoring the filter, sort, page and cursor; jumps stack. Foreign keys come from the table's constraints (fetched on the first `gd` and cached per session), never from column names. A NULL cell, a column outside any foreign key, staged edits or a running commit refuse the jump with a message. `gr` goes the other way: it lists the foreign keys that point at this table (one catalog query on the first `gr`, cached; no row counts, since each would be a query per referencing table) and opens the referencing table filtered to this row. With one reference it jumps straight there; with several a menu offers them as `orders.user_id`, `other.refs.user_id` or `orders(a, b)`, keyed `1`–`9`. `ctrl+o` comes back the same way. `s` cycles the current column through ascending, descending and off. When the sort column is `NOT NULL`, paging stays keyset on (sort column, PK); a nullable sort column falls back to OFFSET paging. The status line shows the active filter, and the header marks the sort with ▲/▼. and `x` holds hide-column (`-`), show-all (`=`) and freeze-through-here (`|`), along with the rest. Hidden and frozen columns are remembered per table for the session. Frozen columns stay on the left behind a `│` divider while the rest scroll. `⏎` opens the **record view**, a vertical key/value layout that's useful for wide tables. `x` → `T`/`B`/`R` dump the table or the database (the schema on Postgres) to a file, or restore a dump into it. They hand the terminal to `omasql dump|restore --pause`, so prompts, the restore confirmation, progress and errors look the same as on the CLI, and they wait for `enter` before returning. They need a saved connection. `x` → `I` imports a csv/tsv/jsonl file into the table the same way, through `omasql import --pause`: the mapping preview and confirmation show in the terminal, then the grid refetches. `x` → `E` exports the whole table (honouring filter and sort, streamed, not just the loaded page) or the query result (re-run in full if it was truncated and is read-only) to a file as CSV/TSV (NULL as `\N`), JSON, JSON lines or batched `INSERT`s. The path is prefilled under the XDG Downloads folder. It never overwrites a file, never leaves a partial one, and `ctrl+c` cancels. `K` (vim's "look up"; also in the `x` menu) opens the cell in a full-screen pager: JSON is pretty-printed, binary is shown as an `xxd`-style hex dump, it scrolls with the vim keys, and `y` copies the contents.
3. **Structure view:** the middle tab of `[0]` (Data ─ Structure ─ Query, cycled with `[`/`]`). Columns, indexes, foreign keys, triggers, and `SHOW CREATE TABLE` with syntax highlighting. It follows the selected table, scrolls with the grid's vim keys, and `y` copies the CREATE statement.
4. **Query editor:** a **modal (vim) editor** with normal, insert and visual modes and the common motions and operators (`w b e 0 $ gg G`, `d c y p`, `dd yy`, `u ⌃r`, `o O`, `.` repeat). It has highlighting and completion for tables, columns and keywords from a cached schema. `E` opens the buffer in real `$EDITOR` (nvim) for anything the built-in editor can't do, and the buffer comes back on exit. In normal mode, `⏎` runs the statement under the cursor, and `⌃⏎` (or `⌃x`, for terminals that can't send `⌃⏎`) runs the whole buffer. `⌃s` saves the buffer as a named query. `:` runs a one-off SQL line from anywhere, like lazygit's `:` shell command. Multiple result sets appear as sub-tabs, `EXPLAIN` gets one keypress, and every query has timing and rows-affected. **Manual commit** (`manual_commit`, default on for staging and production, `⌃t` toggles it for the session): the first editor statement that writes is preceded by `BEGIN`, reads never open one, and `c`/`D` in the results commit (after a review listing the writes, with the typed database name off local) or roll back. Typed `BEGIN`/`COMMIT`/`ROLLBACK` are tracked either way: Postgres from the driver's transaction status, MySQL/MariaDB from the statements, including those that commit implicitly. The header badge (`TX 3 writes · 0:42`, or `TX failed` after a Postgres error) shows from every tab. Inside a transaction, destructive statements that can be rolled back confirm with y/n; MySQL DDL keeps the typed name and warns that it commits the open transaction; Postgres statements that can't run in a transaction are refused while one is open. Quit, connection switch and `W` ask to commit or roll back first. Every 15s a pooled connection checks that the editor's connection still exists (without touching it, so idle transactions aren't kept alive) and reports a lost transaction. Design: `docs/superpowers/specs/2026-12-04-manual-commit-design.md`. **Editable results:** a result whose statement is `SELECT <columns or *> FROM <one table> [alias]` followed only by `WHERE`/`ORDER BY`/`LIMIT`/`OFFSET`/`FETCH`/`FOR`, and whose columns include the whole primary key, is edited with the Data tab's keys. Each result column is traced to a table column by position (`*` expanded from the table's columns, names checked against the result); aliases and expressions are read-only, so an edit can't land in the wrong column. Edits join the editor's transaction (inside a savepoint) when one is open or manual commit is on, otherwise they commit on their own; the statement is re-run afterwards. Design: `docs/superpowers/specs/2026-12-04-editable-results-design.md`.
5. **History and saved queries:** per-connection history is an append-only JSONL file per connection under `~/.local/share/omasql/history/` (no SQLite dependency). It is filterable with `/` in panel `[3]`. Saved queries live in `~/.config/omasql/queries/<conn>/*.sql` as plain files.
6. **Process list:** the Processes tab of `[0]`. It refreshes every 2s while visible, keeps the cursor on the same thread, `enter` shows the full statement, and `d` (or `x`) opens a menu for `KILL QUERY` or `KILL` (whole connection).

### 4.3 Editing (TablePlus's best idea, kept)

- Edits **stage** instead of executing immediately. Changed cells get a marker, new rows go in, deleted rows are struck through.
- **The grid mirrors lazygit's staging:** `c` shows the generated SQL (`UPDATE … WHERE pk = …`) for review and runs it in one transaction. `z` undoes the last staged change, `⌃z` redoes it, and `D` discards all of them (with a confirm, like lazygit's `D` reset menu).
- A table with no PK or unique key is read-only in the grid, with a message explaining why.
- Cell editor: inline for short values, `$EDITOR` for long text and JSON. `NULL`, `DEFAULT` and empty string are distinct and set with explicit keys.

### 4.4 Keys

**The rule:** vim-first, and lazygit's meanings wherever an analogue exists. Arrows work too, but only as a convenience. Every key is rebindable in `~/.config/omasql/config.toml`, using lazygit's config structure.

**Universal**

| Key | Action |
|---|---|
| `j`/`k` | Move within a panel |
| `h`/`l` | Previous / next sidebar panel (`[1]`→`[2]`→`[3]`) |
| `1` `2` `3` / `0` | Jump to a sidebar panel / the main view |
| `[` / `]` | Previous / next tab within a panel |
| `⏎` / `esc` | Drill in / back out (never destructive) |
| `/` | Filter the current panel |
| `x` | Menu for the current context |
| `?` | All keybindings for the current context |
| `:` | Run a one-off SQL statement |
| `@` | Command log (SQL that omasql ran) |
| `+` / `_` | Next / previous screen mode |
| `R` | Refresh (schema, row counts, current grid) |
| `⌃r` | Recent connections |
| `q` | Quit (asks first if changes are staged or a transaction is open) |
| `⌃t` | Manual commit on/off for the query editor |

**Tables panel `[2]`**

| Key | Action |
|---|---|
| `space` | Open the table in the main view (pinned) |
| `n` | New query tab prefilled with `SELECT * FROM <table>` |
| `y` | Copy menu: name, `SHOW CREATE`, `SELECT` template |
| `D` | Switch database |
| `d` | Drop or truncate menu (guarded, see §7) |

**Grid (after `⏎`)**

| Key | Action |
|---|---|
| `h j k l`, `w`/`b`, `0`/`$`, `gg`/`G` | Move by cell, column jump, row start/end, first/last row |
| `,` `.` / `<` `>` | Previous / next page; first / last page |
| `⌃f` / `⌃b` | Scroll a screen down / up; at the last or first loaded row, load the next or previous page |
| `H` / `L` | Scroll half a screen of columns left / right |
| `i` / `e` | Edit cell inline / in `$EDITOR` |
| `⌃n` | Set the cell to `NULL` (`DEFAULT` and empty string are in the `x` menu; `⌃d` stays half-screen scroll) |
| `x` | Actions menu for the current cell/row |
| `o` / `O` | New row below / duplicate row |
| `dd` (or `d` on a selection) | Mark rows deleted |
| `space` / `v` | Toggle row selection / range select |
| `y` | Copy menu: cell, row or selection as JSON, CSV, `INSERT`, or Markdown |
| `K` | View cell in the pager (JSON pretty-printed, hex dump for binary) |
| `f` / `s` | Filter (raw `WHERE`, prefilled from the cell) / sort by column (asc → desc → off) |
| `gd` / `ctrl+o` | Follow the foreign key under the cursor to the referenced row / jump back |
| `gr` | Open the rows that reference this one (a menu when several foreign keys point here) |
| `c` | Review and commit staged changes |
| `z` / `⌃z` / `D` | Undo / redo / discard all staged changes |
| `⏎` | Record view for the row |
| `c` / `D` in query results | Commit (after review) / roll back the editor's transaction; staged result edits first |

## 5. Omarchy theming

**Source of truth:** `~/.local/state/omarchy/current/theme/colors.toml`. omasql reads it directly, so it needs no Omarchy template.

| UI role | colors.toml key |
|---|---|
| Base fg / bg | `foreground` / *terminal default bg* (keeps transparency); `background` is used only where a solid fill is needed |
| Panels, alternate rows | `dark_background`, `lighter_background` |
| Focus, borders, keybind hints | `accent` |
| Selection / cursor row | `selection` |
| Dim text, NULL, line numbers | `muted`, `dark_foreground` |
| Pending-change marker | `yellow` |
| Deleted rows, errors, prod badge | `red` |
| Success, inserted rows | `green` |
| SQL keywords / strings / numbers / comments | `magenta` / `green` / `orange` / `muted` (chroma style generated at load) |
| Light vs dark tweaks | `mode` |

- **Live reload:** `fsnotify` watches `~/.local/state/omarchy/current/theme.generation`. Switching themes in Omarchy recolors running omasql instances immediately, with no restart and no hook.
- **Fallback:** without Omarchy, it reads `~/.config/omasql/theme.toml` (same keys), then falls back to the terminal's ANSI 16 colors, which still look right in any terminal theme.
- **Font and glyphs:** uses Nerd Font icons when detected, which Omarchy ships. A plain ASCII mode exists.

## 6. Omarchy integration

- **Packaging:** a `PKGBUILD` (AUR `omasql-bin`), so it can be installed with `yay`.
- **Launcher:** the package ships a desktop entry that uses `omarchy-launch-or-focus-tui omasql`, so the Super+Space launcher and a keybinding focus an existing window instead of opening another. Suggested bindings: `SUPER+ALT+D` (launch or focus) and `SUPER+SHIFT+CTRL+D` (always a new window, via `omarchy-launch-tui`; the desktop entry's `new-window` action does the same). They're documented, not installed automatically. Several connections at once means several windows, not in-app tabs: the window title is `<ENV> · <connection> · <database> — omasql` (env only when not local), so Hyprland and tmux can tell them apart.
- **Window class:** `org.omarchy.omasql` (set by `omarchy-launch-tui`), so Hyprland rules (float/size) can target it.
- **Notifications:** a query that runs for 10s or more (`[notify] after_seconds` in `config.toml`, `0` turns it off) sends a notification when it finishes or fails, unless omasql is focused. Cancelled queries don't notify. Focus comes from terminal focus events, which also cover tmux panes. If the terminal doesn't send them, omasql compares Hyprland's active window with its own, found by walking up the process tree. If it can't tell either way, it doesn't notify. On Omarchy the notification goes through `omarchy-notification-send`, and clicking it focuses the omasql window (`hl.dsp.focus`). Elsewhere it uses `notify-send`.

## 7. Safety

The rules are driven by each connection's `env`:

- `production` turns on `readonly` by default. `W` toggles it for the session only. Turning writes on asks first: on `production` you type the database name, elsewhere it's `y`. The badge then turns red (`WRITES ON`). Turning read-only back on doesn't ask. The pool is reopened on the same transport (an SSH tunnel stays up), so the server enforces whichever mode is active.
- **Unsafe statements are guarded on every connection:** `UPDATE`/`DELETE` without `WHERE`, and `DROP`/`TRUNCATE`/`ALTER`. On `staging`/`production` these require typing the database name to confirm. On `local` the confirmation is a single `y`.
- Every write shows the SQL before it runs (see §4.3). Nothing executes behind your back.
- Sessions on production set `SET SESSION TRANSACTION READ ONLY` when readonly, so the server enforces it too.
- Queries are cancellable with `⌃c`, which sends `KILL QUERY` on a side connection.

## 8. Non-interactive CLI

The same binary works for scripts, other tools and Claude:

```
omasql                         # TUI, connection picker
omasql <conn>                  # TUI, straight into a connection
omasql .                       # TUI, project-detected connection
omasql ls [--json]             # list connections
omasql test <conn>             # connectivity check with transport diagnostics
omasql exec <conn> "<sql>" [--format table|csv|json|tsv]   # also reads SQL from stdin
omasql add / edit / rm <conn>  # not built yet: `e` in [1] opens connections.toml
omasql dump <conn> [tables…]   # wraps mysqldump/mariadb-dump over the same transport
omasql restore <conn> <file|-> [-d db]   # load a dump (.sql/.gz, pg_dump -Fc) with mysql/psql/pg_restore
omasql import <conn> <table> <file|-> [-d db] [--truncate] [--columns …] [--no-header]   # csv/tsv/jsonl into a table
omasql tunnel <conn>           # expose the resolved connection on a local port, print it
omasql shell <conn>            # hand off to mycli/mariadb CLI over the same transport
```

`tunnel` is the escape hatch: any tool (Tinkerwell, a migration script, `mycli`) gets the Docker or SSH resolution for free. `shell` and `dump` run on top of it. They check the credentials through the tunnel first, then run the client: mycli first, otherwise the client matching the server's flavour, with the flavour detected from `--version` because Arch's `mysql` is MariaDB's. The password goes in a temporary 0600 `--defaults-file` that `!include`s the usual option files (`/etc/my.cnf`, `~/.my.cnf`) first, so the connection's password wins over one in `~/.my.cnf` (mycli gets `MYSQL_PWD`, and is skipped by default when the connection requires TLS, since it doesn't get the TLS settings). SIGHUP/SIGTERM are passed to the client and the file is still removed. Read-only connections get `--init-command=SET SESSION TRANSACTION READ ONLY`. `dump` adds `--single-transaction --no-tablespaces`. The client's exit status is passed through, and ctrl+c goes to the client.

## 9. Architecture

```
cmd/omasql            cobra entrypoint (TUI + subcommands)
internal/config       connections.toml, config.toml, keymap
internal/secrets      keyring / prompt / cmd: resolver
internal/transport    tcp, socket, docker, ssh → net.Conn dialers
internal/db           session, schema cache, pagination, change-set → SQL, query cancel
internal/discover     docker containers, .env / compose, ~/.my.cnf
internal/theme        colors.toml loader, fsnotify watcher, lipgloss styles, chroma style
internal/store        history (JSONL) and saved .sql queries
internal/ui           bubbletea models: picker, sidebar, grid, record, structure, editor, palette, statusbar
```

**Design rules:**
- All DB I/O runs off the UI goroutine and returns as `tea.Msg`, so the UI never blocks.
- The schema cache refreshes lazily and on `R`.
- The grid virtualizes rows and renders only the visible window. It holds at most N pages in memory.

## 10. Milestones

1. **M1 — Connect and browse:** config, keyring, tcp/socket/docker/ssh transports, connection picker, sidebar, read-only paginated grid, Omarchy theme with live reload. *Usable daily from here.*
2. **M2 — Query:** the modal vim editor (the largest single piece of work in this milestone), highlighting, `$EDITOR` handoff, `:` one-liners, `@` command log, history, saved queries, cancel, `exec`/`ls`/`test` CLI. The unsafe-statement guard from §7 lands here too, because the editor makes writes possible. Also done: `v`/`V` visual mode (`⏎` runs the selection), `.` repeat, `tab` completion (tables, columns resolved through aliases, keywords), one result per statement switched with `,`/`.`, and `⌃e` for `EXPLAIN`.
3. **M3 — Edit:** staged changes, commit preview, record view, the safety layer. *Done: staging with undo/redo, review + single-transaction commit that rolls back if any row no longer matches, `x` and `y` menus (clipboard via `wl-copy`, OSC 52 fallback), and guards against paging, switching tables or quitting with staged changes.*
4. **M4 — Discovery and polish:** Docker auto-discovery, `omasql .`, structure view, process list, export/yank formats, completion, `tunnel`/`dump`/`shell`, PKGBUILD and launcher.

## 11. Open questions

- ~~What's the reference UX?~~ Decided: lazygit and lazydocker, including their keybindings, vim-first (§4.0, §4.4). sqlit is the anti-reference.
- ~~Shared or per-project connection files?~~ Decided: no. Connections are local to the machine only, like TablePlus (`~/.config/omasql/connections.toml` plus the keyring). `omasql .` still reads a project's `.env` to make a temporary connection, but never writes connection files into a repo.
- ~~Should Postgres be on the roadmap?~~ Decided: yes, added (§1).
