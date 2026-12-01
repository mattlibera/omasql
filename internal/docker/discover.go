package docker

import (
	"context"
	"regexp"
	"strings"
)

var mysqlImage = regexp.MustCompile(`(?i)(^|/)(mysql|mariadb|percona[a-z-]*)(:|@|$)`)

// IsMySQLImage reports whether an image name looks like MySQL, MariaDB or Percona.
func IsMySQLImage(image string) bool { return mysqlImage.MatchString(image) }

// Discover returns running MySQL-family containers, inspected (env, ports).
func (c *Client) Discover(ctx context.Context) ([]Container, error) {
	list, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []Container
	for _, ct := range list {
		if ct.State != "running" || !IsMySQLImage(ct.Image) {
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
func (ct Container) Credentials() Creds {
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
