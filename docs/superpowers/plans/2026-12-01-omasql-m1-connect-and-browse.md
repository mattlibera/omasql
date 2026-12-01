# omasql M1 — Connect and Browse Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build a daily-usable, read-only lazygit-style TUI that connects to saved MySQL/MariaDB connections over tcp, socket, Docker or SSH, browses databases and tables, pages through rows in a grid, and follows the Omarchy theme live.

**Architecture:** A single Go binary. Small focused packages handle configuration (`config`, `keymap`), password lookup (`secrets`), the two transports that need setup (`docker`, `sshx`), the MySQL session (`db`) and theming (`theme`). A Bubble Tea UI (`ui`) talks to the database only through a `Backend`/`Session` interface, so it can be tested with fakes. All database I/O runs in `tea.Cmd`s and comes back as messages.

**Tech Stack:** Go 1.27, `charm.land/bubbletea/v2` v2.2.0, `charm.land/lipgloss/v2` v2.1.1, `charm.land/bubbles/v2` v2.2.2, `github.com/go-sql-driver/mysql` v1.11.0, `github.com/zalando/go-keyring` v0.2.8, `github.com/BurntSushi/toml` v1.6.0, `github.com/fsnotify/fsnotify` v1.10.1, `github.com/kevinburke/ssh_config` v1.6.0, `golang.org/x/crypto/ssh` (+ `agent`, `knownhosts`), `github.com/spf13/cobra` v1.10.2. Docker is reached through the Engine HTTP API over the unix socket with `net/http`, with **no Docker SDK dependency**.

**Spec:** `SPEC.md` (§2 stack, §3 connections, §4 UI, §5 theming, §7 safety; M1 scope in §10).

## Global Constraints

- **Module path:** `omasql`. Binary: `omasql`. Entry point: `cmd/omasql`.
- **MySQL/MariaDB only.** Supported: MySQL 8.x and MariaDB 10.11+.
- **M1 is read-only.** No code path in M1 issues INSERT/UPDATE/DELETE/DDL against user data.
- **Connections file:** `$XDG_CONFIG_HOME/omasql/connections.toml` (default `~/.config/omasql/connections.toml`). Local to the machine only. Never written into a project directory.
- **App config:** `$XDG_CONFIG_HOME/omasql/config.toml` (keybindings).
- **Passwords** are never stored in TOML. The `password` field is one of `keyring | prompt | cmd:<shell cmd> | none`, default `prompt`. The keyring service name is `omasql` and the key is the connection `id`.
- **Connection defaults:** `port = 3306`, `ssl = "preferred"`, `env = "local"`, `transport = "tcp"`. `readonly` defaults to `true` when `env = "production"`, otherwise `false`. An explicit value always wins.
- **Omarchy theme source:** `$XDG_STATE_HOME/omarchy/current/theme/colors.toml` (default `~/.local/state/omarchy/current/theme/colors.toml`). The reload trigger is a write to `…/omarchy/current/theme.generation`.
- **Theme fallback order:** Omarchy `colors.toml`, then `$XDG_CONFIG_HOME/omasql/theme.toml` (same keys), then ANSI 16. Missing keys fall back per key. The base background is always the terminal default (none set).
- **Keys:** vim-first with lazygit meanings (SPEC §4.0/§4.4). Every binding goes through `keymap`, and none are hard-coded in `ui`.
- **Integration tests** use build tag `integration` and run against containers started by `scripts/testdb.sh`: MySQL 8.4 on `127.0.0.1:33306` (container `omasql-test-mysql`) and MariaDB 10.11 on `127.0.0.1:33307` (container `omasql-test-mariadb`). Both use root password `omasql` and database `fixture`.
- **Deviation from SPEC §10:** `omasql test <conn>` (an M2 CLI item) is pulled into M1 because it is the end-to-end check for transports. No other CLI subcommands are in M1.

## Review Focus

