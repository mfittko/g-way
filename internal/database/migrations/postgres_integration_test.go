//go:build postgres && integration

// Package migrations provides PostgreSQL integration tests for the migration system.
// These tests require a real PostgreSQL instance and are run with:
//
//	go test -v -race -tags=postgres,integration ./internal/database/migrations/...
//
// Environment variables required:
//
//	TEST_POSTGRES_URL - PostgreSQL connection string
//
// Run PostgreSQL with Docker Compose:
//
//	./scripts/run-postgres-integration.sh
package migrations

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowMigration runs long enough for a second instance to start during the migration.
const slowMigration = `-- +goose Up
CREATE TABLE a (id int);
SELECT pg_sleep(3);
INSERT INTO a VALUES (1);
-- +goose Down
DROP TABLE a;
`

// getTestPostgresURL returns the PostgreSQL connection URL from environment.
func getTestPostgresURL(t *testing.T) string {
	t.Helper()

	url := os.Getenv("TEST_POSTGRES_URL")
	if url == "" {
		url = os.Getenv("DATABASE_URL")
	}
	if url == "" {
		t.Skip("TEST_POSTGRES_URL or DATABASE_URL not set; skipping PostgreSQL integration test")
	}

	return url
}

// setupPostgresDB creates a PostgreSQL database connection for testing.
func setupPostgresDB(t *testing.T) *sql.DB {
	t.Helper()

	url := getTestPostgresURL(t)

	db, err := sql.Open("pgx", url)
	require.NoError(t, err, "Failed to open PostgreSQL connection")
	require.NoError(t, db.Ping(), "Failed to ping PostgreSQL")

	// Configure connection pool for tests
	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(time.Minute)

	return db
}

// newPostgresDatabase creates a database for one test and returns its URL.
func newPostgresDatabase(t *testing.T) *url.URL {
	t.Helper()
	admin := setupPostgresDB(t)
	t.Cleanup(func() { _ = admin.Close() })

	name := fmt.Sprintf("migration_test_%d", time.Now().UnixNano())
	_, err := admin.Exec("CREATE DATABASE " + name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := admin.Exec("DROP DATABASE " + name + " WITH (FORCE)")
		assert.NoError(t, err)
	})

	u, err := url.Parse(getTestPostgresURL(t))
	require.NoError(t, err)
	u.Path = "/" + name
	return u
}

