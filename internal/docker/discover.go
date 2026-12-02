package docker

import (
	"context"
	"regexp"
	"strings"
)

var (
	mysqlImage = regexp.MustCompile(`(?i)(^|/)(mysql|mariadb|percona[a-z-]*)(:|@|$)`)
	pgImage    = regexp.MustCompile(`(?i)(^|/)(postgres|postgresql|postgis|timescaledb[a-z-]*|pgvector)(:|@|$)`)
)

// IsMySQLImage reports whether an image name looks like MySQL, MariaDB or Percona.
func IsMySQLImage(image string) bool { return mysqlImage.MatchString(image) }

// IsPostgresImage reports whether an image name looks like PostgreSQL
// (including postgis, timescaledb and pgvector builds).
func IsPostgresImage(image string) bool { return pgImage.MatchString(image) }

// Engine is "mysql", "postgres", or "" for other images.
func Engine(image string) string {
	switch {
	case IsMySQLImage(image):
		return "mysql"
	case IsPostgresImage(image):
		return "postgres"
	}
	return ""
}

// ServerPort is the port the engine listens on inside its container.
func ServerPort(engine string) int {
	if engine == "postgres" {
		return 5432
	}
	return 3306
}

// Discover returns running MySQL-family containers, inspected (env, ports).
func (c *Client) Discover(ctx context.Context) ([]Container, error) {
	list, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []Container
	for _, ct := range list {
		if ct.State != "running" || Engine(ct.Image) == "" {
			continue
		}
		full, err := c.Inspect(ctx, ct.ID)
		if err != nil {
			continue
		}
		out = append(out, full)
	}
	return out, nil
}

// Creds are connection details read from a container's environment.
type Creds struct {
	User, Database string
	Password       string
	PasswordKnown  bool   // false when only *_FILE secrets are used
	PasswordVar    string // env var holding the password ("" when empty is allowed)
}

func (ct Container) env(keys ...string) (string, string, bool) {
	for _, k := range keys {
		for _, kv := range ct.Env {
			if name, v, ok := strings.Cut(kv, "="); ok && name == k {
				return v, k, true
			}
		}
	}
	return "", "", false
}

// Credentials prefers root when its password is known, then the app user.
// For Postgres images it reads the official image's POSTGRES_* variables.
func (ct Container) Credentials() Creds {
	if IsPostgresImage(ct.Image) {
		return ct.pgCredentials()
	}
	c := Creds{User: "root"}
	c.Database, _, _ = ct.env("MYSQL_DATABASE", "MARIADB_DATABASE")
	if pw, k, ok := ct.env("MYSQL_ROOT_PASSWORD", "MARIADB_ROOT_PASSWORD"); ok {
		c.Password, c.PasswordVar, c.PasswordKnown = pw, k, true
		return c
	}
	if v, _, ok := ct.env("MYSQL_ALLOW_EMPTY_PASSWORD", "MARIADB_ALLOW_EMPTY_ROOT_PASSWORD"); ok && v != "" && v != "no" && v != "0" {
		c.PasswordKnown = true
		return c
	}
	if u, _, ok := ct.env("MYSQL_USER", "MARIADB_USER"); ok && u != "" {
		c.User = u
		if pw, k, ok := ct.env("MYSQL_PASSWORD", "MARIADB_PASSWORD"); ok {
			c.Password, c.PasswordVar, c.PasswordKnown = pw, k, true
		}
	}
	return c
}

func (ct Container) pgCredentials() Creds {
	c := Creds{User: "postgres"}
	if u, _, ok := ct.env("POSTGRES_USER"); ok && u != "" {
		c.User = u
	}
	c.Database = c.User
	if d, _, ok := ct.env("POSTGRES_DB"); ok && d != "" {
		c.Database = d
	}
	if pw, k, ok := ct.env("POSTGRES_PASSWORD"); ok {
		c.Password, c.PasswordVar, c.PasswordKnown = pw, k, true
	} else if m, _, ok := ct.env("POSTGRES_HOST_AUTH_METHOD"); ok && m == "trust" {
		c.PasswordKnown = true
	}
	return c
}