1. **Password missing from the keyring on first connect** (`password = "keyring"`). Expected: the user is prompted, and the password is saved to the keyring only after a successful connect. Never crash or loop. Test: Task 12, `TestConnectKeyringMissPromptsThenSaves`.
2. **Docker container stopped, missing, or recreated with a new ID by `compose up`.** Expected: a stopped container offers "start it?", a missing one gives a clear error naming what was searched, and a recreated container is found again because lookup is by name or compose labels, never by stored ID. Tests: Task 5, `TestFindByComposeLabels` and `TestAddrStopped`. Task 12, `TestConnectDockerStoppedOffersStart`.
3. **Awkward cell contents.** NULL vs the string `"NULL"` vs an empty string, BLOB/binary data, multi-line text, wide unicode (CJK/emoji), and very long values. Expected: NULL renders distinctly in `muted`, binary renders as `0x…`/`<blob 12 KB>`, newlines render as `↵`, truncation respects display width, and grid columns never misalign. Test: Task 14, `TestCellRendering`.
4. **Partial or odd `colors.toml`** (missing keys, non-Omarchy machine, a theme switch that rewrites files mid-read). Expected: missing keys fall back individually, a parse error keeps the previous palette instead of blanking the UI, and reloads are debounced. Tests: Task 9, `TestParseMissingKeysFallBack`. Task 10, `TestWatchKeepsPaletteOnParseError`.
5. **Identifiers that need quoting**: reserved words, backticks, spaces and unicode in database, table or column names. Expected: browsing and paging work. Test: Task 8, `TestQuoteIdent`, plus the fixture table ``we`ird name`` exercised in `TestFetchPageOddIdentifiers`.

---

## File Structure

```
cmd/omasql/main.go           cobra root: `omasql [conn]`, `omasql test <conn>`, --version
internal/config/config.go    Connection types, defaults, validation, Dir(), Load/Find
internal/keymap/keymap.go    Action names, Defaults(), Merge() from config.toml
internal/secrets/secrets.go  Store interface, keyring store, Resolve()
internal/docker/client.go    Engine API over unix socket: List, Inspect, Start
internal/docker/resolve.go   Find(opts) and Addr(container)
internal/sshx/sshx.go        ssh_config resolution, agent/key auth, known_hosts, ProxyJump, Dial
internal/db/target.go        Connection → Target (network, addr, custom dialer)
internal/db/session.go       Open (DSN, TLS, readonly), Close, Info
internal/db/schema.go        Databases, Tables, Columns, PrimaryKey
internal/db/page.go          QuoteIdent, BuildPageQuery, FetchPage, Value
internal/theme/palette.go    Palette, Parse, Load, ANSI fallback
internal/theme/styles.go     Styles built from a Palette
internal/theme/watch.go      fsnotify watcher with debounce
internal/ui/backend.go       Backend + Session interfaces, real impl adapter
internal/ui/app.go           root model: layout, focus, screen modes, routing, messages
internal/ui/panel.go         generic filterable list panel (used by [1] and [2])
internal/ui/connections.go   [1] Connections panel + connect flow + modals
internal/ui/tables.go        [2] Tables panel + database switch
internal/ui/grid.go          [0] main view: grid, paging, cell rendering, record view
internal/ui/footer.go        footer hints and help overlay (`?`)
scripts/testdb.sh            up|down|seed for the integration containers
testdata/fixture.sql         schema + seed rows used by integration tests
Makefile                     build, test, test-integration
```

The `[3] Queries/History` panel renders as an empty placeholder in M1 so that panel numbering matches the spec. Its content arrives in M2.

---

### Task 1: Scaffold, build and test harness

**Files:**
- Create: `go.mod`, `cmd/omasql/main.go`, `Makefile`, `scripts/testdb.sh`, `testdata/fixture.sql`, `.gitignore`
- Test: `cmd/omasql/main_test.go`

**Interfaces:**
- Produces: `make test` (unit), `make test-integration` (runs `scripts/testdb.sh up` and then `go test -tags integration ./...`), and the fixture schema below.

- [ ] **Step 1:** `git init`, then `go mod init omasql` and add the dependencies at the Tech Stack versions.
- [ ] **Step 2: Write the failing test.** `TestVersionFlag` executes the root command with `--version` and asserts that the output contains `omasql `.
- [ ] **Step 3: Implement** `newRootCmd() *cobra.Command` with `Version` set from `var version = "dev"` (overridable through `-ldflags`).
- [ ] **Step 4: Write `testdata/fixture.sql`** (database `fixture`):
  - `users(id INT AUTO_INCREMENT PK, email VARCHAR(255), name VARCHAR(255) NULL, bio TEXT NULL, avatar BLOB NULL, meta JSON NULL, created_at DATETIME)`. Seed 250 rows. Row 1 has `name = NULL`, row 2 has `name = 'NULL'`, row 3 has `name = ''`, row 4 has the name `'山田 太郎 🍣'` and a multi-line bio, and row 5 has a 3 KB avatar.
  - `order_items(order_id INT, line INT, sku VARCHAR(32), PRIMARY KEY(order_id, line))`. Seed 120 rows (composite-key keyset paging).
  - `audit_log(msg TEXT)`. Seed 30 rows with no PK (offset paging).
  - `` `we``ird name` `` (``id INT PK, `select` VARCHAR(10)``). Seed 3 rows.
  - `CREATE VIEW active_users AS SELECT id, email FROM users WHERE id <= 10`.
  - A second database, `fixture_b`, with one table, `t(id INT PK)`.
- [ ] **Step 5: Write `scripts/testdb.sh up|down`.** `up` starts both containers (exact names, ports and password from Global Constraints) if they aren't running, waits for `mysqladmin ping`/`mariadb-admin ping`, and pipes the fixture in with `docker exec -i`. `down` removes both containers.
- [ ] **Step 6: Verify.** Run `make test`, expecting PASS, then `scripts/testdb.sh up && docker exec omasql-test-mysql mysql -uroot -pomasql -e 'select count(*) from fixture.users'`, expecting `250`.
- [ ] **Step 7: Commit:** `chore: scaffold omasql with test database harness`

---

### Task 2: Connection config

**Files:**
- Create: `internal/config/config.go`
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces:
  ```go
  type Transport string // "tcp" | "socket" | "docker" | "ssh"
  type SSHOpts struct{ Host string `toml:"host"` }
  type DockerOpts struct{ Container, ComposeProject, Service string } // toml: container, compose_project, service
  type Connection struct {
      ID, Name, Group, Color, Env string
      ReadOnly  *bool `toml:"readonly"`
      Transport Transport
      Host string; Port int; Socket string
      User, Database, Password, SSL string
      SSH *SSHOpts `toml:"ssh"`; Docker *DockerOpts `toml:"docker"`
  }
  func (c Connection) IsReadOnly() bool     // explicit value, else Env == "production"
  func (c Connection) Validate() error
  func Dir() string                          // $XDG_CONFIG_HOME/omasql or ~/.config/omasql
  func ConnectionsPath() string              // Dir()/connections.toml
  func LoadConnections(path string) ([]Connection, error) // applies defaults; missing file → empty slice, nil
  func Find(conns []Connection, id string) (Connection, bool)
  ```

- [ ] **Step 1: Write the failing tests.**
  - `TestLoadAppliesDefaults`: a connection with only `id`, `name` and `user` loads with `Port == 3306`, `SSL == "preferred"`, `Env == "local"`, `Transport == "tcp"`, `Password == "prompt"` and `Host == "127.0.0.1"`.
  - `TestReadOnlyDefaults`: production with no `readonly` → `true`. Production with `readonly = false` → `false`. Local with no `readonly` → `false`.
  - `TestValidate`: an empty `id` → error. A duplicate `id` across the file → error mentioning the id from `LoadConnections`. `transport = "docker"` without a container or compose_project+service → error. `ssh` without `[connection.ssh].host` → error. An unknown `ssl` or `password` scheme → error. `password = "cmd:"` with an empty command → error.
  - `TestLoadMissingFile`: a nonexistent path → `nil` error and an empty slice.
  - `TestLoadSpecExample`: the two-connection TOML from SPEC §3.1 loads and validates.
  - `TestDirHonoursXDG`: `t.Setenv("XDG_CONFIG_HOME", tmp)` → `Dir() == tmp+"/omasql"`.
- [ ] **Step 2: Run** `go test ./internal/config/`. Expect FAIL.
- [ ] **Step 3: Implement.** Decode with `BurntSushi/toml` into `struct{ Connection []Connection }`, apply defaults, then validate each connection and check uniqueness.
- [ ] **Step 4: Run tests.** Expect PASS.
- [ ] **Step 5: Commit:** `feat(config): load and validate connections.toml`

---

### Task 3: Keymap

**Files:**
- Create: `internal/keymap/keymap.go`
- Test: `internal/keymap/keymap_test.go`

**Interfaces:**
- Produces:
  ```go
  type Context string // "universal" | "connections" | "tables" | "grid"
  type Action string
  type Keymap struct{ /* context → action → []key */ }
  func Defaults() Keymap
  func (k Keymap) Merge(overrides map[string]map[string]string) error // from [keybinding.<context>] action = "key" or "key1,key2"
  func (k Keymap) Match(ctx Context, key string) (Action, bool)        // checks ctx first, then universal
  func (k Keymap) Keys(ctx Context, a Action) []string                 // for footer/help
  func LoadFile(path string) (Keymap, error)                           // config.toml; missing → Defaults()
  ```
- Default bindings for M1. Key strings use Bubble Tea's `KeyPressMsg.String()` format, and `gg` is a two-key sequence handled by the grid.
  - **universal:** `quit=q`, `down=j,down`, `up=k,up`, `next_panel=l,right`, `prev_panel=h,left`, `focus_1=1`, `focus_2=2`, `focus_3=3`, `focus_main=0`, `enter=enter`, `back=esc`, `filter=/`, `help=?`, `refresh=R`, `screen_next=+`, `screen_prev=_`, `prev_tab=[`, `next_tab=]`
  - **connections:** `connect=space`, `edit_config=e`
  - **tables:** `open=space`, `switch_db=D`
  - **grid:** `left=h,left`, `right=l,right`, `down=j,down`, `up=k,up`, `word_next=w`, `word_prev=b`, `row_start=0`, `row_end=$`, `top=gg`, `bottom=G`, `page_next=.`, `page_prev=,`, `page_first=<`, `page_last=>`, `scroll_left=H`, `scroll_right=L`, `record=enter`, `half_down=ctrl+d`, `half_up=ctrl+u`

  Inside the grid, `h`/`l`/`0` resolve to grid actions before universal ones. That's the lazygit drill-in behaviour.

- [ ] **Step 1: Write the failing tests.**
  - `TestMatchContextBeforeUniversal`: `Match("grid", "l") == "right"` and `Match("tables", "l") == "next_panel"`.
  - `TestMergeOverride`: `{"universal": {"quit": "ctrl+c"}}` → `Match("universal","ctrl+c") == "quit"`, and `q` no longer matches.
  - `TestMergeUnknownActionErrors`: `{"grid": {"teleport": "t"}}` → an error containing `grid.teleport`.
  - `TestLoadFileMissingIsDefaults`.
- [ ] **Step 2: Run.** Expect FAIL. **Step 3: Implement.** **Step 4: Run.** Expect PASS.
- [ ] **Step 5: Commit:** `feat(keymap): lazygit-style default bindings with config overrides`

---

### Task 4: Password resolution

**Files:**
- Create: `internal/secrets/secrets.go`
- Test: `internal/secrets/secrets_test.go`

**Interfaces:**
- Consumes: `config.Connection`
- Produces:
  ```go
  var ErrNotFound = errors.New("secret not found")
  var ErrNeedsPrompt = errors.New("password must be entered")
  type Store interface{ Get(id string) (string, error); Set(id, pw string) error } // Get → ErrNotFound on miss
  func Keyring() Store                                                 // go-keyring, service "omasql"
  func Resolve(ctx context.Context, c config.Connection, s Store) (string, error)
  ```
- Behaviour:
  - `none` → `""`.
  - `prompt` → `ErrNeedsPrompt`.
  - `keyring` → the stored value, or `ErrNeedsPrompt` on a miss.
  - `cmd:X` → runs `sh -c X` with a 10 s timeout and stdin closed, strips one trailing `\n`, and on failure returns an error that includes the trimmed stderr.

- [ ] **Step 1: Write the failing tests.** Call `keyring.MockInit()` in `TestMain`.
  - `TestResolveNone`.
  - `TestResolvePrompt` → `errors.Is(err, ErrNeedsPrompt)`.
  - `TestResolveKeyringHit`.
  - `TestResolveKeyringMiss` → `ErrNeedsPrompt`.
  - `TestResolveCmd` with `cmd:printf 'p@ss\n'` → `p@ss`.
  - `TestResolveCmdFailure` with `cmd:echo nope >&2; exit 3` → an error containing `nope`.
  - `TestResolveCmdTimeout` with `cmd:sleep 30` and a context cancelled at 50 ms → an error within 1 s.
- [ ] **Step 2: Run.** Expect FAIL. **Step 3: Implement.** **Step 4: Run.** Expect PASS.
- [ ] **Step 5: Commit:** `feat(secrets): resolve passwords from keyring, prompt or command`

---

### Task 5: Docker resolution

**Files:**
- Create: `internal/docker/client.go`, `internal/docker/resolve.go`
- Test: `internal/docker/resolve_test.go`, `internal/docker/client_integration_test.go`

**Interfaces:**
- Consumes: `config.DockerOpts`
- Produces:
  ```go
  type PortBinding struct{ ContainerPort int; HostIP string; HostPort int }
  type Container struct{ ID, Name, Image, State string; Labels map[string]string; Env []string; IP string; Ports []PortBinding }
  var ErrNotFound, ErrAmbiguous, ErrStopped error // ErrStopped wrapped in *StoppedError{ID, Name}
  type Client struct{ /* http over unix socket */ }
  func NewClient() (*Client, error) // DOCKER_HOST=unix://… else /var/run/docker.sock
  func (c *Client) List(ctx context.Context) ([]Container, error)            // GET /containers/json?all=1
  func (c *Client) Inspect(ctx context.Context, id string) (Container, error) // GET /containers/{id}/json
  func (c *Client) Start(ctx context.Context, id string) error               // POST /containers/{id}/start
  func Find(cs []Container, o config.DockerOpts) (Container, error)
  func Addr(ct Container) (string, error)
  ```
- **Matching rules:**
  - `Container` matches the name with the leading `/` stripped, exactly.
  - Otherwise `ComposeProject` + `Service` match the labels `com.docker.compose.project` and `com.docker.compose.service`.
  - More than one match → `ErrAmbiguous`, with the names listed.
- **Address rules:**
  - State not `running` → `*StoppedError`.
  - `3306/tcp` published → `"127.0.0.1:<HostPort>"`, or the `HostIP` if it isn't `0.0.0.0`/`::`.
  - Otherwise `"<IP>:3306"`. `IP` comes from the first network in `NetworkSettings.Networks`.

- [ ] **Step 1: Write the failing unit tests**, using in-memory `[]Container`:
  - `TestFindByName`.
  - `TestFindByComposeLabels`: two containers with the same service but a different ID, and only one running, still resolve by labels.
  - `TestFindAmbiguous`.
  - `TestFindNotFoundMessage`: the error names the container or project/service it searched for.
  - `TestAddrPublished`, `TestAddrPublishedSpecificHostIP`, `TestAddrBridgeIP`.
  - `TestAddrStopped`: `errors.As` gives a `*StoppedError` with the ID.
- [ ] **Step 2: Write the failing client test.** `TestClientAgainstFakeSocket` starts an `httptest.Server` on a unix listener in `t.TempDir()`, serves canned `/containers/json` and `/containers/x/json` JSON (in the Docker API shape), and asserts that the parsed `Container` fields, including `Env` and `Ports`, come through.
- [ ] **Step 3: Run.** Expect FAIL. **Step 4: Implement.** Use the unversioned API path, so the daemon's default is used.
- [ ] **Step 5: Write the integration test** (`//go:build integration`). `TestResolveTestContainer` runs `List`, then `Find{Container:"omasql-test-mysql"}`, then `Inspect`, then `Addr`, and expects `127.0.0.1:33306`.
- [ ] **Step 6: Run** `go test ./internal/docker/` and `go test -tags integration ./internal/docker/`. Expect PASS.
- [ ] **Step 7: Commit:** `feat(docker): resolve MySQL containers via the Engine API`

