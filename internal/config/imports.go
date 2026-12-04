package config

import (
	"bufio"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// MyCnfPath is the user's MySQL option file.
func MyCnfPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".my.cnf")
}

// ParseMyCnf turns a MySQL option file into unsaved connections: [client]
// (with [mysql] filling its gaps) and each [client<suffix>] group, as used
// with --defaults-group-suffix. A missing file gives none.
func ParseMyCnf(path string) ([]Connection, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	groups := map[string]map[string]string{}
	var order []string
	cur := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "", line[0] == '#', line[0] == ';', line[0] == '!':
			continue
		case line[0] == '[' && strings.HasSuffix(line, "]"):
			cur = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			if groups[cur] == nil {
				groups[cur] = map[string]string{}
				order = append(order, cur)
			}
			continue
		}
		if cur == "" {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		k = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), "_", "-")
		groups[cur][k] = optionValue(strings.TrimSpace(v))
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	base := map[string]string{}
	for _, g := range []string{"mysql", "client"} { // client wins
		for k, v := range groups[g] {
			base[k] = v
		}
	}
	var out []Connection
	if c, ok := fromOptions("client", base); ok {
		out = append(out, c)
	}
	for _, g := range order {
		suffix, ok := strings.CutPrefix(g, "client")
		if !ok || suffix == "" || strings.HasPrefix(suffix, "-server") {
			continue
		}
		merged := map[string]string{}
		for k, v := range base {
			merged[k] = v
		}
		for k, v := range groups[g] {
			merged[k] = v
		}
		if c, ok := fromOptions(g, merged); ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// optionValue unquotes an option value and strips a trailing comment.
func optionValue(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') {
		q := v[0]
		var b strings.Builder
		for i := 1; i < len(v); i++ {
			c := v[i]
			if c == q {
				break
			}
			if c == '\\' && i+1 < len(v) {
				i++
				c = map[byte]byte{'n': '\n', 't': '\t', 'r': '\r', '0': 0}[v[i]]
				if c == 0 && v[i] != '0' {
					c = v[i]
				}
			}
			b.WriteByte(c)
		}
		return b.String()
	}
	if i := strings.Index(v, " #"); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	return v
}

var sslModes = map[string]string{"disabled": "disabled", "preferred": "preferred", "required": "required", "verify_ca": "verify-ca", "verify-ca": "verify-ca", "verify_identity": "verify-full", "verify-identity": "verify-full", "verify-full": "verify-full"}

func fromOptions(group string, o map[string]string) (Connection, bool) {
	if o["host"] == "" && o["user"] == "" && o["port"] == "" && o["socket"] == "" && o["database"] == "" {
		return Connection{}, false
	}
	id, name := "mycnf", "~/.my.cnf"
	if group != "client" {
		id, name = "mycnf-"+strings.TrimPrefix(group, "client"), "~/.my.cnf ["+group+"]"
	}
	c := Connection{ID: id, Name: name, Group: "my.cnf", Env: "local", Ephemeral: true,
		Transport: TCP, Host: o["host"], User: o["user"], Database: o["database"], SSL: "preferred",
		Password: "prompt", SavePassword: "prompt"}
	if c.User == "" {
		c.User = os.Getenv("USER")
	}
	c.Port, _ = strconv.Atoi(o["port"])
	if c.Port == 0 {
		c.Port = 3306
	}
	if m := sslModes[strings.ToLower(o["ssl-mode"])]; m != "" {
		c.SSL = m
	}
	// Like the mysql client: localhost (or no host) means the socket,
	// unless the protocol is forced to TCP.
	if (c.Host == "" || c.Host == "localhost") && !strings.EqualFold(o["protocol"], "tcp") {
		c.Transport, c.Host, c.Socket = Socket, "", o["socket"]
	}
	if c.Host == "" && c.Transport == TCP {
		c.Host = "127.0.0.1"
	}
	if pw, ok := o["password"]; ok && pw != "" {
		c.Password, c.Secret, c.SavePassword = "inline", pw, "keyring"
	}
	return c, true
}

// ParseURL builds an unsaved connection from mysql://user:pass@host:port/db
// (mariadb://, postgres:// and postgresql:// too). ?ssl=<mode> (or
// ?sslmode=<libpq mode>) and ?socket=<path> are understood.
func ParseURL(raw string) (Connection, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Connection{}, err
	}
	if u.Scheme == "sqlite" || u.Scheme == "sqlite3" {
		p := u.Path
		if u.Host != "" { // sqlite://relative/path
			p = u.Host + u.Path
		}
		if p == "" {
			p = u.Opaque
		}
		return SQLiteFile(p)
	}
	engine := map[string]string{"mysql": MySQL, "mariadb": MySQL, "postgres": Postgres, "postgresql": Postgres}[u.Scheme]
	if engine == "" {
		return Connection{}, fmt.Errorf("%q: only mysql://, mariadb://, postgres:// and sqlite:// URLs are supported", u.Scheme)
	}
	c := Connection{Engine: engine, Env: "local", Ephemeral: true, Transport: TCP, SSL: "preferred",
		Host: u.Hostname(), Database: strings.TrimPrefix(u.Path, "/"), Password: "prompt", SavePassword: "keyring"}
	c.Port, _ = strconv.Atoi(u.Port())
	if c.Port == 0 {
		c.Port = c.DefaultPort()
	}
	if c.Host == "" {
		c.Host = "127.0.0.1"
	}
	if u.User != nil {
		c.User = u.User.Username()
		if pw, ok := u.User.Password(); ok {
			c.Password, c.Secret = "inline", pw
		}
	}
	if c.User == "" {
		c.User = "root"
		if c.IsPostgres() {
			c.User = "postgres"
		}
	}
	q := u.Query()
	if m := q.Get("sslmode"); m != "" {
		mode, ok := map[string]string{"disable": "disabled", "allow": "preferred", "prefer": "preferred", "require": "required", "verify-ca": "verify-ca", "verify-full": "verify-full"}[m]
		if !ok {
			return Connection{}, fmt.Errorf("unknown sslmode %q", m)
		}
		c.SSL = mode
	}
	if m := q.Get("ssl"); m != "" {
		if !validSSL[m] {
			return Connection{}, fmt.Errorf("unknown ssl mode %q", m)
		}
		c.SSL = m
	}
	if s := q.Get("socket"); s != "" {
		c.Transport, c.Socket, c.Host = Socket, s, ""
	}
	where := endpoint(c)
	c.ID = "url:" + c.User + "@" + where
	c.Name = c.User + "@" + where
	if c.Database != "" {
		c.ID += "/" + c.Database
		c.Name += "/" + c.Database
	}
	return c, nil
}

func endpoint(c Connection) string {
	if c.Transport == Socket {
		return c.Socket
	}
	return c.Host + ":" + strconv.Itoa(c.Port)
}

// IsURL reports whether s looks like a connection URL.
func IsURL(s string) bool { return strings.Contains(s, "://") }
