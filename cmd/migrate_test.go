package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jmoiron/sqlx"
	"github.com/metal-toolbox/hollow-toolbox/ginjwt"
	"github.com/pressly/goose/v3"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/zap"

	psqlmigrations "github.com/metal-toolbox/governor-api/db/psql"
	"github.com/metal-toolbox/governor-api/internal/backupper"
	"github.com/metal-toolbox/governor-api/internal/dbtools"
	"github.com/metal-toolbox/governor-api/pkg/configs"
)

// testIdentityIssuer is the one identity provider the test databases are migrated with.
const testIdentityIssuer = "https://okta.example.com/oauth2/default"

const identityOIDCConfig = `
oidc:
  - enabled: true
    audience: api
    issuer: ` + testIdentityIssuer + `
    jwksuri: https://okta.example.com/jwks
    identity:
      enabled: true
`

// noOIDCConfig has no oidc block at all.
const noOIDCConfig = "logging:\n  debug: false\n"

// conflictingIdentityOIDCConfig has two providers on one issuer that disagree
// on identity.enabled.
const conflictingIdentityOIDCConfig = identityOIDCConfig + `
  - enabled: true
    audience: other-api
    issuer: ` + testIdentityIssuer + `
    jwksuri: https://okta.example.com/jwks
`

const noIdentityOIDCConfig = `
oidc:
  - enabled: true
    audience: api
    issuer: https://okta.example.com/oauth2/default
    jwksuri: https://okta.example.com/jwks
`

func TestMain(m *testing.M) {
	// cobra's initConfig sets the package logger; tests call the commands directly.
	logger = zap.NewNop().Sugar()

	os.Exit(m.Run())
}

// configFor returns a viper instance with driver as db.driver and cfg as the
// rest of the config.
func configFor(t *testing.T, driver, cfg string) *viper.Viper {
	t.Helper()

	v := viper.New()
	v.SetConfigType("yaml")
	require.NoError(t, v.ReadConfig(strings.NewReader(cfg)))
	v.Set("db.driver", driver)

	return v
}

// migratedTestDB returns a fresh database migrated to version with
// testIdentityIssuer as the only identity provider.
func migratedTestDB(t *testing.T, version int64) *sql.DB {
	t.Helper()

	db := dbtools.NewPGTestServer(t)

	p, err := psqlmigrations.NewProvider(db, psqlmigrations.WithIdentityIssuers(psqlmigrations.StaticIssuers(testIdentityIssuer)))
	require.NoError(t, err)

	_, err = p.UpTo(context.Background(), version)
	require.NoError(t, err)

	return db
}

func testDBVersion(t *testing.T, db *sql.DB) int64 {
	t.Helper()

	p, err := psqlmigrations.NewProvider(db, psqlmigrations.WithIdentityIssuers(psqlmigrations.StaticIssuers(testIdentityIssuer)))
	require.NoError(t, err)

	v, err := p.GetDBVersion(context.Background())
	require.NoError(t, err)

	return v
}

func hasVersionTable(t *testing.T, db *sql.DB) bool {
	t.Helper()

	var exists bool

	require.NoError(t, db.QueryRowContext(context.Background(),
		`SELECT to_regclass('public.goose_db_version') IS NOT NULL`).Scan(&exists))

	return exists
}

// unconnectedDB returns a *sql.DB that never connects, for commands that do
// not touch the database.
func unconnectedDB(t *testing.T) *sql.DB {
	t.Helper()

	db, err := sql.Open("pgx", "postgres://unused.invalid/governor")
	require.NoError(t, err)

	t.Cleanup(func() { _ = db.Close() })

	return db
}

// captureGooseLog sends the goose package log to a buffer for the test, and
// restores goose's package-level logger, base filesystem and Go migration
// registry when the test ends.
func captureGooseLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	buf := &bytes.Buffer{}

	goose.SetLogger(log.New(buf, "", 0))
	t.Cleanup(func() {
		goose.SetLogger(log.Default())
		goose.SetBaseFS(nil)
		goose.ResetGlobalMigrations()
	})

	return buf
}

