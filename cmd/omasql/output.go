package main

import (
	"context"

	"github.com/mattlibera/omasql/internal/config"
	"github.com/mattlibera/omasql/internal/db"
)

// dialectFor guesses the SQL dialect for splitting before connecting.
func dialectFor(ctx context.Context, id string) db.Dialect {
	c, err := findConnection(ctx, id)
	if err == nil && c.Engine == config.Postgres {
		return db.Postgres
	}
	return db.MySQL
}