// openPostgres opens a pool of its own, as a separate instance does.
func openPostgres(t *testing.T, u *url.URL) *sql.DB {
	t.Helper()
	db, err := sql.Open("pgx", u.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// migrationsDir returns a directory with one migration.
func migrationsDir(t *testing.T, content string) string {
	t.Helper()
	dir := createTempMigrationsDir(t)
	writeMigrationFile(t, dir, "00001_a.sql", content)
	return dir
}

// queryInt returns the number that the query selects.
func queryInt(t *testing.T, db *sql.DB, query string, args ...any) (n int) {
	t.Helper()
	require.NoError(t, db.QueryRow(query, args...).Scan(&n))
	return n
}

// lockHolders counts the sessions that hold the migration lock and whose last statement matches the pattern.
func lockHolders(t *testing.T, db *sql.DB, pattern string) int {
	t.Helper()
	return queryInt(t, db, `
		SELECT count(*) FROM pg_locks l JOIN pg_stat_activity a USING (pid)
		WHERE l.locktype = 'advisory' AND l.granted AND a.datname = current_database()
		AND l.classid::bigint = 0 AND l.objid::bigint = 3141592653 AND a.query LIKE $1`, pattern)
}

// requireMigrating waits until the session that holds the lock runs the slow statement.
func requireMigrating(t *testing.T, db *sql.DB) {
	t.Helper()
	require.Eventually(t, func() bool { return lockHolders(t, db, "%pg_sleep%") == 1 },
		10*time.Second, 50*time.Millisecond, "the migrating session must hold the lock")
}

func TestPostgresIntegration_TwoInstances(t *testing.T) {
	u := newPostgresDatabase(t)
	dir := migrationsDir(t, slowMigration)
	db := openPostgres(t, u)

	results := make(chan error, 2)
	for range 2 {
		runner := NewMigrationRunner(openPostgres(t, u), dir)
		go func() { results <- runner.Up() }()
	}
	requireMigrating(t, db)
	require.NoError(t, <-results)
	require.NoError(t, <-results)

	assert.Equal(t, 1, queryInt(t, db, "SELECT count(*) FROM a"))
	assert.Equal(t, 1, queryInt(t, db, "SELECT count(*) FROM goose_db_version WHERE version_id = 1"))
	assert.Zero(t, lockHolders(t, db, "%"))
}

func TestPostgresIntegration_DownReleasesLock(t *testing.T) {
	u := newPostgresDatabase(t)
	db := openPostgres(t, u)
	runner := NewMigrationRunner(openPostgres(t, u), migrationsDir(t, "-- +goose Up\nCREATE TABLE a (id int);\n-- +goose Down\nDROP TABLE a;\n"))
	require.NoError(t, runner.Up())

	require.NoError(t, runner.Down())
	assert.Zero(t, queryInt(t, db, "SELECT count(*) FROM pg_tables WHERE tablename = 'a'"))
	assert.Zero(t, lockHolders(t, db, "%"))

	require.ErrorContains(t, runner.Down(), "no current version found")
	assert.Zero(t, lockHolders(t, db, "%"))
}

func TestPostgresIntegration_FailedMigrationReleasesLock(t *testing.T) {
	u := newPostgresDatabase(t)
	runner := NewMigrationRunner(openPostgres(t, u), migrationsDir(t, "-- +goose Up\nSELECT 1/0;\n"))

	require.ErrorContains(t, runner.Up(), "division by zero")
	assert.Zero(t, lockHolders(t, openPostgres(t, u), "%"))
}

// TestPostgresIntegration_CrashChild is the process that TestPostgresIntegration_Crash kills.
func TestPostgresIntegration_CrashChild(t *testing.T) {
	dir := os.Getenv("TEST_CRASH_MIGRATIONS")
	if dir == "" {
		t.Skip("runs only as a child process of TestPostgresIntegration_Crash")
	}
	db := setupPostgresDB(t)
	defer db.Close()
	require.NoError(t, NewMigrationRunner(db, dir).Up())
}

func TestPostgresIntegration_Crash(t *testing.T) {
	u := newPostgresDatabase(t)
	dir := migrationsDir(t, slowMigration)
	db := openPostgres(t, u)

	child := exec.Command(os.Args[0], "-test.run=^TestPostgresIntegration_CrashChild$")
	child.Env = append(os.Environ(), "TEST_POSTGRES_URL="+u.String(), "TEST_CRASH_MIGRATIONS="+dir)
	require.NoError(t, child.Start())
	kill := func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	}
	t.Cleanup(kill)
	requireMigrating(t, db)
	kill()
	require.Equal(t, 1, lockHolders(t, db, "%pg_sleep%"), "PostgreSQL must still run the interrupted statement")

	require.NoError(t, NewMigrationRunner(db, dir).Up())
	assert.Equal(t, 1, queryInt(t, db, "SELECT count(*) FROM a"))
}

// holdLock takes the migration lock on the only connection of the returned pool.
func holdLock(t *testing.T, u *url.URL) *sql.DB {
	t.Helper()
	holder := openPostgres(t, u)
	holder.SetMaxOpenConns(1)
	_, err := holder.Exec("SELECT pg_advisory_lock(3141592653)")
	require.NoError(t, err)
	return holder
}

func TestPostgresIntegration_PendingMigrationWaitsForLock(t *testing.T) {
	u := newPostgresDatabase(t)
	db := openPostgres(t, u)
	db.SetMaxOpenConns(1)
	runner := NewMigrationRunner(db, migrationsDir(t, "-- +goose Up\nCREATE TABLE a (id int);\n"))
	holder := holdLock(t, u)

	result := make(chan error, 1)
	go func() { result <- runner.Up() }()
	select {
	case err := <-result:
		t.Fatalf("Up() must wait for the lock, but it returned: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}
	_, err := holder.Exec("SELECT pg_advisory_unlock(3141592653)")
	require.NoError(t, err)
	require.NoError(t, <-result)
	assert.Zero(t, queryInt(t, db, "SELECT count(*) FROM a"))
}

func TestPostgresIntegration_NothingPendingNeedsNoLock(t *testing.T) {
	u := newPostgresDatabase(t)
	db := openPostgres(t, u)
	db.SetMaxOpenConns(1)
	runner := NewMigrationRunner(db, migrationsDir(t, "-- +goose Up\nCREATE TABLE a (id int);\n"))
	require.NoError(t, runner.Up())
	holdLock(t, u)

	start := time.Now()
	require.NoError(t, runner.Up())
	assert.Less(t, time.Since(start), time.Second)
}

func TestPostgresIntegration_VersionTableInOtherSchema(t *testing.T) {
	// The second name needs SQL quotes, because PostgreSQL folds an unquoted name to lower case.
	for _, quoted := range []string{"public", `"MyApp"`} {
		schema := strings.Trim(quoted, `"`)
		t.Run(schema, func(t *testing.T) {
			u := newPostgresDatabase(t)
			query := u.Query()
			// As in the default search_path, the schema with the name of the user comes first.
			query.Set("search_path", `"$user",`+quoted)
			u.RawQuery = query.Encode()
			dir := migrationsDir(t, "-- +goose Up\nCREATE TABLE a (id int);\n-- +goose Down\nDROP TABLE a;\n")
			db := openPostgres(t, u)
			_, err := db.Exec("CREATE SCHEMA IF NOT EXISTS " + quoted)
			require.NoError(t, err)
			runner := NewMigrationRunner(db, dir)
			require.NoError(t, runner.Up())

			_, err = db.Exec("CREATE SCHEMA AUTHORIZATION CURRENT_USER")
			require.NoError(t, err)
			var user string
			require.NoError(t, db.QueryRow("SELECT current_schema()").Scan(&user))
			require.NotEqual(t, schema, user)
			writeMigrationFile(t, dir, "00002_b.sql", "-- +goose Up\nCREATE TABLE b (id int);\n")

			for _, run := range []func() error{runner.Up, runner.Down} {
				err := run()
				require.ErrorContains(t, err, fmt.Sprintf("is in schema %q", schema))
				assert.ErrorContains(t, err, fmt.Sprintf("%q", user))
				assert.ErrorContains(t, err, "set search_path="+quoted+" in DATABASE_URL")
			}
			assert.Zero(t, queryInt(t, db, "SELECT count(*) FROM pg_tables WHERE schemaname = $1", user))
			assert.Equal(t, 2, queryInt(t, db, "SELECT count(*) FROM pg_tables WHERE schemaname = $1", schema),
				"only a and goose_db_version may exist")

			query.Set("search_path", quoted)
			u.RawQuery = query.Encode()
			recovered := openPostgres(t, u)
			require.NoError(t, NewMigrationRunner(recovered, dir).Up(), "the recovery in the error must work")
			assert.Zero(t, queryInt(t, recovered, "SELECT count(*) FROM "+quoted+".b"))
		})
	}
}

func TestPostgresIntegration_SetupErrors(t *testing.T) {
	db := openPostgres(t, newPostgresDatabase(t))
	runner := NewMigrationRunner(db, t.TempDir())
	require.ErrorContains(t, runner.Up(), "no migration")
	require.ErrorContains(t, runner.Down(), "no migration")

	require.NoError(t, db.Close())
	require.ErrorContains(t, runner.Up(), "database is closed")
}

// TestPostgresIntegration_MigrationUp tests migration Up() on PostgreSQL.
// Note: We don't test Down() here because it would drop tables that other
// concurrent tests depend on. The lock tests run Down() in their own databases.
func TestPostgresIntegration_MigrationUp(t *testing.T) {
	db := setupPostgresDB(t)
	defer db.Close()

	// Get the PostgreSQL migrations path
	migrationsPath, err := getPostgresMigrationsPath()
	require.NoError(t, err, "Should find PostgreSQL migrations path")

	runner := NewMigrationRunner(db, migrationsPath)

	// Get initial version
	initialVersion, err := runner.Version()
	require.NoError(t, err)
	t.Logf("Initial migration version: %d", initialVersion)

	// Ensure migrations are applied
	err = runner.Up()
	require.NoError(t, err, "Up() should succeed")

	// Check version after up
	afterUpVersion, err := runner.Version()
	require.NoError(t, err)
	t.Logf("After Up() version: %d", afterUpVersion)
	assert.GreaterOrEqual(t, afterUpVersion, int64(1))

	// Verify tables exist
	tables := []string{"projects", "tokens", "audit_events"}
	for _, table := range tables {
		var exists bool
		err := db.QueryRow(`
			SELECT EXISTS (
				SELECT FROM information_schema.tables
				WHERE table_schema = 'public'
				AND table_name = $1
			)
		`, table).Scan(&exists)
		require.NoError(t, err)
		assert.True(t, exists, "Table %s should exist", table)
	}

	// Re-running Up() should be idempotent
	err = runner.Up()
	require.NoError(t, err, "Re-Up() should succeed (idempotent)")
}

// TestPostgresIntegration_ConcurrentMigrations starts five instances with the real migrations on an empty database.
func TestPostgresIntegration_ConcurrentMigrations(t *testing.T) {
	u := newPostgresDatabase(t)
	migrationsPath, err := getPostgresMigrationsPath()
	require.NoError(t, err)

	const instances = 5
	results := make(chan error, instances)
	for range instances {
		runner := NewMigrationRunner(openPostgres(t, u), migrationsPath)
		go func() { results <- runner.Up() }()
	}
	for range instances {
		assert.NoError(t, <-results)
	}

	version, err := NewMigrationRunner(openPostgres(t, u), migrationsPath).Version()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, version, int64(1), "Migrations should be applied")
}

// getPostgresMigrationsPath returns the path to PostgreSQL migrations.
func getPostgresMigrationsPath() (string, error) {
	// Try common paths
	paths := []string{
		"sql/postgres",
		"../migrations/sql/postgres",
		"../../internal/database/migrations/sql/postgres",
		"internal/database/migrations/sql/postgres",
	}

	for _, path := range paths {
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}

	// Try from current working directory
	cwd, err := os.Getwd()
	if err == nil {
		testPaths := []string{
			cwd + "/sql/postgres",
			cwd + "/../sql/postgres",
		}
		for _, path := range testPaths {
			if _, err := os.Stat(path); err == nil {
				return path, nil
			}
		}
	}

	return "", os.ErrNotExist
}
