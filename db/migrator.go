// Package db holds the database migrations of governor, one sub-package per
// driver, and the interface the cmd layer runs them through.
package db

import (
	"context"
	"database/sql"
)

// Migrator runs a goose CLI command (up, down, status, create, ...) with the
// migrations of one driver. Everything a driver needs beyond the command
// itself — the identity issuers of migration 00007, a logger — is set when the
// Migrator is built, which is what lets db/psql and db/crdb share one method.
// Implementations may change goose's package-level state and are not safe for
// concurrent use.
type Migrator interface {
	RunContext(ctx context.Context, db *sql.DB, command string, args []string) error
}