func TestRunMigratePostgresCommands(t *testing.T) {
	tests := []struct {
		name        string
		start       int64
		command     string
		args        []string
		wantErr     bool
		wantVersion int64
		wantLog     []string
	}{
		{name: "up", start: 5, command: "up", wantVersion: 8, wantLog: []string{"OK   00006_user_external_ids.sql", "OK   00007_backfill_user_external_ids.go", "OK   00008_drop_users_external_id.sql"}},
		{name: "up-by-one", start: 5, command: "up-by-one", wantVersion: 6, wantLog: []string{"OK   00006_user_external_ids.sql"}},
		{name: "up-to", start: 3, command: "up-to", args: []string{"5"}, wantVersion: 5, wantLog: []string{"OK   00004_group_metadata.sql", "OK   00005_extension_resource_annotations.sql"}},
		{name: "up-to without version", start: 3, command: "up-to", wantErr: true, wantVersion: 3},
		{name: "up-to with invalid version", start: 3, command: "up-to", args: []string{"five"}, wantErr: true, wantVersion: 3},
		{name: "down", start: 7, command: "down", wantVersion: 6, wantLog: []string{"OK   00007_backfill_user_external_ids.go"}},
		{name: "down-to", start: 7, command: "down-to", args: []string{"5"}, wantVersion: 5, wantLog: []string{"OK   00007_backfill_user_external_ids.go", "OK   00006_user_external_ids.sql"}},
		{name: "down-to without version", start: 7, command: "down-to", wantErr: true, wantVersion: 7},
		{name: "redo", start: 7, command: "redo", wantVersion: 7, wantLog: []string{"OK   00007_backfill_user_external_ids.go"}},
		{name: "reset", start: 7, command: "reset", wantVersion: 0, wantLog: []string{"OK   00001_initial.sql"}},
		{name: "status", start: 6, command: "status", wantVersion: 6, wantLog: []string{"-- 00006_user_external_ids.sql", "Pending                  -- 00007_backfill_user_external_ids.go"}},
		{name: "version", start: 6, command: "version", wantVersion: 6, wantLog: []string{"goose: version 6"}},
		{name: "unknown command", start: 6, command: "sideways", wantErr: true, wantVersion: 6},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := migratedTestDB(t, tt.start)
			gooseLog := captureGooseLog(t)

			err := runMigrate(context.Background(), db, configFor(t, "postgres", identityOIDCConfig), tt.command, tt.args)
			assert.Equal(t, tt.wantErr, err != nil, "error: %v", err)
			assert.Equal(t, tt.wantVersion, testDBVersion(t, db))

			for _, want := range tt.wantLog {
				assert.Contains(t, gooseLog.String(), want)
			}
		})
	}
}

func TestRunMigratePostgresTwoIdentityProviders(t *testing.T) {
	captureGooseLog(t)

	db := migratedTestDB(t, 6)

	// Two issuers with identity.enabled pass the config check, which needs at
	// least one; migration 00007 needs exactly one and refuses to run.
	cfg := identityOIDCConfig + `
  - enabled: true
    audience: api
    issuer: https://ping.example.com
    jwksuri: https://ping.example.com/jwks
    identity:
      enabled: true
`

	err := runMigrate(context.Background(), db, configFor(t, "postgres", cfg), "up", nil)
	assert.ErrorIs(t, err, psqlmigrations.ErrIdentityProviderCount)
	assert.Equal(t, int64(6), testDBVersion(t, db))
}

// spanResult is the part of a recorded span that the tests compare.
type spanResult struct {
	Name    string
	Command string
	Status  codes.Code
}

func TestRunMigratePostgresSpan(t *testing.T) {
	tests := []struct {
		name    string
		cfg     string
		wantErr error
		want    []spanResult
	}{
		{
			name: "command succeeds",
			cfg:  identityOIDCConfig,
			want: []spanResult{{Name: "runMigrate", Command: "version", Status: codes.Unset}},
		},
		{
			// version never reaches migration 00007, so it needs no provider
			// with identity.enabled.
			name: "command succeeds without an identity provider",
			cfg:  noIdentityOIDCConfig,
			want: []spanResult{{Name: "runMigrate", Command: "version", Status: codes.Unset}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			captureGooseLog(t)

			spans := tracetest.NewSpanRecorder()
			prev := otel.GetTracerProvider()

			otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
			t.Cleanup(func() { otel.SetTracerProvider(prev) })

			err := runMigrate(context.Background(), migratedTestDB(t, 6), configFor(t, "postgres", tt.cfg), "version", nil)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}

			got := []spanResult{}

			for _, s := range spans.Ended() {
				r := spanResult{Name: s.Name(), Status: s.Status().Code}

				for _, a := range s.Attributes() {
					if a.Key == "migration.command" {
						r.Command = a.Value.AsString()
					}
				}

				got = append(got, r)
			}

			assert.Equal(t, tt.want, got)
		})
	}
}