---

### Task 6: SSH dialing

**Files:**
- Create: `internal/sshx/sshx.go`
- Test: `internal/sshx/sshx_test.go` (includes an in-process test SSH server helper)

**Interfaces:**
- Produces:
  ```go
  type HostConfig struct{ Alias, HostName, User string; Port int; IdentityFiles []string; ProxyJump string }
  func ResolveHost(alias string, cfg *ssh_config.Config) HostConfig // HostName defaults to alias, Port to 22, User to $USER
  type Options struct{ ConfigPath, KnownHostsPath string; Agent agent.ExtendedAgent } // zero → ~/.ssh/config, ~/.ssh/known_hosts, $SSH_AUTH_SOCK
  func Dial(ctx context.Context, alias string, o Options) (*ssh.Client, error)
  type HostKeyUnknownError struct{ Host, Fingerprint string } // SHA256 fingerprint
  ```
- **Auth order:** agent signers, then unencrypted keys from `IdentityFiles` (`~` expanded). An encrypted key with no agent produces an error naming the file and suggesting `ssh-add`.
- **Host keys:** checked with `knownhosts.New`. Unknown host → `*HostKeyUnknownError`. Mismatch → a hard error. **Never** use `InsecureIgnoreHostKey`.
- **`ProxyJump`:** a single hop or a comma chain, each hop resolved through the same config. Each hop dials the next with `client.Dial("tcp", …)` followed by `ssh.NewClientConn`.
- A keepalive goroutine sends `keepalive@openssh.com` every 30 s.

