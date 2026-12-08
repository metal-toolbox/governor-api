package crdb

import (
	"bytes"
	"context"
	"database/sql"
	"log"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" driver
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metal-toolbox/governor-api/internal/dbtools"
)

// TestMigratorRunContext checks that the crdb Migrator runs the crdb
// migrations and not another driver's: 00002_user_gh_id.sql exists only here.
func TestMigratorRunContext(t *testing.T) {
	buf := &bytes.Buffer{}

	goose.SetLogger(log.New(buf, "", 0))

	t.Cleanup(func() {
		goose.SetLogger(log.Default())
		goose.SetBaseFS(nil)
	})

	db := dbtools.NewPGTestServer(t)

	require.NoError(t, NewMigrator().RunContext(context.Background(), db, "status", nil))
	assert.Contains(t, buf.String(), "00002_user_gh_id.sql")
}

// registerGoMigration7 registers a goose Go migration at version 7 in goose's
// global registry, as the psql Migrator does for 00007_backfill_user_external_ids,
// and returns the number of times it was run. It sends the goose log to the
// returned buffer, and restores goose's package-level state when the test ends.
func registerGoMigration7(t *testing.T) (gooseLog *bytes.Buffer, runs *int) {
	t.Helper()

	buf := &bytes.Buffer{}
	n := 0

	goose.SetLogger(log.New(buf, "", 0))

	t.Cleanup(func() {
		goose.SetLogger(log.Default())
		goose.SetBaseFS(nil)
		goose.ResetGlobalMigrations()
	})

	up := &goose.GoFunc{RunDB: func(context.Context, *sql.DB) error {
		n++

		return nil
	}}

	require.NoError(t, goose.SetGlobalMigrations(goose.NewGoMigration(7, up, nil)))

	return buf, &n
}

// TestMigratorIgnoresRegisteredGoMigrationsStatus checks that a Go migration
// registered globally does not reach a crdb run: version 7 is
// 00007_user_gh_username.sql and nothing else.
func TestMigratorIgnoresRegisteredGoMigrationsStatus(t *testing.T) {
	gooseLog, _ := registerGoMigration7(t)
	db := dbtools.NewPGTestServer(t)

	require.NoError(t, NewMigrator().RunContext(context.Background(), db, "status", nil))
	assert.Contains(t, gooseLog.String(), "00007_user_gh_username.sql")
	assert.NotContains(t, gooseLog.String(), ".go")
}

// TestMigratorIgnoresRegisteredGoMigrationsUp checks that applying version 7
// runs the crdb SQL migration and not a Go migration registered globally.
// CockroachDB is not available to the tests, so the database is PostgreSQL
// with a string type and a users table, which is all 00007_user_gh_username.sql
// needs, and versions 1 to 4 recorded as applied.
func TestMigratorIgnoresRegisteredGoMigrationsUp(t *testing.T) {
	ctx := context.Background()
	gooseLog, runs := registerGoMigration7(t)
	db := dbtools.NewPGTestServer(t)

	_, err := db.ExecContext(ctx, `
		CREATE DOMAIN string AS text;
		CREATE TABLE users (id uuid PRIMARY KEY);
		CREATE TABLE goose_db_version (
			id serial PRIMARY KEY, version_id bigint NOT NULL, is_applied boolean NOT NULL,
			tstamp timestamp NOT NULL DEFAULT now());
		INSERT INTO goose_db_version (version_id, is_applied) VALUES (0, true), (1, true), (2, true), (3, true), (4, true);`)
	require.NoError(t, err)

	require.NoError(t, NewMigrator().RunContext(ctx, db, "up-to", []string{"7"}))
	assert.Equal(t, 0, *runs, "the registered Go migration must not run")
	assert.Contains(t, gooseLog.String(), "OK   00007_user_gh_username.sql")

	var columns int

	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT count(*) FROM information_schema.columns WHERE table_name = 'users' AND column_name = 'github_username'`).Scan(&columns))
	assert.Equal(t, 1, columns)
}
