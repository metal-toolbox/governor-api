// Package crdb provides an embedded filesystem containing all the crdb migrations
package crdb

import (
	"context"
	"database/sql"
	"embed"

	"github.com/pressly/goose/v3"

	"github.com/metal-toolbox/governor-api/db"
)

// Migrations contain an embedded filesystem with all the sql migration files
//
//go:embed migrations/*.sql
var Migrations embed.FS

// Migrator runs the crdb migrations through goose's package-level API.
type Migrator struct{}

var _ db.Migrator = (*Migrator)(nil)

// NewMigrator returns the Migrator for the crdb migrations.
func NewMigrator() *Migrator {
	return &Migrator{}
}

// RunContext runs a goose CLI command (up, down, status, create, ...) on the
// crdb migrations. They are SQL only, and they set no goose dialect: goose's
// default is the one they have always run with. Globally registered Go
// migrations are cleared first, because a Go migration registered for
// postgres would collide with their version numbers.
//
// RunContext changes goose's global state (registered Go migrations, base
// filesystem), so it is not safe for concurrent use. When it returns, the base
// filesystem is the OS one again.
func (m *Migrator) RunContext(ctx context.Context, db *sql.DB, command string, args []string) error {
	goose.ResetGlobalMigrations()
	goose.SetBaseFS(Migrations)

	defer goose.SetBaseFS(nil)

	return goose.RunContext(ctx, command, db, "migrations", args...)
}
