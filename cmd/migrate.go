package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	_ "github.com/cockroachdb/cockroach-go/v2/crdb/crdbpgxv5" // crdb retries and postgres interface
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/metal-toolbox/hollow-toolbox/ginjwt"
	"github.com/pressly/goose/v3"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	governordb "github.com/metal-toolbox/governor-api/db"
	crdbmigrations "github.com/metal-toolbox/governor-api/db/crdb"
	psqlmigrations "github.com/metal-toolbox/governor-api/db/psql"
	"github.com/metal-toolbox/governor-api/pkg/configs"
)

// cmdTracerName names the tracer of the migration spans.
const cmdTracerName = "github.com/metal-toolbox/governor-api/cmd"

// migrateCmd represents the migrate command
var migrateCmd = &cobra.Command{
	Use:   "migrate <command> [args]",
	Short: "A brief description of your command",
	Long: `Migrate provides a wrapper around the "goose" migration tool.

Commands:
up                   Migrate the DB to the most recent version available
up-by-one            Migrate the DB up by 1
up-to VERSION        Migrate the DB to a specific VERSION
down                 Roll back the version by 1
down-to VERSION      Roll back to a specific VERSION
redo                 Re-run the latest migration
reset                Roll back all migrations
status               Dump the migration status for the current DB
version              Print the current version of the database
create NAME [sql|go] Creates new migration file with the current timestamp
fix                  Apply sequential ordering to migrations
	`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return migrate(cmd.Context(), args[0], args[1:])
	},
}

func init() {
	rootCmd.AddCommand(migrateCmd)

	migrateCmd.PersistentFlags().String("db-driver", "postgres", "Database driver to use for migrations (default: postgres)")
	viperBindFlag("db.driver", migrateCmd.PersistentFlags().Lookup("db-driver"))
}

func migrate(ctx context.Context, command string, args []string) error {
	db, err := goose.OpenDBWithDriver("postgres", viper.GetString("db.uri"))
	if err != nil {
		return fmt.Errorf("open DB: %w", err)
	}

	defer func() {
		if err := db.Close(); err != nil {
			logger.Fatalw("failed to close DB", "error", err)
		}
	}()

	return runMigrate(ctx, db, viper.GetViper(), command, args)
}

// identityIssuersFrom returns the resolver migration 00007 reads its issuers
// from: the issuers of the oidc providers with identity.enabled in v, in
// config order. A config with no oidc block at all, or with no identity
// provider, is left to 00007, which reports "found 0" rather than the command
// failing on a missing config; a config that is present but invalid, or whose
// providers of one issuer disagree on identity.enabled, still fails.
func identityIssuersFrom(v *viper.Viper) psqlmigrations.IdentityIssuersFunc {
	return func() ([]string, error) {
		auths, err := configs.GetAuthFromFlags(v)
		if err != nil {
			if errors.Is(err, ginjwt.ErrMissingAuthConfig) {
				return nil, nil
			}

			return nil, fmt.Errorf("load oidc config: %w", err)
		}

		if err := auths.Validate(); err != nil && !errors.Is(err, configs.ErrNoIdentityProvider) {
			return nil, fmt.Errorf("validate oidc config: %w", err)
		}

		return auths.IdentityIssuers(), nil
	}
}

// runMigrate runs a migrate command against db with the driver configured in
// v. On PostgreSQL the oidc providers of v are read by migration 00007 when it
// runs, so create, fix, status and version work without an oidc config.
func runMigrate(ctx context.Context, db *sql.DB, v *viper.Viper, command string, args []string) error {
	driver := v.GetString("db.driver")

	ctx, span := otel.GetTracerProvider().Tracer(cmdTracerName).Start(ctx, "runMigrate",
		trace.WithAttributes(attribute.String("migration.command", command), attribute.String("db.driver", driver)))
	defer span.End()

	var migrator governordb.Migrator

	switch driver {
	case "postgres":
		// The resolver closes over v, so migration 00007 reads the identity
		// issuers from that config when it runs, and the commands that never
		// reach 00007 need no oidc config at all.
		migrator = psqlmigrations.NewMigrator(
			psqlmigrations.WithIdentityIssuers(identityIssuersFrom(v)),
			psqlmigrations.WithLogger(logger.Desugar()),
		)
	case "crdb":
		migrator = crdbmigrations.NewMigrator()
	default:
		return spanError(span, fmt.Errorf("%w: %s", ErrUnsupportedDBDriver, driver))
	}

	if err := migrator.RunContext(ctx, db, command, args); err != nil {
		return spanError(span, fmt.Errorf("migrate %s: %w", command, err))
	}

	return nil
}

// RunMigration applies every pending PostgreSQL migration, as the service does
// at start-up. auths are the oidc providers; migration 00007 needs exactly one
// of them with identity.enabled when it is still pending. It runs through the
// goose Provider, so it touches none of goose's package-level state.
func RunMigration(ctx context.Context, db *sql.DB, auths configs.AuthConfigs) error {
	ctx, span := otel.GetTracerProvider().Tracer(cmdTracerName).Start(ctx, "RunMigration")
	defer span.End()

	p, err := psqlmigrations.NewProvider(db,
		psqlmigrations.WithIdentityIssuers(psqlmigrations.StaticIssuers(auths.IdentityIssuers()...)),
		psqlmigrations.WithLogger(logger.Desugar()),
	)
	if err != nil {
		return spanError(span, fmt.Errorf("migration provider: %w", err))
	}

	results, err := p.Up(ctx)
	if err != nil {
		return spanError(span, fmt.Errorf("run migrations: %w", err))
	}

	for _, r := range results {
		logger.Infow("applied migration", "version", r.Source.Version, "source", r.Source.Path, "duration_ms", r.Duration.Milliseconds())
	}

	return nil
}

// spanError records err on span, marks the span failed and returns err.
func spanError(span trace.Span, err error) error {
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())

	return err
}
