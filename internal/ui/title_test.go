package ui

import (
	"testing"

	"github.com/mattlibera/omasql/internal/config"
)

func TestWindowTitle(t *testing.T) {
	for _, tc := range []struct {
		c    *config.Connection
		db   string
		want string
	}{
		{nil, "", "omasql"},
		{&config.Connection{Name: "shop (Sail)", Env: "local"}, "laravel", "shop (Sail) · laravel — omasql"},
		{&config.Connection{Name: "shop", Env: "production"}, "laravel", "PRODUCTION · shop · laravel — omasql"},
		{&config.Connection{Name: "s", Env: "staging"}, "", "STAGING · s — omasql"},
		{&config.Connection{ID: "app-pg"}, "public", "app-pg · public — omasql"},
	} {
		if got := windowTitle(tc.c, tc.db); got != tc.want {
			t.Errorf("windowTitle(%+v, %q) = %q, want %q", tc.c, tc.db, got, tc.want)
		}
	}
}