- [ ] **Step 1: Write the failing tests.**
  - `TestResolveHost`: parse `Host bastion\n  HostName 10.0.0.5\n  User deploy\n  Port 2222\n  IdentityFile ~/.ssh/id_x\n  ProxyJump jump` and assert every field. An unknown alias gives HostName = alias and Port = 22.
  - `TestDialDirectTCPIP`: an in-process `ssh` server on `127.0.0.1:0` with an ed25519 host key accepts one test public key and handles `direct-tcpip` by dialing the target. The test's known_hosts holds the server key. `Dial` followed by `client.Dial("tcp", echoAddr)` round-trips bytes.
  - `TestDialUnknownHostKey`: an empty known_hosts → `errors.As` gives a `*HostKeyUnknownError` with `Fingerprint` starting `SHA256:`.
  - `TestDialProxyJump`: two in-process servers, with the alias config using `ProxyJump` to the first. The round-trip succeeds, and the first server logs one `direct-tcpip` to the second.
- [ ] **Step 2: Run.** Expect FAIL. **Step 3: Implement.** **Step 4: Run.** Expect PASS.
- [ ] **Step 5: Commit:** `feat(sshx): ssh_config-aware dialing with known_hosts and ProxyJump`

---

### Task 7: Database target and session open

**Files:**
- Create: `internal/db/target.go`, `internal/db/session.go`
- Test: `internal/db/target_test.go`, `internal/db/session_integration_test.go`

**Interfaces:**
- Consumes: `config.Connection`, `docker.Client`/`Find`/`Addr`/`*StoppedError`, `sshx.Dial`
- Produces:
  ```go
  type DockerAPI interface{ List(context.Context) ([]docker.Container, error) }
  type Deps struct{
      Docker  DockerAPI
      SSHDial func(ctx context.Context, alias string) (*ssh.Client, error)
  }
  type Target struct{ Network, Addr string; Dial func(ctx context.Context, addr string) (net.Conn, error); Close func() error }
  func ResolveTarget(ctx context.Context, c config.Connection, d Deps) (Target, error)
  type Info struct{ ServerVersion string; IsMariaDB, ReadOnly bool }
  type Session struct{ /* *sql.DB, Target, Info, conn */ }
  func Open(ctx context.Context, c config.Connection, password string, t Target) (*Session, error)
  func (s *Session) Info() Info
  func (s *Session) Close() error // closes the DB, then Target.Close
  ```
- **Targets:**
  - `tcp` → `tcp`, `host:port`.
  - `socket` → `unix`, either `Socket` or the first existing path of `/run/mysqld/mysqld.sock`, `/var/run/mysqld/mysqld.sock`, `/tmp/mysql.sock`.
  - `docker` → `tcp`, `Addr(Find(List()))`. `*StoppedError` is propagated unchanged.
  - `ssh` → `Dial` through the SSH client to `host:port`, with `Close` closing that client.
- **Custom dialers** are registered with `mysql.RegisterDialContext("omasql-<n>", …)`, where `n` comes from an atomic counter.
- **SSL mapping** (`mysql.Config.TLSConfig`): `disabled`→`"false"`, `preferred`→`"preferred"`, `required`→`"skip-verify"`, `verify-ca`/`verify-full`→`"true"`.
- **Read-only:** when `c.IsReadOnly()`, set `Params["transaction_read_only"]="1"`. If the first ping fails with MySQL error 1193 (unknown system variable), reopen with `tx_read_only` instead.
- `ParseTime=false`, so values stay raw bytes for display. Pool: `SetMaxOpenConns(4)`, `SetConnMaxIdleTime(5m)`.

- [ ] **Step 1: Write the failing unit tests.**
  - `TestResolveTCP`.
  - `TestResolveSocketAutodetect`: the candidate list is injectable through an unexported var, pointed at a temp file.
  - `TestResolveDockerUsesFake`.
  - `TestResolveDockerStoppedPropagates`.
  - `TestResolveSSHDialsThroughClient`, using `Deps.SSHDial` backed by the Task 6 test server.
  - `TestSSLMapping` (table-driven over the five values).
- [ ] **Step 2: Write the failing integration tests.**
  - `TestOpenMySQL`: `Info.IsMariaDB == false`, and the version starts with `8.4`.
  - `TestOpenMariaDBReadOnlyFallback`: a production connection to `:33307` opens, `Info.ReadOnly == true`, and `CREATE TABLE fixture.x(i int)` fails with a read-only error.
  - `TestOpenMySQLReadOnly`: the same check against `:33306`.