// TestRunMigratePostgresChecksIdentityProviders runs up against an empty
// database. Migration 00007 owns the check, so a config without exactly one
// provider with identity.enabled fails inside the migration: 00001 to 00006
// are committed and the database stays at version 6.
func TestRunMigratePostgresChecksIdentityProviders(t *testing.T) {
	tests := []struct {
		name        string
		cfg         string
		wantErr     error
		wantVersion int64
	}{
		{
			name:        "provider with identity enabled",
			cfg:         identityOIDCConfig,
			wantVersion: 8,
		},
		{
			name:        "no provider with identity enabled",
			cfg:         noIdentityOIDCConfig,
			wantErr:     psqlmigrations.ErrIdentityProviderCount,
			wantVersion: 6,
		},
		{
			name:        "no oidc config",
			cfg:         noOIDCConfig,
			wantErr:     psqlmigrations.ErrIdentityProviderCount,
			wantVersion: 6,
		},
		{
			name:        "providers of one issuer disagree on identity",
			cfg:         conflictingIdentityOIDCConfig,
			wantErr:     configs.ErrConflictingIdentityConfig,
			wantVersion: 6,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			captureGooseLog(t)

			db := dbtools.NewPGTestServer(t)

			err := runMigrate(context.Background(), db, configFor(t, "postgres", tt.cfg), "up", nil)
			assert.ErrorIs(t, err, tt.wantErr)
			assert.True(t, hasVersionTable(t, db))
			assert.Equal(t, tt.wantVersion, testDBVersion(t, db))
		})
	}
}

func TestRunMigrateCRDBSkipsIdentityCheck(t *testing.T) {
	gooseLog := captureGooseLog(t)
	db := dbtools.NewPGTestServer(t)

	// No oidc config at all: the crdb branch must not ask for one.
	err := runMigrate(context.Background(), db, configFor(t, "crdb", noOIDCConfig), "status", nil)
	require.NoError(t, err)

	// 00002_user_gh_id.sql exists only in the crdb migrations, so goose.RunContext
	// listed the crdb set and not the psql Provider's.
	assert.Contains(t, gooseLog.String(), "00002_user_gh_id.sql")
}

// TestRunMigratePostgresWithoutOIDCConfig covers the commands that never
// apply or revert migration 00007: they must run against a config with no oidc
// block at all, since nothing reads the identity issuers.
func TestRunMigratePostgresWithoutOIDCConfig(t *testing.T) {
	tests := []struct {
		name    string
		command string
		args    []string
		start   int64
		wantLog string
	}{
		{name: "create", command: "create", args: []string{"add_foo", "sql"}},
		{name: "fix", command: "fix"},
		{name: "status", command: "status", start: 6, wantLog: "Pending                  -- 00007_backfill_user_external_ids.go"},
		{name: "version", command: "version", start: 6, wantLog: "goose: version 6"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gooseLog := captureGooseLog(t)

			db := unconnectedDB(t)

			if tt.start > 0 {
				db = migratedTestDB(t, tt.start)
			} else {
				t.Chdir(t.TempDir())
				require.NoError(t, os.Mkdir("migrations", 0o750))
				require.NoError(t, os.WriteFile(filepath.Join("migrations", "00001_initial.sql"), []byte("-- +goose Up\n"), 0o600))
			}

			err := runMigrate(context.Background(), db, configFor(t, "postgres", noOIDCConfig), tt.command, tt.args)
			require.NoError(t, err)

			if tt.wantLog != "" {
				assert.Contains(t, gooseLog.String(), tt.wantLog)
			}
		})
	}
}

// TestRunMigrateUnsupportedDriver checks that a driver the switch in
// runMigrate does not name is refused.
func TestRunMigrateUnsupportedDriver(t *testing.T) {
	tests := []struct {
		name    string
		driver  string
		wantMsg string
	}{
		{name: "mysql", driver: "mysql", wantMsg: "unsupported database driver: mysql"},
		{name: "sqlite", driver: "sqlite", wantMsg: "unsupported database driver: sqlite"},
		{name: "empty", driver: "", wantMsg: "unsupported database driver: "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := runMigrate(context.Background(), unconnectedDB(t), configFor(t, tt.driver, noOIDCConfig), "up", nil)
			assert.ErrorIs(t, err, ErrUnsupportedDBDriver)
			assert.EqualError(t, err, tt.wantMsg)
		})
	}
}

func TestRunMigratePostgresCreate(t *testing.T) {
	captureGooseLog(t)

	dir := t.TempDir()
	t.Chdir(dir)
	require.NoError(t, os.Mkdir("migrations", 0o750))

	err := runMigrate(context.Background(), unconnectedDB(t), configFor(t, "postgres", identityOIDCConfig),
		"create", []string{"add_foo", "sql"})
	require.NoError(t, err)

	files, err := filepath.Glob(filepath.Join(dir, "migrations", "*_add_foo.sql"))
	require.NoError(t, err)
	assert.Len(t, files, 1)
}

