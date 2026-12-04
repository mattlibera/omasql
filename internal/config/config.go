// Package config loads saved connections from ~/.config/omasql/connections.toml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

type Transport string

const (
	TCP    Transport = "tcp"
	Socket Transport = "socket"
	Docker Transport = "docker"
	SSH    Transport = "ssh"
)

type SSHOpts struct {
	Host string `toml:"host"`
}

type DockerOpts struct {
	Container      string `toml:"container"`
	ComposeProject string `toml:"compose_project"`
	Service        string `toml:"service"`
}

// Engines omasql can talk to.
const (
	MySQL    = "mysql" // MySQL and MariaDB
	Postgres = "postgres"
	SQLite   = "sqlite"
)

type Connection struct {
	ID       string `toml:"id"`
	Engine   string `toml:"engine"` // mysql (default) | postgres | sqlite
	Path     string `toml:"path"`   // sqlite: the database file
	Name     string `toml:"name"`
	Group    string `toml:"group"`
	Color    string `toml:"color"`
	Env      string `toml:"env"`
	ReadOnly *bool  `toml:"readonly"`
	// ManualCommit: editor writes start a transaction to commit or roll
	// back by hand (default: on for staging and production).
	ManualCommit *bool       `toml:"manual_commit"`
	Transport    Transport   `toml:"transport"`
	Host         string      `toml:"host"`
	Port         int         `toml:"port"`
	Socket       string      `toml:"socket"`
	User         string      `toml:"user"`
	Database     string      `toml:"database"`
	Password     string      `toml:"password"`
	SSL          string      `toml:"ssl"`
	SSH          *SSHOpts    `toml:"ssh"`
	Docker       *DockerOpts `toml:"docker"`

	// Not stored: set for discovered or project (.env) connections.
	Ephemeral    bool   `toml:"-"`
	Secret       string `toml:"-"` // used when Password == "inline"
	SavePassword string `toml:"-"` // password spec to write if the user saves it
}

// UsesManualCommit returns the explicit manual_commit value, or true for
// staging and production.
func (c Connection) UsesManualCommit() bool {
	if c.ManualCommit != nil {
		return *c.ManualCommit
	}
	return c.Env == "staging" || c.Env == "production"
}

// IsReadOnly returns the explicit readonly value, or true for production.
func (c Connection) IsReadOnly() bool {
	if c.ReadOnly != nil {
		return *c.ReadOnly
	}
	return c.Env == "production"
}

// DisplayName falls back to the ID.
func (c Connection) DisplayName() string {
	if c.Name != "" {
		return c.Name
	}
	return c.ID
}

// IsPostgres reports whether c talks to PostgreSQL.
func (c Connection) IsPostgres() bool { return c.Engine == Postgres }

// IsSQLite reports whether c is a SQLite database file.
func (c Connection) IsSQLite() bool { return c.Engine == SQLite }

// DefaultPort is the engine's usual port.
func (c Connection) DefaultPort() int {
	if c.IsPostgres() {
		return 5432
	}
	return 3306
}

func (c *Connection) applyDefaults() {
	if c.IsSQLite() {
		c.Path = expandHome(c.Path)
		if c.Env == "" {
			c.Env = "local"
		}
		if c.Password == "" {
			c.Password = "none"
		}
		return
	}
	if c.Engine == "" {
		c.Engine = MySQL
	}
	if c.Transport == "" {
		c.Transport = TCP
	}
	if c.Port == 0 {
		c.Port = c.DefaultPort()
	}
	if c.SSL == "" {
		c.SSL = "preferred"
	}
	if c.Env == "" {
		c.Env = "local"
	}
	if c.Password == "" {
		c.Password = "prompt"
	}
	if c.Host == "" && (c.Transport == TCP || c.Transport == SSH) {
		c.Host = "127.0.0.1"
	}
}

var validSSL = map[string]bool{"disabled": true, "preferred": true, "required": true, "verify-ca": true, "verify-full": true}
var validEnv = map[string]bool{"local": true, "staging": true, "production": true}

