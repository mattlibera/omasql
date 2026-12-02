package tunnel

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mattlibera/omasql/internal/config"
)

// Flavor of an external client binary.
type Flavor int

const (
	FlavorMySQL   Flavor = iota // Oracle mysql / mysqldump
	FlavorMariaDB               // mariadb, mariadb-dump (and mysql → mariadb symlinks)
	FlavorMycli
	FlavorPostgres // psql, pgcli, pg_dump: libpq environment variables
)

// Env abstracts the system for tests.
type Env struct {
	LookPath func(string) (string, error)
	// Version runs `<path> --version`.
	Version func(path string) string
	// HasOmarchy picks the install hint.
	HasOmarchy bool
}

func SystemEnv() Env {
	_, err := exec.LookPath("omarchy")
	return Env{
		LookPath: exec.LookPath,
		Version: func(path string) string {
			out, _ := exec.CommandContext(context.Background(), path, "--version").CombinedOutput()
			return string(out)
		},
		HasOmarchy: err == nil,
	}
}

// Client is a resolved external client.
type Client struct {
	Path   string
	Flavor Flavor
}

func (e Env) flavor(path string) Flavor {
	base := filepath.Base(path)
	switch {
	case base == "mycli":
		return FlavorMycli
	case base == "psql" || base == "pgcli" || base == "pg_dump" || base == "pg_restore":
		return FlavorPostgres
	case strings.HasPrefix(base, "mariadb"):
		return FlavorMariaDB
	case strings.Contains(e.Version(path), "MariaDB"):
		return FlavorMariaDB // Arch's mysql is a symlink to mariadb
	}
	return FlavorMySQL
}

func (e Env) installHint(pg bool) string {
	switch {
	case pg && e.HasOmarchy:
		return "install one with: omarchy pkg add postgresql-libs (or pgcli)"
	case pg:
		return "install the PostgreSQL client tools"
	case e.HasOmarchy:
		return "install one with: omarchy pkg add mariadb-clients"
	}
	return "install the MariaDB or MySQL client tools"
}

// ErrNoClient means none of the candidate binaries is installed.
var ErrNoClient = errors.New("no database client found")

func (e Env) find(names []string, pg bool) (Client, error) {
	for _, n := range names {
		if p, err := e.LookPath(n); err == nil {
			return Client{Path: p, Flavor: e.flavor(p)}, nil
		}
	}
	what := "MySQL"
	if pg {
		what = "PostgreSQL"
	}
	return Client{}, fmt.Errorf("%w: no %s client (looked for %s); %s", ErrNoClient, what, strings.Join(names, ", "), e.installHint(pg))
}

// Server describes what the tunnel reaches.
type Server struct {
	Postgres, MariaDB bool
	// StrictTLS: the connection requires TLS, which omasql passes to
	// mysql/mariadb but not to mycli, so mycli isn't picked by default.
	StrictTLS bool
}

// FindShell picks the interactive client: prefer if given, else mycli/pgcli,
// then the server's own client.
func (e Env) FindShell(prefer string, s Server) (Client, error) {
	switch {
	case prefer != "":
		return e.find([]string{prefer}, s.Postgres)
	case s.Postgres:
		return e.find([]string{"pgcli", "psql"}, true)
	case s.MariaDB && s.StrictTLS:
		return e.find([]string{"mariadb", "mysql"}, false)
	case s.MariaDB:
		return e.find([]string{"mycli", "mariadb", "mysql"}, false)
	case s.StrictTLS:
		return e.find([]string{"mysql", "mariadb"}, false)
	}
	return e.find([]string{"mycli", "mysql", "mariadb"}, false)
}

// FindDump picks pg_dump, or mysqldump/mariadb-dump matching the server.
func (e Env) FindDump(s Server) (Client, error) {
	switch {
	case s.Postgres:
		return e.find([]string{"pg_dump"}, true)
	case s.MariaDB:
		return e.find([]string{"mariadb-dump", "mysqldump"}, false)
	}
	return e.find([]string{"mysqldump", "mariadb-dump"}, false)
}