- [ ] **Step 3: Run.** Expect FAIL. **Step 4: Implement.** **Step 5: Run** both suites. Expect PASS.
- [ ] **Step 6: Commit:** `feat(db): resolve transports and open read-only-aware sessions`

---

### Task 8: Schema and paging queries

**Files:**
- Create: `internal/db/schema.go`, `internal/db/page.go`
- Test: `internal/db/page_test.go`, `internal/db/schema_integration_test.go`

**Interfaces:**
- Produces:
  ```go
  type Table struct{ Name, Kind string; ApproxRows int64 } // Kind: "table" | "view"
  type Column struct{ Name, Type string; Nullable bool; PK bool }
  func (s *Session) Databases(ctx context.Context) ([]string, error)                // excludes information_schema, performance_schema, mysql, sys
  func (s *Session) Tables(ctx context.Context, db string) ([]Table, error)         // information_schema.TABLES, ordered by name
  func (s *Session) Columns(ctx context.Context, db, table string) ([]Column, error) // ordinal order; PK from COLUMN_KEY='PRI'
  func QuoteIdent(name string) string                                             // `…` with ` doubled
  type Value struct{ Null bool; Raw []byte; Binary bool }                         // Binary when column type is BLOB/BINARY/VARBINARY/BIT
  type PageRequest struct{
      DB, Table string; Columns []Column; Limit int
      After   []Value // keyset cursor: PK values of the last row on the previous page; nil = first page
      Last    bool    // fetch the final page (keyset: ORDER BY pk DESC, then reverse)
      Offset  int     // used only when no PK
  }
  type Page struct{ Rows [][]Value; HasMore bool; Took time.Duration; Keyset bool }
  func BuildPageQuery(r PageRequest) (string, []any)
  func (s *Session) FetchPage(ctx context.Context, r PageRequest) (Page, error)
  ```
- **Keyset query** (PK columns `p1..pn`):
  - `SELECT <all cols> FROM db.tbl [WHERE (p1,…,pn) > (?,…,?)] ORDER BY p1,…,pn LIMIT Limit+1`.
  - `HasMore` = got `Limit+1` rows, after which the extra row is trimmed.
  - `Last` → `ORDER BY p1 DESC,…,pn DESC LIMIT Limit`, with the rows reversed before returning.
- **No PK** → `LIMIT Limit+1 OFFSET Offset` with no `ORDER BY`. `Keyset=false`, which the UI shows as "unordered".

- [ ] **Step 1: Write the failing unit tests.**
  - `TestQuoteIdent`: `users`→`` `users` ``, ``we`ird name``→``` `we``ird name` ```, `select`→`` `select` ``, and `山田`→`` `山田` ``.
  - `TestBuildPageQueryKeysetFirst`, `TestBuildPageQueryKeysetAfterComposite` (asserts `(` `order_id`,`line` `) > (?,?)` and the args), `TestBuildPageQueryLast`, and `TestBuildPageQueryOffsetNoPK`. These compare exact SQL strings.
- [ ] **Step 2: Write the failing integration tests** (both servers, table-driven by port).
  - `TestDatabases` contains `fixture` and `fixture_b`, and not `mysql`.
  - `TestTables` lists `active_users` with Kind `view`, plus `users`, `order_items` and `audit_log`.
  - `TestColumnsPK`: `order_items` has two PK columns.
  - `TestFetchPageKeysetWalk`: walking `users` in pages of 100 yields 100, 100 and 50 rows, and `HasMore` is false on the last page.
  - `TestFetchPageLast`: the final page of `users` with Limit 100 ends with id 250.
  - `TestFetchPageNullVsStrings`: row 1 has `Null=true`, row 2 has `Raw="NULL"` with `Null=false`, and row 3 has `Raw=""` with `Null=false`.
  - `TestFetchPageBinary`: row 5's avatar is `Binary=true` with `len(Raw)==3072`.
  - `TestFetchPageOddIdentifiers`: ``we`ird name`` returns 3 rows.
  - `TestFetchPageNoPK`: `audit_log` with offset paging returns 30 rows across two pages of 20, with `Keyset=false`.
- [ ] **Step 3: Run.** Expect FAIL. **Step 4: Implement.** Scan into `[]sql.RawBytes`, copy them, and map nil to `Null`. **Step 5: Run.** Expect PASS.
- [ ] **Step 6: Commit:** `feat(db): schema introspection and keyset/offset paging`

---

### Task 9: Theme palette and styles

**Files:**
- Create: `internal/theme/palette.go`, `internal/theme/styles.go`
- Test: `internal/theme/palette_test.go`, `internal/theme/styles_test.go`

**Interfaces:**
- Produces:
  ```go
  type Palette struct{
      Mode string
      Accent, Selection, Muted, Background, DarkBackground, LighterBackground,
      Foreground, DarkForeground, Red, Yellow, Orange, Green, Cyan, Blue, Magenta color.Color
  }
  type Source string // "omarchy" | "user" | "ansi"
  func ANSI() Palette                                            // lipgloss.ANSIColor mapping, Mode "dark"
  func Parse(r io.Reader) (Palette, error)                       // missing keys ← ANSI(); bad hex → error
  func OmarchyColorsPath() string                                // $XDG_STATE_HOME/omarchy/current/theme/colors.toml
  func OmarchyGenerationPath() string                            // $XDG_STATE_HOME/omarchy/current/theme.generation
  func Load() (Palette, Source)                                  // fallback order from Global Constraints
  func (p Palette) Named(name string) color.Color                // "red","green",… for connection.Color; unknown → Accent
  type Styles struct{
      Panel, PanelFocused, PanelTitle, PanelTitleFocused, Footer, FooterKey,
      Selected, Cursor, Muted, Null, Error, HeaderCell, Cell lipgloss.Style
      EnvBadge func(colorName string) lipgloss.Style
  }
  func NewStyles(p Palette) Styles
  ```
- **Mapping** follows SPEC §5:
  - Focused border and keys → `Accent`.
  - Cursor row → `Selection` background.
  - Null and dim text → `Muted`.
  - Errors → `Red`.
  - Header cells → `Foreground` bold on `DarkBackground`.
  - **No style sets the base background.**
- Mapping from ANSI index to role: `Accent`=Blue(4), `Selection`=BrightBlack(8) background, `Muted`=BrightBlack(8), `Red`=1, `Green`=2, `Yellow`=3, `Blue`=4, `Magenta`=5, `Cyan`=6, `Orange`=BrightRed(9). `Foreground` and the background colours are `lipgloss.NoColor{}`.

- [ ] **Step 1: Write the failing tests.**
  - `TestParseCatppuccin`: parse the catppuccin `colors.toml` (copy it into `internal/theme/testdata/catppuccin.toml` from `~/.local/share/omarchy/themes/catppuccin/colors.toml`). `Accent` is `#89b4fa`, `Mode` is `dark`.
  - `TestParseMissingKeysFallBack`: TOML with only `accent` set → `Red == ANSI().Red`.
  - `TestParseBadHexErrors`.
  - `TestLoadOrder`: with `XDG_STATE_HOME` and `XDG_CONFIG_HOME` pointed at temp dirs, Omarchy present → `"omarchy"`. Only the user theme present → `"user"`. Neither → `"ansi"`.
  - `TestNamed`.
  - `TestStylesNoBaseBackground`: `NewStyles(p).Cell.GetBackground()` is `NoColor`.
