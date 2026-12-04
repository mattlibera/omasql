// Package project turns a project's .env (Laravel conventions) into an
// ephemeral connection, resolving Sail/compose service hosts to containers.
package project

import (
	"bufio"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mattlibera/omasql/internal/config"
	"github.com/mattlibera/omasql/internal/docker"
)

var ErrNoEnv = errors.New("no .env file")

// ParseEnv reads KEY=VALUE lines: comments, `export`, and single/double
// quotes are handled; ${VAR} references to earlier keys are expanded.
func ParseEnv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	env := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		env[k] = envValue(v, env)
	}
	return env, sc.Err()
}

// envValue unquotes a .env value the way Laravel's phpdotenv does: single
// quotes are literal, double quotes take \" \\ \n escapes, anything after
// the closing quote (a comment) is dropped, an unquoted value ends at " #",
// and only ${NAME} expands, so a bare $ in a password survives.
func envValue(v string, env map[string]string) string {
	switch {
	case strings.HasPrefix(v, "'"):
		if end := strings.IndexByte(v[1:], '\''); end >= 0 {
			return v[1 : end+1]
		}
	case strings.HasPrefix(v, `"`):
		var b strings.Builder
		for i := 1; i < len(v); i++ {
			c := v[i]
			switch {
			case c == '\\' && i+1 < len(v):
				i++
				switch v[i] {
				case 'n':
					b.WriteByte('\n')
				case '"', '\\':
					b.WriteByte(v[i])
				default:
					b.WriteByte('\\')
					b.WriteByte(v[i])
				}
			case c == '"':
				return expandBraces(b.String(), env)
			default:
				b.WriteByte(c)
			}
		}
	}
	if i := strings.Index(v, " #"); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	return expandBraces(v, env)
}

// expandBraces replaces ${NAME} with env[NAME], leaving other $ alone.
func expandBraces(s string, env map[string]string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			break
		}
		j := strings.IndexByte(s[i:], '}')
		if j < 0 {
			break
		}
		b.WriteString(s[:i])
		b.WriteString(env[s[i+2:i+j]])
		s = s[i+j+1:]
	}
	return b.String() + s
}

func isLocal(h string) bool {
	return h == "" || h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// Detect builds a connection for the project in dir. containers should be
// the running containers (may be nil when Docker is unavailable).
func Detect(dir string, containers []docker.Container) (config.Connection, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return config.Connection{}, err
	}
	env, err := ParseEnv(filepath.Join(abs, ".env"))
	if errors.Is(err, os.ErrNotExist) {
		return config.Connection{}, fmt.Errorf("%w in %s", ErrNoEnv, abs)
	}
	if err != nil {
		return config.Connection{}, err
	}
	name := filepath.Base(abs)
	c := config.Connection{
		ID: "project:" + name, Name: name + " (.env)", Group: "Project", Env: "local",
		Transport: config.TCP, SSL: "preferred", Ephemeral: true,
		Host: env["DB_HOST"], Database: env["DB_DATABASE"], User: env["DB_USERNAME"],
		Password: "inline", Secret: env["DB_PASSWORD"], SavePassword: "keyring",
	}
	c.Port, _ = strconv.Atoi(env["DB_PORT"])

	if env["DB_CONNECTION"] == "sqlite" || strings.HasPrefix(firstNonEmpty(env["DB_URL"], env["DATABASE_URL"]), "sqlite:") {
		// Laravel's default: database/database.sqlite in the project.
		p := firstNonEmpty(env["DB_DATABASE"], filepath.Join("database", "database.sqlite"))
		if raw := firstNonEmpty(env["DB_URL"], env["DATABASE_URL"]); strings.HasPrefix(raw, "sqlite:") {
			// Relative to the project, not omasql's working directory.
			if u, err := url.Parse(raw); err == nil {
				p = firstNonEmpty(u.Host+u.Path, u.Opaque, p)
			}
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(abs, p)
		}
		return config.Connection{ID: c.ID, Name: c.Name, Group: c.Group, Env: "local", Engine: config.SQLite,
			Path: p, Password: "none", Ephemeral: true}, nil
	}
	if raw := firstNonEmpty(env["DB_URL"], env["DATABASE_URL"]); raw != "" {
		u, err := url.Parse(raw)
		if err != nil {
			return c, fmt.Errorf("DB_URL: %w", err)
		}
		switch u.Scheme {
		case "mysql", "mariadb":
		case "postgres", "postgresql", "pgsql":
			c.Engine = config.Postgres
		default:
			return c, fmt.Errorf("DB_URL uses %q; omasql supports MySQL, MariaDB, PostgreSQL and SQLite", u.Scheme)
		}
		c.Host = u.Hostname()
		if p, _ := strconv.Atoi(u.Port()); p != 0 {
			c.Port = p
		}
		if u.User != nil {
			c.User = u.User.Username()
			if pw, ok := u.User.Password(); ok {
				c.Secret = pw
			}
		}
		if db := strings.TrimPrefix(u.Path, "/"); db != "" {
			c.Database = db
		}
	} else {
		switch conn := env["DB_CONNECTION"]; conn {
		case "", "mysql", "mariadb":
		case "pgsql", "postgres", "postgresql":
			c.Engine = config.Postgres
		default:
			return c, fmt.Errorf("DB_CONNECTION is %q; omasql supports MySQL, MariaDB, PostgreSQL and SQLite", conn)
		}
	}
	if c.Port == 0 {
		c.Port = c.DefaultPort()
	}
	if c.User == "" {
		c.User = "root"
		if c.IsPostgres() {
			c.User = "postgres"
		}
	}

	switch {
	case env["DB_SOCKET"] != "":
		c.Transport, c.Socket, c.Host = config.Socket, env["DB_SOCKET"], ""
	case isLocal(c.Host):
		if c.Host == "" {
			c.Host = "127.0.0.1"
		}
	default:
		// A non-local host in a compose project is usually a service name.
		if ct, ok := findService(abs, c.Host, containers); ok {
			c.Transport = config.Docker
			c.Docker = &config.DockerOpts{ComposeProject: ct.Labels["com.docker.compose.project"], Service: c.Host}
		}
	}
	return c, nil
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// findService finds the compose container for service, preferring one whose
// compose working dir is this project, then one whose project is named
// after the directory.
func findService(dir, service string, containers []docker.Container) (docker.Container, bool) {
	var byName *docker.Container
	for i, ct := range containers {
		if ct.Labels["com.docker.compose.service"] != service {
			continue
		}
		if wd := ct.Labels["com.docker.compose.project.working_dir"]; wd != "" && filepath.Clean(wd) == dir {
			return ct, true
		}
		if strings.EqualFold(ct.Labels["com.docker.compose.project"], filepath.Base(dir)) {
			byName = &containers[i]
		}
	}
	if byName != nil {
		return *byName, true
	}
	return docker.Container{}, false
}