// DefaultsFile is an option file carrying only the password, so it never
// appears on a command line. Write it 0600 (see WithIncludes).
func DefaultsFile(password string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return "[client]\npassword=\"" + r.Replace(password) + "\"\n"
}

// OptionFiles are the files the mysql/mariadb clients read by default.
func OptionFiles(home string) []string {
	return []string{"/etc/my.cnf", "/etc/mysql/my.cnf", filepath.Join(home, ".my.cnf")}
}

// WithIncludes prefixes defaults with !include lines for the option files
// that exist. The clients get --defaults-file (not --defaults-extra-file,
// which is read before ~/.my.cnf, so a password there would win), and still
// see the user's settings, with the connection's password read last.
func WithIncludes(defaults string, files []string, exists func(string) bool) string {
	var b strings.Builder
	for _, f := range files {
		if exists(f) {
			b.WriteString("!include " + f + "\n")
		}
	}
	return b.String() + defaults
}

func sslArgs(f Flavor, ssl string) []string {
	switch f {
	case FlavorMySQL:
		mode := map[string]string{"disabled": "DISABLED", "preferred": "PREFERRED", "required": "REQUIRED", "verify-ca": "VERIFY_CA", "verify-full": "VERIFY_IDENTITY"}[ssl]
		if mode == "" {
			mode = "PREFERRED"
		}
		return []string{"--ssl-mode=" + mode}
	case FlavorMariaDB:
		switch ssl {
		case "disabled":
			return []string{"--skip-ssl"}
		case "verify-ca", "verify-full":
			return []string{"--ssl", "--ssl-verify-server-cert"}
		case "required":
			return []string{"--ssl", "--skip-ssl-verify-server-cert"}
		}
		// preferred: newer clients verify by default, which the old
		// self-signed certs of a dev server fail.
		return []string{"--skip-ssl-verify-server-cert"}
	}
	return nil
}

const readOnlyInit = "SET SESSION TRANSACTION READ ONLY"

// Invocation is a ready-to-run external command.
type Invocation struct {
	Path string
	Args []string
	Env  []string // extra environment (KEY=VALUE)
	// Defaults, if non-empty, must be written to a 0600 file whose path
	// replaces DefaultsPlaceholder in Args, or is put in the environment
	// variable DefaultsEnv when that is set.
	Defaults    string
	DefaultsEnv string
}