- [ ] **Step 2: Run.** Expect FAIL. **Step 3: Implement.** **Step 4: Run.** Expect PASS.
- [ ] **Step 5: Commit:** `feat(theme): Omarchy colors.toml palette with per-key fallback`

---

### Task 10: Theme live reload

**Files:**
- Create: `internal/theme/watch.go`
- Test: `internal/theme/watch_test.go`

**Interfaces:**
- Produces:
  ```go
  // Watch emits a newly loaded Palette whenever theme.generation (or the user theme.toml) changes.
  // Watches parent directories (files are replaced, not edited). Debounces 150ms. On a parse
  // error it emits nothing and keeps watching. The channel closes when ctx is done.
  func Watch(ctx context.Context) (<-chan Palette, error)
  ```

- [ ] **Step 1: Write the failing tests** (temp `XDG_STATE_HOME`).
  - `TestWatchEmitsOnGenerationChange`: write `colors.toml` with accent `#ff0000`, then write `theme.generation`. Within 1 s a Palette arrives with Accent `#ff0000`.
  - `TestWatchDebounces`: five generation writes within 50 ms produce exactly one emission in a 500 ms window.
  - `TestWatchKeepsPaletteOnParseError`: write invalid TOML and then touch the generation file. Nothing is emitted within 500 ms, and a later valid write still emits.
  - `TestWatchToleratesMissingOmarchyDir`: no Omarchy dir → no error, and the channel stays open until ctx is cancelled.
- [ ] **Step 2: Run.** Expect FAIL. **Step 3: Implement.** **Step 4: Run.** Expect PASS.
- [ ] **Step 5: Commit:** `feat(theme): live reload on Omarchy theme switch`

---

### Task 11: UI shell — layout, focus, keys, footer, help

**Files:**
- Create: `internal/ui/backend.go`, `internal/ui/app.go`, `internal/ui/panel.go`, `internal/ui/footer.go`
- Test: `internal/ui/app_test.go`, `internal/ui/panel_test.go`, `internal/ui/fake_test.go`

**Interfaces:**
- Consumes: `keymap.Keymap`, `theme.Styles`/`Palette`, `config.Connection`, `db.Table`/`Column`/`PageRequest`/`Page`/`Info`
- Produces:
  ```go
  type Session interface{
      Info() db.Info
      Databases(ctx context.Context) ([]string, error)
      Tables(ctx context.Context, db string) ([]db.Table, error)
      Columns(ctx context.Context, db, table string) ([]db.Column, error)
      FetchPage(ctx context.Context, r db.PageRequest) (db.Page, error)
      Close() error
  }
  type Backend interface{
      Connections() ([]config.Connection, error)          // reloads connections.toml each call
      Password(ctx context.Context, c config.Connection) (string, error) // secrets.Resolve
      SavePassword(id, pw string) error
      Connect(ctx context.Context, c config.Connection, password string) (Session, error)
      StartContainer(ctx context.Context, id string) error
      ConnectionsPath() string
  }
  func NewRealBackend() (Backend, error) // wires config, secrets.Keyring, docker.NewClient (lazily; nil-safe if no daemon), sshx.Dial, db.Open
  type Options struct{ Backend Backend; Keymap keymap.Keymap; Palette theme.Palette; ThemeUpdates <-chan theme.Palette; InitialConnection string }
  func New(o Options) Model // tea.Model
  type PaletteMsg theme.Palette
  // panel.go
  type Item struct{ Title, Right string; Dim bool }
  type ListPanel struct{ Title string; Items []Item; Cursor int; Filter string; Filtering bool }
  func (p *ListPanel) Visible() []int // indices matching the case-insensitive fuzzy (subsequence) filter
  func (p ListPanel) View(s theme.Styles, w, h int, focused bool, num int) string
  ```
- **Layout:**
  - The left column is `max(28, width/4)` wide and holds panels `[1]`, `[2]` and `[3]`.
  - When unfocused, `[1]` is 3 lines (the active connection only). `[3]` is 5 lines. `[2]` takes the rest. When `[1]` is focused it expands to `min(len+2, height/2)`.
  - The main view `[0]` fills the right side. The footer is 1 line.
  - The top line shows the connection name and env badge (`EnvBadge(conn.Color)`, with the text `PROD · RO` / `STAGING` / `LOCAL` and `· RO` appended when read-only).
- **Screen modes** cycle normal → half (main view takes 50% of the width) → full (main view only), via `+` (forward) and `_` (back).
- **Focus:**
  - `h`/`l` cycle `[1]`→`[2]`→`[3]`→`[1]` while in the sidebar.
  - `0` focuses the main view, and `esc` from the main view returns to the previously focused sidebar panel.
  - `1`/`2`/`3` jump directly.
- **Panels:** `/` enters filter mode on list panels (typed text filters the list, `esc` clears it, `enter` keeps it). `?` toggles an overlay listing `Keys()` for the focused context plus universal keys. `q` quits.
- **Footer** shows 5–7 hints for the focused context, generated from `Keymap.Keys` so rebinding updates them.
- **Theme:** `PaletteMsg` rebuilds the styles. `Init` starts a cmd that forwards `ThemeUpdates`.
- **Errors** render as a dismissable modal in `Red` (any key closes it).

- [ ] **Step 1: Write a fake backend.** `fake_test.go` holds a `fakeBackend` and `fakeSession`, with in-memory connections, tables and a 250-row page source. It records calls.
- [ ] **Step 2: Write the failing tests.** Drive `Update` with `tea.KeyPressMsg` and a `tea.WindowSizeMsg{Width:120,Height:40}`, then assert on `View()` text and on model accessors (`FocusedPanel() int`, `ScreenMode() int`).
  - `TestFocusCycling`: `l` goes 1→2→3→1 and `h` goes back.
  - `TestNumberJumps`.
  - `TestZeroFocusesMainAndEscReturns`.
  - `TestScreenModes`: `+` ×3 cycles back to normal, and in full mode the View has no `[1]` title.
  - `TestHelpOverlayListsRebound`: with `quit` merged to `ctrl+c`, the `?` overlay shows `ctrl+c` next to quit.
  - `TestFooterReflectsKeymap`.
  - `TestPaletteMsgRestyles`: after a `PaletteMsg` with a different Accent, the focused border in `View()` contains the new colour's escape sequence.
  - `TestListPanelFuzzyFilter`: items `users`, `order_items`, `audit_log` with filter `ori` → only `order_items`.
  - `TestErrorModalDismiss`.
