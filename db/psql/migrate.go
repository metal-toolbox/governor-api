// Package psql provides an embedded filesystem containing all the psql migrations
// and the two ways to run them together with the package's Go migrations: a
// goose Provider, and a Migrator for the goose CLI commands.
package psql

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"

	"github.com/pressly/goose/v3"
	"go.uber.org/zap"

	"github.com/metal-toolbox/governor-api/db"
)

// Migrations contain an embedded filesystem with all the sql migration files
//
//go:embed migrations/*.sql
var Migrations embed.FS

// IdentityIssuersFunc returns the issuers of the oidc providers with
// identity.enabled, in config order. Migration 00007 calls it while it runs,
// so a command that never reaches the migration — create, fix, status,
// version — never needs an oidc config at all. The whole list is returned,
// not the one issuer, because 00007 owns the count check and names every
// issuer it found.
type IdentityIssuersFunc func() ([]string, error)

// StaticIssuers returns an IdentityIssuersFunc for a list of issuers that is
// already known, as the service has it from its own config.
func StaticIssuers(iss ...string) IdentityIssuersFunc {
	return func() ([]string, error) {
		return iss, nil
	}
}

// Option configures NewProvider and NewMigrator.
type Option func(*providerConfig)

type providerConfig struct {
	logger          *zap.Logger
	identityIssuers IdentityIssuersFunc
}

// WithLogger sets the logger the Go migrations write their results to. The
// default discards them.
func WithLogger(l *zap.Logger) Option {
	return func(c *providerConfig) {
		c.logger = l
	}
}

// WithIdentityIssuers sets the resolver migration 00007 reads its identity
// issuers from. The default returns none, so a Provider or a Migrator built
// without it fails 00007 with ErrIdentityProviderCount, found 0.
func WithIdentityIssuers(f IdentityIssuersFunc) Option {
	return func(c *providerConfig) {
		c.identityIssuers = f
	}
}

// Migrator runs the PostgreSQL migrations through goose's package-level API,
// as the goose CLI does. Everything the migrations need beyond the command is
// set here, which is what lets it satisfy db.Migrator next to db/crdb.
type Migrator struct {
	cfg providerConfig
}

var _ db.Migrator = (*Migrator)(nil)

// NewMigrator returns the Migrator for the PostgreSQL migrations.
func NewMigrator(opts ...Option) *Migrator {
	return &Migrator{cfg: newProviderConfig(opts)}
}

// goMigrations returns every Go migration of this package, in version order.
// A new Go migration is added here once and both NewProvider and Migrator pick
// it up; each is built from cfg, so a migration that needs the identity
// issuers gets the resolver of WithIdentityIssuers.
func goMigrations(cfg providerConfig) []*goose.Migration {
	return []*goose.Migration{
		newBackfillMigration(cfg.identityIssuers, cfg.logger),
	}
}

// NewProvider returns the goose Provider for the PostgreSQL migrations. It
// always includes every Go migration of this package, as goMigrations lists
// them. Globally registered goose Go migrations are ignored.
func NewProvider(db *sql.DB, opts ...Option) (*goose.Provider, error) {
	cfg := newProviderConfig(opts)

	// The embedded paths start with migrations/, goose expects the files at the root.
	fsys, err := fs.Sub(Migrations, "migrations")
	if err != nil {
		return nil, err
	}

	return goose.NewProvider(goose.DialectPostgres, db, fsys,
		goose.WithDisableGlobalRegistry(true),
		goose.WithGoMigrations(goMigrations(cfg)...),
	)
}

// RunContext runs a goose CLI command (up, down, status, create, ...) on the
// PostgreSQL migrations through goose's package-level API, as
// goose.RunContext does. Apart from create and fix, it first replaces every
// globally registered goose Go migration with this package's own, as
// goMigrations lists them. create and fix only write migration files: they run
// with no Go migration registered, because fix would count a registered one as
// a migration file.
//
// RunContext changes goose's global state (registered Go migrations, base
// filesystem, dialect), so it is not safe for concurrent use. When it returns,
// no Go migration is registered and the base filesystem is the OS one again.
func (m *Migrator) RunContext(ctx context.Context, db *sql.DB, command string, args []string) error {
	goose.ResetGlobalMigrations()
	defer goose.ResetGlobalMigrations()
	defer goose.SetBaseFS(nil)

	if command != "create" && command != "fix" {
		if err := goose.SetGlobalMigrations(goMigrations(m.cfg)...); err != nil {
			return fmt.Errorf("register go migrations: %w", err)
		}
	}

	goose.SetBaseFS(Migrations)

	if err := goose.SetDialect(string(goose.DialectPostgres)); err != nil {
		return err
	}

	return goose.RunContext(ctx, command, db, "migrations", args...)
}

func newProviderConfig(opts []Option) providerConfig {
	cfg := providerConfig{logger: zap.NewNop(), identityIssuers: StaticIssuers()}

	for _, opt := range opts {
		opt(&cfg)
	}

	return cfg
}