// pgPassFile is a .pgpass line matching any host, port and database.
func pgPassFile(password string) string {
	r := strings.NewReplacer(`\`, `\\`, `:`, `\:`, "\n", "")
	return "*:*:*:*:" + r.Replace(password) + "\n"
}

var pgSSLMode = map[string]string{"disabled": "disable", "preferred": "prefer", "required": "require", "verify-ca": "verify-ca", "verify-full": "verify-full"}

// pgInvocation builds a libpq client command: connection details as flags,
// password in a temporary PGPASSFILE, read-only via PGOPTIONS.
func pgInvocation(cl Client, c config.Connection, host string, port int, password string, readOnly bool) Invocation {
	db := c.Database
	if db == "" {
		db = c.User
	}
	inv := Invocation{Path: cl.Path, Args: []string{"-h", host, "-p", strconv.Itoa(port), "-U", c.User, "-d", db},
		Defaults: pgPassFile(password), DefaultsEnv: "PGPASSFILE",
		Env: []string{"PGAPPNAME=omasql", "PGSSLMODE=" + pgSSLMode[c.SSL]}}
	if pgSSLMode[c.SSL] == "" {
		inv.Env[1] = "PGSSLMODE=prefer"
	}
	if readOnly {
		inv.Env = append(inv.Env, "PGOPTIONS=-c default_transaction_read_only=on")
	}
	return inv
}

const DefaultsPlaceholder = "\x00defaults\x00"

func connArgs(host string, port int, user string) []string {
	return []string{"--host=" + host, "--port=" + strconv.Itoa(port), "--user=" + user}
}

// Shell builds the interactive client command for c through host:port.
func Shell(cl Client, c config.Connection, host string, port int, password string, extra []string) Invocation {
	if cl.Flavor == FlavorPostgres {
		inv := pgInvocation(cl, c, host, port, password, c.IsReadOnly())
		inv.Args = append(inv.Args, extra...)
		return inv
	}
	inv := Invocation{Path: cl.Path}
	if cl.Flavor == FlavorMycli {
		inv.Args = []string{"-h", host, "-P", strconv.Itoa(port), "-u", c.User}
		if c.IsReadOnly() {
			inv.Args = append(inv.Args, "--init-command", readOnlyInit)
		}
		inv.Env = []string{"MYSQL_PWD=" + password}
	} else {
		// --defaults-file must be the first option.
		inv.Args = append([]string{"--defaults-file=" + DefaultsPlaceholder}, connArgs(host, port, c.User)...)
		inv.Args = append(inv.Args, sslArgs(cl.Flavor, c.SSL)...)
		if c.IsReadOnly() {
			inv.Args = append(inv.Args, "--init-command="+readOnlyInit)
		}
		inv.Defaults = DefaultsFile(password)
	}
	inv.Args = append(inv.Args, extra...)
	if c.Database != "" {
		inv.Args = append(inv.Args, c.Database)
	}
	return inv
}

// Dump builds the mysqldump/mariadb-dump command. With no database on the
// connection and no tables, it dumps every database.
func Dump(cl Client, c config.Connection, host string, port int, password string, tables, extra []string) (Invocation, error) {
	if cl.Flavor == FlavorPostgres {
		inv := pgInvocation(cl, c, host, port, password, false)
		for _, t := range tables {
			inv.Args = append(inv.Args, "-t", t)
		}
		inv.Args = append(inv.Args, extra...)
		return inv, nil
	}
	if c.Database == "" && len(tables) > 0 {
		return Invocation{}, errors.New("the connection has no database; tables need one")
	}
	args := append([]string{"--defaults-file=" + DefaultsPlaceholder}, connArgs(host, port, c.User)...)
	args = append(args, sslArgs(cl.Flavor, c.SSL)...)
	args = append(args, "--single-transaction", "--no-tablespaces")
	args = append(args, extra...)
	if c.Database == "" {
		args = append(args, "--all-databases")
	} else {
		args = append(append(args, c.Database), tables...)
	}
	return Invocation{Path: cl.Path, Args: args, Defaults: DefaultsFile(password)}, nil
}

// FindRestore picks the loader: psql (plain SQL) or pg_restore (custom
// format) for Postgres, else mariadb/mysql matching the server. mycli and
// pgcli are interactive, so never used here.
func (e Env) FindRestore(s Server, customFormat bool) (Client, error) {
	switch {
	case s.Postgres && customFormat:
		return e.find([]string{"pg_restore"}, true)
	case s.Postgres:
		return e.find([]string{"psql"}, true)
	case s.MariaDB:
		return e.find([]string{"mariadb", "mysql"}, false)
	}
	return e.find([]string{"mysql", "mariadb"}, false)
}

// Restore builds the command that loads a dump from stdin into c, stopping
// at the first error.
func Restore(cl Client, c config.Connection, host string, port int, password string, extra []string) Invocation {
	if cl.Flavor == FlavorPostgres {
		inv := pgInvocation(cl, c, host, port, password, false)
		if filepath.Base(cl.Path) == "psql" {
			inv.Args = append(inv.Args, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-o", "/dev/null")
		} else {
			inv.Args = append(inv.Args, "--exit-on-error")
		}
		inv.Args = append(inv.Args, extra...)
		return inv
	}
	args := append([]string{"--defaults-file=" + DefaultsPlaceholder}, connArgs(host, port, c.User)...)
	args = append(args, sslArgs(cl.Flavor, c.SSL)...)
	args = append(args, extra...)
	if c.Database != "" {
		args = append(args, c.Database)
	}
	return Invocation{Path: cl.Path, Args: args, Defaults: DefaultsFile(password)}
}