func (c Connection) Validate() error {
	if c.ID == "" {
		return errors.New("connection is missing an id")
	}
	wrap := func(format string, a ...any) error {
		return fmt.Errorf("connection %q: %s", c.ID, fmt.Sprintf(format, a...))
	}
	if c.Engine != MySQL && c.Engine != Postgres && c.Engine != SQLite && c.Engine != "" {
		return wrap("unknown engine %q (want mysql, postgres or sqlite)", c.Engine)
	}
	if c.IsSQLite() {
		switch {
		case c.Path == "":
			return wrap("sqlite needs path = \"/path/to/file\"")
		case c.Transport != "" || c.Host != "" || c.Port != 0 || c.Socket != "" || c.User != "" || c.SSH != nil || c.Docker != nil:
			return wrap("sqlite connections are files: set path, not transport, host, port, socket, user, ssh or docker")
		case c.Password != "none":
			return wrap("sqlite connections have no password (leave password out)")
		case !validEnv[c.Env]:
			return wrap("unknown env %q (want local, staging or production)", c.Env)
		}
		return nil
	}
	switch c.Transport {
	case TCP, Socket:
	case Docker:
		d := c.Docker
		if d == nil || (d.Container == "" && (d.ComposeProject == "" || d.Service == "")) {
			return wrap("docker transport needs [connection.docker] container, or compose_project and service")
		}
	case SSH:
		if c.SSH == nil || c.SSH.Host == "" {
			return wrap("ssh transport needs [connection.ssh] host")
		}
	default:
		return wrap("unknown transport %q (want tcp, socket, docker or ssh)", c.Transport)
	}
	if !validSSL[c.SSL] {
		return wrap("unknown ssl mode %q", c.SSL)
	}
	if !validEnv[c.Env] {
		return wrap("unknown env %q (want local, staging or production)", c.Env)
	}
	switch {
	case c.Password == "keyring", c.Password == "prompt", c.Password == "none":
	case strings.HasPrefix(c.Password, "cmd:"):
		if strings.TrimSpace(strings.TrimPrefix(c.Password, "cmd:")) == "" {
			return wrap("password cmd: is empty")
		}
	default:
		return wrap("password must be keyring, prompt, none or cmd:<command> (never the password itself)")
	}
	return nil
}

// Dir is $XDG_CONFIG_HOME/omasql, defaulting to ~/.config/omasql.
func Dir() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "omasql")
}

func ConnectionsPath() string { return filepath.Join(Dir(), "connections.toml") }

// LoadConnections reads and validates the connections file. A missing file
// is not an error.
func LoadConnections(path string) ([]Connection, error) {
	var f struct {
		Connection []Connection `toml:"connection"`
	}
	if _, err := toml.DecodeFile(path, &f); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Connection{}, nil
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	seen := map[string]bool{}
	for i := range f.Connection {
		c := &f.Connection[i]
		c.applyDefaults()
		if err := c.Validate(); err != nil {
			return nil, err
		}
		if seen[c.ID] {
			return nil, fmt.Errorf("duplicate connection id %q", c.ID)
		}
		seen[c.ID] = true
	}
	if f.Connection == nil {
		return []Connection{}, nil
	}
	return f.Connection, nil
}

// AppendConnection adds c to the connections file as a TOML block, keeping
// the rest of the file (comments included) untouched.
func AppendConnection(path string, c Connection, password string) error {
	existing, err := LoadConnections(path)
	if err != nil {
		return err
	}
	if _, dup := Find(existing, c.ID); dup {
		return fmt.Errorf("a connection with id %q already exists", c.ID)
	}
	q := func(s string) string { return strconv.Quote(s) }
	var b strings.Builder
	b.WriteString("\n[[connection]]\n")
	fmt.Fprintf(&b, "id        = %s\n", q(c.ID))
	fmt.Fprintf(&b, "name      = %s\n", q(c.DisplayName()))
	if c.IsSQLite() {
		fmt.Fprintf(&b, "engine    = %s\npath      = %s\n", q(c.Engine), q(c.Path))
		if c.Group != "" {
			fmt.Fprintf(&b, "group     = %s\n", q(c.Group))
		}
		if c.Env != "" && c.Env != "local" {
			fmt.Fprintf(&b, "env       = %s\n", q(c.Env))
		}
		return appendBlock(path, b.String())
	}
	if c.IsPostgres() {
		fmt.Fprintf(&b, "engine    = %s\n", q(c.Engine))
	}
	if c.Group != "" {
		fmt.Fprintf(&b, "group     = %s\n", q(c.Group))
	}
	if c.Env != "" && c.Env != "local" {
		fmt.Fprintf(&b, "env       = %s\n", q(c.Env))
	}
	fmt.Fprintf(&b, "transport = %s\n", q(string(c.Transport)))
	if c.Transport == TCP || c.Transport == SSH {
		fmt.Fprintf(&b, "host      = %s\nport      = %d\n", q(c.Host), c.Port)
	}
	if c.Socket != "" {
		fmt.Fprintf(&b, "socket    = %s\n", q(c.Socket))
	}
	fmt.Fprintf(&b, "user      = %s\n", q(c.User))
	if c.Database != "" {
		fmt.Fprintf(&b, "database  = %s\n", q(c.Database))
	}
	fmt.Fprintf(&b, "password  = %s\n", q(password))
	if d := c.Docker; d != nil {
		b.WriteString("[connection.docker]\n")
		if d.Container != "" {
			fmt.Fprintf(&b, "container = %s\n", q(d.Container))
		} else {
			fmt.Fprintf(&b, "compose_project = %s\nservice         = %s\n", q(d.ComposeProject), q(d.Service))
		}
	}
	if c.SSH != nil {
		fmt.Fprintf(&b, "[connection.ssh]\nhost = %s\n", q(c.SSH.Host))
	}
	return appendBlock(path, b.String())
}