func TestRunMigratePostgresFix(t *testing.T) {
	captureGooseLog(t)

	dir := t.TempDir()
	t.Chdir(dir)
	require.NoError(t, os.Mkdir("migrations", 0o750))
	require.NoError(t, os.WriteFile(filepath.Join("migrations", "00001_initial.sql"), []byte("-- +goose Up\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join("migrations", "20260101000000_add_foo.sql"), []byte("-- +goose Up\n"), 0o600))

	err := runMigrate(context.Background(), unconnectedDB(t), configFor(t, "postgres", identityOIDCConfig),
		"fix", nil)
	require.NoError(t, err)

	entries, err := os.ReadDir(filepath.Join(dir, "migrations"))
	require.NoError(t, err)

	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}

	assert.Equal(t, []string{"00001_initial.sql", "00002_add_foo.sql"}, names)
}

// restoreUser is the JSON of one user in a backup, without the closing brace.
const restoreUser = `{"id": "00000005-0000-0000-0000-000000000001", "name": "Alice", "email": "alice@example.com",
	"created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z", "metadata": {}`

// identityBackup is a backup that holds the user's identity in user_external_ids.
const identityBackup = `{"users": [` + restoreUser + `}], "user_external_ids": [{
	"id": "00000005-0000-0000-0000-000000000002", "user_id": "00000005-0000-0000-0000-000000000001",
	"iss": "` + testIdentityIssuer + `", "external_id": "okta-alice",
	"created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"}]}`

// legacyBackup is a backup written before user_external_ids existed: the
// user's identity is the external_id field of the user.
const legacyBackup = `{"users": [` + restoreUser + `, "external_id": "okta-alice"}]}`

func TestRestoreWithMigration(t *testing.T) {
	tests := []struct {
		name           string
		db             func(t *testing.T) *sql.DB
		backup         string
		wantErr        error
		wantUsers      int
		wantIdentities []string
	}{
		{
			name:           "backup with identities into an empty database",
			db:             dbtools.NewPGTestServer,
			backup:         identityBackup,
			wantUsers:      1,
			wantIdentities: []string{testIdentityIssuer + " okta-alice"},
		},
		{
			name:           "backup with identities into a migrated database",
			db:             func(t *testing.T) *sql.DB { return migratedTestDB(t, 8) },
			backup:         identityBackup,
			wantUsers:      1,
			wantIdentities: []string{testIdentityIssuer + " okta-alice"},
		},
		{
			name:    "backup without user_external_ids is refused",
			db:      dbtools.NewPGTestServer,
			backup:  legacyBackup,
			wantErr: backupper.ErrBackupWithoutExternalIDs,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			db := tt.db(t)
			auths := []configs.Auth{{
				AuthConfig: ginjwt.AuthConfig{Enabled: true, Issuer: testIdentityIssuer},
				Identity:   configs.IdentityConfig{Enabled: true},
			}}

			r := backupper.New(sqlx.NewDb(db, "postgres"), backupper.DBDriverPostgres)
			restore := func(ctx context.Context) error {
				return r.Restore(ctx, strings.NewReader(tt.backup))
			}

			err := restoreWithMigration(ctx, db, auths, restore)
			assert.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, int64(8), testDBVersion(t, db))

			var users int

			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&users))
			assert.Equal(t, tt.wantUsers, users)

			var identities []string

			rows, err := db.QueryContext(ctx, `SELECT iss || ' ' || external_id FROM user_external_ids ORDER BY 1`)
			require.NoError(t, err)

			defer rows.Close()

			for rows.Next() {
				var id string
				require.NoError(t, rows.Scan(&id))

				identities = append(identities, id)
			}

			require.NoError(t, rows.Err())
			assert.Equal(t, tt.wantIdentities, identities)
		})
	}
}

// TestRestoreMigrateWithoutIdentityProvider runs restore --migrate against an
// empty database with no oidc provider that has identity.enabled. The command
// must return the same error as serve before it applies any migration or
// loads any data.
func TestRestoreMigrateWithoutIdentityProvider(t *testing.T) {
	db := dbtools.NewPGTestServer(t)

	backup := filepath.Join(t.TempDir(), "backup.json")
	require.NoError(t, os.WriteFile(backup, []byte(`{"users": [{"id": "00000000-0000-0000-0000-000000000001", "name": "Alice", "email": "alice@example.com"}]}`), 0o600))

	setGlobalConfig(t, noIdentityOIDCConfig, map[string]any{
		"db.uri":          testDBURI(t, db),
		"restore.driver":  "postgres",
		"restore.input":   backup,
		"restore.migrate": true,
	})

	restoreCMD.SetContext(context.Background())

	err := restoreCMD.RunE(restoreCMD, nil)
	assert.ErrorIs(t, err, configs.ErrNoIdentityProvider)
	assert.ErrorContains(t, err, "set identity.enabled: true on the provider that issued the existing user IDs")
	assert.False(t, hasVersionTable(t, db), "no migration may run")
}