- [ ] **Step 3: Run.** Expect FAIL. **Step 4: Implement.** **Step 5: Run.** Expect PASS.
- [ ] **Step 6: Commit:** `feat(ui): lazygit-style panel shell with keymap-driven footer and help`

---

### Task 12: Connections panel and connect flow

**Files:**
- Create: `internal/ui/connections.go`
- Modify: `internal/ui/app.go` (message routing)
- Test: `internal/ui/connections_test.go`

**Interfaces:**
- Consumes: `Backend`, `ListPanel`, `docker.StoppedError`, `secrets.ErrNeedsPrompt`, `sshx.HostKeyUnknownError`
- Produces: `ConnectedMsg{Conn config.Connection; Session Session}`. Task 13 consumes it to load databases and tables.
- **Panel contents:** items grouped by `Group`, with group headers shown dim. `Right` shows a transport glyph: `🐳` docker, `⇄` ssh, `⌂` socket, blank for tcp. The active connection is marked `●`.
- **Connect flow** (`space` or `enter` on a connection):
  1. `Password`. On `ErrNeedsPrompt`, show a masked password modal. `enter` submits and `esc` cancels.
  2. `Connect`. On success, if `Password == "keyring"` and the password came from the prompt, call `SavePassword` and then emit `ConnectedMsg`.
  3. If `Connect` returns a `*docker.StoppedError`, show a confirm modal: `Container <name> is stopped. Start it? (y/n)`. `y` → `StartContainer` and retry the connect once.
  4. If it returns `*sshx.HostKeyUnknownError`, show an error modal: `Unknown host key for <host> (<fingerprint>). Run 'ssh <alias>' once to verify and accept it.`
  5. On any other error, show the error modal with the message.
  6. The previous session is closed after a new one connects. While connecting, the panel title shows `connecting…`.
- `e`: `tea.ExecProcess` runs `$EDITOR` (fallback `nvim`, then `vi`) on `ConnectionsPath()`, and reloads on return. If the reload fails validation, show the error modal and keep the old list.
- **Startup:**
  - With `InitialConnection` set, the app auto-connects to that ID and focuses `[2]` on success. An unknown ID shows the error modal.
  - Otherwise it starts with `[1]` focused and expanded.
  - No connections file → `[1]` shows the hint `No connections — press e to create connections.toml` (with the key from the keymap). `e` creates the file with a commented example (the SPEC §3.1 sample) if it's missing.

- [ ] **Step 1: Write the failing tests** (fake backend).
  - `TestConnectHappyPath`: `space` → `ConnectedMsg`, and the top line shows the connection name.
  - `TestConnectKeyringMissPromptsThenSaves`: `Password` returns `ErrNeedsPrompt` for a keyring connection. Typing `hunter2` + `enter` → `Connect` called with `hunter2` and `SavePassword("id","hunter2")` called once.
  - `TestConnectFailureDoesNotSavePassword`: same as the previous test, but `Connect` errors → `SavePassword` is never called and the error modal shows the message.
  - `TestConnectDockerStoppedOffersStart`: `y` → `StartContainer(id)` then a second `Connect`. Repeat with `n` → no start, back to the panel.
  - `TestConnectHostKeyUnknownMessage`: the modal text contains the fingerprint and `ssh <alias>`.
  - `TestInitialConnectionUnknownID`.
  - `TestEmptyConnectionsHint`.
  - `TestGroupsRendered`.
- [ ] **Step 2: Run.** Expect FAIL. **Step 3: Implement.** **Step 4: Run.** Expect PASS.
- [ ] **Step 5: Commit:** `feat(ui): connections panel with password, docker-start and host-key flows`

---

### Task 13: Tables panel and database switching

**Files:**
- Create: `internal/ui/tables.go`
- Modify: `internal/ui/app.go`
- Test: `internal/ui/tables_test.go`

**Interfaces:**
- Consumes: `ConnectedMsg`, `Session.Databases`/`Tables`
- Produces: `TableSelectedMsg{DB, Table string; Pinned bool}`, which the grid (Task 14) consumes. Moving the cursor emits `Pinned=false` (preview), and `space`/`enter` emit `Pinned=true` and focus `[0]`.
- **Initial database:** on `ConnectedMsg`, the current database is `conn.Database` if it's set and present in `Databases()`, otherwise the first one. The panel title is `[2] Tables: <db>`.
- **Items:** tables first, then views (views get a dim `view` right label). Tables show `ApproxRows` humanised on the right: `12k`, `1.2M`, `950`.
- **`D`** opens a picker modal over `Databases()` (filterable with `/`). Choosing one reloads the tables and resets the cursor.
- **Preview cursor moves** are debounced (120 ms) so that holding `j` doesn't fire a query per row. Only the last selection triggers a fetch.
- **`R`** reloads the database list, tables and counts.

- [ ] **Step 1: Write the failing tests.**
  - `TestTablesLoadOnConnect` uses the connection's database.
  - `TestTablesFallbackFirstDB`.
  - `TestViewsAfterTables`.
  - `TestHumanizeRows` covers 950→`950`, 12000→`12k` and 1234567→`1.2M`.
  - `TestSwitchDatabase`.
  - `TestPreviewDebounce`: three `j` presses within 50 ms → one `TableSelectedMsg` after the debounce tick, for the third table.
  - `TestSpacePinsAndFocusesMain`.
- [ ] **Step 2: Run.** Expect FAIL. **Step 3: Implement.** **Step 4: Run.** Expect PASS.
- [ ] **Step 5: Commit:** `feat(ui): tables panel with database switch and debounced preview`

---

### Task 14: Grid main view

**Files:**
- Create: `internal/ui/grid.go`
- Modify: `internal/ui/app.go`
- Test: `internal/ui/grid_test.go`