func appendBlock(path, block string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(block)
	return err
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

var sqliteMagic = []byte("SQLite format 3\x00")

// IsSQLiteFile reports whether p is an existing SQLite database file: it
// starts with SQLite's header, or is empty and named like one (a database
// created with touch, as Laravel suggests).
func IsSQLiteFile(p string) bool {
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	if fi.Size() == 0 {
		switch strings.ToLower(filepath.Ext(p)) {
		case ".sqlite", ".sqlite3", ".db", ".db3":
			return true
		}
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, len(sqliteMagic))
	if _, err := io.ReadFull(f, head); err != nil {
		return false
	}
	return bytes.Equal(head, sqliteMagic)
}

// SQLiteFile is an unsaved connection for a database file.
func SQLiteFile(p string) (Connection, error) {
	abs, err := filepath.Abs(expandHome(p))
	if err != nil {
		return Connection{}, err
	}
	return Connection{ID: "file:" + abs, Name: filepath.Base(abs), Engine: SQLite, Path: abs,
		Env: "local", Password: "none", Ephemeral: true}, nil
}

func Find(conns []Connection, id string) (Connection, bool) {
	for _, c := range conns {
		if c.ID == id {
			return c, true
		}
	}
	return Connection{}, false
}

// ExampleFile is written by `e` when no connections file exists yet.
const ExampleFile = `# omasql connections. Passwords are never stored here:
# password = "keyring" | "prompt" | "none" | "cmd:<shell command>"
#
# [[connection]]
# id        = "local"
# name      = "Local MySQL"
# group     = "Local"
# transport = "tcp"          # tcp | socket | docker | ssh
# host      = "127.0.0.1"
# port      = 3306
# user      = "root"
# database  = "app"
# password  = "keyring"
#
# [[connection]]
# id        = "shop-sail"
# name      = "shop (Sail)"
# transport = "docker"
# user      = "sail"
# database  = "laravel"
# password  = "keyring"
# [connection.docker]
# compose_project = "shop"
# service         = "mysql"
#
# [[connection]]
# id        = "acme-prod"
# name      = "Acme — Production"
# group     = "Acme"
# color     = "red"
# env       = "production"   # production => read-only by default
# transport = "ssh"
# host      = "127.0.0.1"    # as seen from the ssh host
# user      = "app"
# database  = "acme"
# password  = "cmd:op read op://Dev/acme-db/password"
# [connection.ssh]
# host = "acme-bastion"      # alias from ~/.ssh/config
`

// Settings are the non-keybinding options in config.toml.
type Settings struct {
	// NotifyAfter is how long a query must run before its completion sends a
	// desktop notification (when omasql isn't focused). 0 disables it.
	NotifyAfter time.Duration
	// Mouse turns on click/wheel support (shift-drag still selects text in
	// most terminals).
	Mouse bool
}

func DefaultSettings() Settings { return Settings{NotifyAfter: 10 * time.Second, Mouse: true} }

func SettingsPath() string { return filepath.Join(Dir(), "config.toml") }

// LoadSettings reads config.toml; a missing file gives the defaults.
//
//	[notify]
//	after_seconds = 10   # 0 turns notifications off
//	[ui]
//	mouse = true
func LoadSettings(path string) (Settings, error) {
	s := DefaultSettings()
	var f struct {
		Notify struct {
			AfterSeconds *float64 `toml:"after_seconds"`
		} `toml:"notify"`
		UI struct {
			Mouse *bool `toml:"mouse"`
		} `toml:"ui"`
	}
	if _, err := toml.DecodeFile(path, &f); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return s, fmt.Errorf("%s: %w", path, err)
	}
	if a := f.Notify.AfterSeconds; a != nil {
		if *a < 0 {
			return s, fmt.Errorf("%s: notify.after_seconds must be >= 0", path)
		}
		s.NotifyAfter = time.Duration(*a * float64(time.Second))
	}
	if f.UI.Mouse != nil {
		s.Mouse = *f.UI.Mouse
	}
	return s, nil
}
