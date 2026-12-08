package psql

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" driver
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testIssuer = "https://okta.example.com/oauth2/default"

// errTestResolver is what the test IdentityIssuersFunc fails with.
var errTestResolver = errors.New("resolve identity issuers")

type sourceRef struct {
	Version int64
	Type    goose.MigrationType
	Path    string
}

func TestNewProviderSources(t *testing.T) {
	// sql.Open does not connect, so no database is needed to list the sources.
	db, err := sql.Open("pgx", "postgres://unused.invalid/governor")
	require.NoError(t, err)

	t.Cleanup(func() { _ = db.Close() })

	// A globally registered Go migration must not reach the Provider: only the
	// migrations that NewProvider passes itself are applied.
	require.NoError(t, goose.SetGlobalMigrations(goose.NewGoMigration(99, nil, nil)))
	t.Cleanup(goose.ResetGlobalMigrations)

	p, err := NewProvider(db, WithIdentityIssuers(StaticIssuers(testIssuer)))
	require.NoError(t, err)

	got := []sourceRef{}
	for _, s := range p.ListSources() {
		got = append(got, sourceRef{Version: s.Version, Type: s.Type, Path: s.Path})
	}

	assert.Equal(t, []sourceRef{
		{Version: 1, Type: goose.TypeSQL, Path: "00001_initial.sql"},
		{Version: 2, Type: goose.TypeSQL, Path: "00002_add_unique_user_group_request_constraint.sql"},
		{Version: 3, Type: goose.TypeSQL, Path: "00003_extension_resource_owners.sql"},
		{Version: 4, Type: goose.TypeSQL, Path: "00004_group_metadata.sql"},
		{Version: 5, Type: goose.TypeSQL, Path: "00005_extension_resource_annotations.sql"},
		{Version: 6, Type: goose.TypeSQL, Path: "00006_user_external_ids.sql"},
		{Version: 7, Type: goose.TypeGo, Path: "00007_backfill_user_external_ids.go"},
		{Version: 8, Type: goose.TypeSQL, Path: "00008_drop_users_external_id.sql"},
	}, got)
}

func TestRunContextUp(t *testing.T) {
	tests := []struct {
		name        string
		issuers     []string
		wantErr     error
		wantVersion int64
		wantRows    []externalIDRow
	}{
		{
			name:        "one flagged provider runs the backfill",
			issuers:     []string{testIssuer},
			wantVersion: 8,
			wantRows: []externalIDRow{
				{Email: "alice@example.com", Iss: testIssuer, ExternalID: "okta-alice"},
				{Email: "bob@example.com", Iss: testIssuer, ExternalID: "okta-bob"},
			},
		},
		{
			name:        "no flagged provider",
			issuers:     nil,
			wantErr:     ErrIdentityProviderCount,
			wantVersion: 6,
			wantRows:    []externalIDRow{},
		},
		{
			name:        "two flagged providers",
			issuers:     []string{testIssuer, pingIssuer},
			wantErr:     ErrIdentityProviderCount,
			wantVersion: 6,
			wantRows:    []externalIDRow{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := migratedTo(t, 6, backfillSeed)

			m := NewMigrator(WithIdentityIssuers(StaticIssuers(tt.issuers...)))

			err := m.RunContext(context.Background(), db, "up", nil)
			assert.ErrorIs(t, err, tt.wantErr)
			assertGooseGlobalsReset(t)

			assert.Equal(t, tt.wantVersion, dbVersion(t, db))
			assert.Equal(t, tt.wantRows, externalIDRows(t, db))
		})
	}
}

func TestRunContextIgnoresEarlierRegistrations(t *testing.T) {
	db := migratedTo(t, 6, backfillSeed)

	// A Go migration registered before the call, by an earlier run or another
	// package, must not reach the run: version 99 would be applied after 00008.
	require.NoError(t, goose.SetGlobalMigrations(goose.NewGoMigration(99, nil, nil)))
	t.Cleanup(goose.ResetGlobalMigrations)

	m := NewMigrator(WithIdentityIssuers(StaticIssuers(testIssuer)))
	require.NoError(t, m.RunContext(context.Background(), db, "up", nil))
	assert.Equal(t, int64(8), dbVersion(t, db))
}

// TestMigratorWithoutIdentityIssuers checks the default resolver: a Migrator
// built without WithIdentityIssuers reports no issuer at all, exactly as an
// empty issuer list does.
func TestMigratorWithoutIdentityIssuers(t *testing.T) {
	db := migratedTo(t, 6, backfillSeed)

	err := NewMigrator().RunContext(context.Background(), db, "up", nil)
	assert.ErrorIs(t, err, ErrIdentityProviderCount)
	assert.ErrorContains(t, err, "found 0")
	assert.Equal(t, int64(6), dbVersion(t, db))
}

// TestMigratorResolvesIssuersLazily checks that the issuers are read when
// migration 00007 runs and not before: the commands that never reach it must
// run with a resolver that cannot answer.
func TestMigratorResolvesIssuersLazily(t *testing.T) {
	tests := []struct {
		name    string
		command string
		args    []string
		start   int64
		wantErr error
	}{
		{name: "create", command: "create", args: []string{"add_foo", "sql"}},
		{name: "fix", command: "fix"},
		{name: "status", command: "status", start: 6},
		{name: "version", command: "version", start: 6},
		{name: "up reads the issuers", command: "up", start: 6, wantErr: errTestResolver},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			resolver := func() ([]string, error) {
				calls++

				return nil, errTestResolver
			}

			db := unconnectedDB(t)
			if tt.start > 0 {
				db = migratedTo(t, tt.start, nil)
			} else {
				t.Chdir(t.TempDir())
				require.NoError(t, os.Mkdir("migrations", 0o750))
				require.NoError(t, os.WriteFile(filepath.Join("migrations", "00001_initial.sql"), []byte("-- +goose Up\n"), 0o600))
			}

			m := NewMigrator(WithIdentityIssuers(resolver))

			err := m.RunContext(context.Background(), db, tt.command, tt.args)
			assert.ErrorIs(t, err, tt.wantErr)

			if tt.wantErr == nil {
				assert.Equal(t, 0, calls, "the issuers must not be read")
			} else {
				assert.Positive(t, calls, "the issuers must be read")
			}
		})
	}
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

// assertGooseGlobalsReset checks that goose's package-level API is back to
// its defaults: no registered Go migration and the OS filesystem. An empty
// directory then holds no migrations; a registered Go migration would be
// listed, and with the embedded filesystem the directory would not exist.
func assertGooseGlobalsReset(t *testing.T) {
	t.Helper()

	_, err := goose.CollectMigrations(t.TempDir(), 0, goose.MaxVersion)
	assert.ErrorIs(t, err, goose.ErrNoMigrationFiles)
}