**Interfaces:**
- Consumes: `TableSelectedMsg`, `Session.Columns`/`FetchPage`, `db.Value`
- Produces: `func RenderCell(v db.Value, width int) string` (exported for reuse in M2 query results).
- **Fetch:** on `TableSelectedMsg`, fetch `Columns` and then the first page. `Limit` = visible rows × 2, at least 100. Stale responses are ignored: each request carries a sequence number and only the latest is applied.
- **Navigation:**
  - The cursor is (row, col).
  - `h j k l` move. `w`/`b` move to the next/previous column, same as `l`/`h` (aliases kept for vim muscle memory). `0`/`$` go to the first/last column.
  - `gg`/`G` go to the first/last row of the loaded page. The `g` prefix waits 500 ms for a second key.
  - `ctrl+d`/`ctrl+u` move half a screen. `H`/`L` scroll horizontally by half the visible width.
- **Paging:**
  - `.` goes to the next page, using keyset `After` = the PK values of the last row, or `Offset += Limit`.
  - `,` goes to the previous page. The grid keeps a stack of cursors so it can go back.
  - `<` goes to the first page. `>` goes to the last page (`Last: true`).
  - The status line shows `rows a–b · next page available` or `· end`, plus `Took` in ms, plus `unordered (no primary key)` when `Keyset=false`.
- **Column widths:** `clamp(max(header, p95 of cell display widths on the page), 4, 40)`. Header cells show the name, and PK columns get a `🔑` prefix (or `*` in ASCII mode).
- **Cell rendering:**

  | Value | Rendered as |
  |---|---|
  | NULL | `NULL` in the `Null` style |
  | Binary | `0x` + the first N hex chars that fit, or `<blob 12 KB>` when the value is over 64 bytes |
  | Newlines | `↵` |
  | Tabs | `→` |
  | Too wide | truncated by display width (`ansi.Truncate`), ending in `…` |

- **Record view (`enter`):** a modal listing `column: value` vertically for the current row, with full values word-wrapped and scrollable with `j`/`k`. `esc` closes it.
- **Empty table:** `No rows`. **Query error:** the error modal.

- [ ] **Step 1: Write the failing tests.**
  - `TestCellRendering` (table-driven): NULL vs `"NULL"` vs `""` look distinct. A 3072-byte blob renders as `<blob 3 KB>`, and a 4-byte binary value as `0x…`. `"a\nb"` renders as `a↵b`. `"山田 太郎 🍣"` at width 6 has `lipgloss.Width ≤ 6` and ends in `…`.
  - `TestKeysetPaging`: a fake with 250 rows, Limit 100. Pressing `.` ×2 shows rows 201–250 with `end`. Pressing `,` shows 101–200. `<` shows 1–100. `>` shows 151–250.
  - `TestOffsetPagingNoPK`: the status shows `unordered`.
  - `TestStaleResponseIgnored`: select table A then B quickly, with A's page arriving last. B's rows are shown.
  - `TestGGandG`.
  - `TestHorizontalScroll`: 30 columns, `L` changes the first visible column.
  - `TestRecordView`: shows every column name of the current row.
  - `TestColumnsAlignWithWideChars`: every rendered grid line has the same `lipgloss.Width`.
- [ ] **Step 2: Run.** Expect FAIL. **Step 3: Implement.** **Step 4: Run.** Expect PASS.
- [ ] **Step 5: Commit:** `feat(ui): read-only paginated grid with record view`

---

### Task 15: CLI wiring and end-to-end verification

**Files:**
- Modify: `cmd/omasql/main.go`
- Test: `cmd/omasql/main_integration_test.go`

**Interfaces:**
- Consumes: everything above.
- **`omasql [conn-id]`:**
  - Load the keymap with `keymap.LoadFile(config.Dir()+"/config.toml")`. On a config error, print it and exit 1. Don't fall back silently.
  - Load the palette with `theme.Load()`, start `theme.Watch(ctx)`, and run `tea.NewProgram(ui.New(...))` in the alt screen with mouse cell motion enabled.
  - Set the terminal window title to `omasql` so Hyprland rules can match it (SPEC §6).
- **`omasql test <conn-id>`** resolves the password (prompting on the TTY with no echo when it gets `ErrNeedsPrompt`), connects, and prints `ok <transport> <addr> <server version>[ (MariaDB)] <ms>ms`. It exits 0 on success and 1 with the error otherwise. It never saves to the keyring.

- [ ] **Step 1: Write the failing integration tests.** Use a temp `XDG_CONFIG_HOME` with a `connections.toml` defining `t-tcp` (tcp :33306, `password = "cmd:echo omasql"`), `t-docker` (docker container `omasql-test-mysql`) and `t-maria` (tcp :33307, `env = "production"`).
  - `TestCLITestTCP` prints `ok tcp 127.0.0.1:33306 8.4`.
  - `TestCLITestDocker` prints `ok docker 127.0.0.1:33306`.
  - `TestCLITestMariaDB` contains `(MariaDB)`.
  - `TestCLITestUnknownID` exits 1 with `unknown connection "nope"`.
- [ ] **Step 2: Run.** Expect FAIL. **Step 3: Implement.** **Step 4: Run** `make test && make test-integration`. Expect all PASS.
- [ ] **Step 5: Manual verification on Omarchy.** Record what you saw in the commit body.
  1. Add the three test connections to the real `~/.config/omasql/connections.toml` via `e` in the TUI.
  2. `omasql t-docker`: focus lands on `[2]` with the `fixture` tables listed. `j` previews tables, `space` opens `users`, and `.`/`,`/`<`/`>` page correctly. Rows 1–3 show NULL / "NULL" / "" distinctly. `enter` opens the record view on row 4 and the unicode looks right.
  3. With omasql open, run `omarchy theme set gruvbox` (or any other theme). The colours change within a second without a restart, and the terminal background and transparency are unchanged.
  4. `docker stop omasql-test-mysql`, then connect to `t-docker` from `[1]`: the start prompt appears, `y` connects.
  5. Press `?` in `[2]` and in the grid: the bindings match SPEC §4.4.
- [ ] **Step 6: Commit:** `feat: wire TUI and 'omasql test' command`

---

## Self-review notes

- **Spec coverage (M1 = SPEC §10.1):**
  - config (T2), keyring (T4)
  - tcp/socket/docker/ssh (T5–T7)
  - connection picker (T12), sidebar (T11, T13)
  - read-only paginated grid (T14)
  - Omarchy theme and live reload (T9, T10)
  - lazygit keys (T3, T11)
  - SPEC §7 server-enforced read-only on production (T7)
- **Deferred to later milestones per SPEC §10:**
  - Docker auto-discovery list in `[1]`, `omasql .` and imports (M4)
  - Query editor, `:` and `@` (M2)
  - Editing, `c`/`z`/`D` and unsafe-statement guards (M3)
  - Structure tab and `[`/`]` content (M4)
  - `⌃r` recent connections, `y` copy menu and `x` menus (M2–M4; these actions are added to the keymap in the milestone that implements them, and nothing binds them in M1)
  - PKGBUILD and launcher (M4)
