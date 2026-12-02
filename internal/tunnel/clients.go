package tunnel

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"omasql/internal/config"
)

// Flavor of an external client binary.
type Flavor int

const (
	FlavorMySQL   Flavor = iota // Oracle mysql / mysqldump
	FlavorMariaDB               // mariadb, mariadb-dump (and mysql → mariadb symlinks)
	FlavorMycli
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
	case strings.HasPrefix(base, "mariadb"):
		return FlavorMariaDB
	case strings.Contains(e.Version(path), "MariaDB"):
		return FlavorMariaDB // Arch's mysql is a symlink to mariadb
	}
	return FlavorMySQL
}

func (e Env) installHint() string {
	if e.HasOmarchy {
		return "install one with: omarchy pkg add mariadb-clients"
	}
	return "install the MariaDB or MySQL client tools"
}

// ErrNoClient means none of the candidate binaries is installed.
var ErrNoClient = errors.New("no MySQL client found")

func (e Env) find(names []string) (Client, error) {
	for _, n := range names {
		if p, err := e.LookPath(n); err == nil {
			return Client{Path: p, Flavor: e.flavor(p)}, nil
		}
	}
	return Client{}, fmt.Errorf("%w (looked for %s); %s", ErrNoClient, strings.Join(names, ", "), e.installHint())
}

// FindShell picks the interactive client: prefer if given, else mycli, then
// the server's own flavour first.
func (e Env) FindShell(prefer string, serverMaria bool) (Client, error) {
	if prefer != "" {
		return e.find([]string{prefer})
	}
	if serverMaria {
		return e.find([]string{"mycli", "mariadb", "mysql"})
	}
	return e.find([]string{"mycli", "mysql", "mariadb"})
}

// FindDump picks mysqldump or mariadb-dump, matching the server first.
func (e Env) FindDump(serverMaria bool) (Client, error) {
	if serverMaria {
		return e.find([]string{"mariadb-dump", "mysqldump"})
	}
	return e.find([]string{"mysqldump", "mariadb-dump"})
}

// DefaultsFile is an option file carrying only the password, so it never
// appears on a command line. Write it 0600 and pass DefaultsArg.
func DefaultsFile(password string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return "[client]\npassword=\"" + r.Replace(password) + "\"\n"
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
	// replaces DefaultsPlaceholder in Args.
	Defaults string
}

const DefaultsPlaceholder = "\x00defaults\x00"

func connArgs(host string, port int, user string) []string {
	return []string{"--host=" + host, "--port=" + strconv.Itoa(port), "--user=" + user}
}

// Shell builds the interactive client command for c through host:port.
func Shell(cl Client, c config.Connection, host string, port int, password string, extra []string) Invocation {
	inv := Invocation{Path: cl.Path}
	if cl.Flavor == FlavorMycli {
		inv.Args = []string{"-h", host, "-P", strconv.Itoa(port), "-u", c.User}
		if c.IsReadOnly() {
			inv.Args = append(inv.Args, "--init-command", readOnlyInit)
		}
		inv.Env = []string{"MYSQL_PWD=" + password}
	} else {
		// --defaults-extra-file must be the first option.
		inv.Args = append([]string{"--defaults-extra-file=" + DefaultsPlaceholder}, connArgs(host, port, c.User)...)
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
	if c.Database == "" && len(tables) > 0 {
		return Invocation{}, errors.New("the connection has no database; tables need one")
	}
	args := append([]string{"--defaults-extra-file=" + DefaultsPlaceholder}, connArgs(host, port, c.User)...)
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
