package ui

import (
	"strings"

	"github.com/mattlibera/omasql/internal/config"
)

// windowTitle names the window after the connection, most specific first so
// a truncated title (Hyprland, tmux #{pane_title}) still tells prod apart:
// "PRODUCTION · shop · laravel — omasql".
func windowTitle(c *config.Connection, database string) string {
	if c == nil {
		return "omasql"
	}
	var parts []string
	if c.Env != "" && c.Env != "local" {
		parts = append(parts, strings.ToUpper(c.Env))
	}
	name := c.Name
	if name == "" {
		name = c.ID
	}
	parts = append(parts, name)
	if database != "" {
		parts = append(parts, database)
	}
	return strings.Join(parts, " · ") + " — omasql"
}
