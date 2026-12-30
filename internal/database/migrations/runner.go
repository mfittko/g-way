// Package migrations provides database migration functionality using goose.
package migrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// postgresLockID identifies the migration lock. Earlier versions use the same ID,
// so an earlier and a later version exclude each other during an update.
const postgresLockID = 3141592653

// MigrationRunner manages database migrations using goose.
type MigrationRunner struct {
	db             *sql.DB
	migrationsPath string
}

// NewMigrationRunner creates a new migration runner.
// db is the database connection, migrationsPath is the directory containing SQL migration files.
func NewMigrationRunner(db *sql.DB, migrationsPath string) *MigrationRunner {
	return &MigrationRunner{
		db:             db,
		migrationsPath: migrationsPath,
	}
}

// Up applies all pending migrations.
// Each migration runs in a transaction and will be rolled back if it fails.
// A lock prevents concurrent migrations in distributed systems.
// On PostgreSQL, Up waits up to five minutes for the lock, and only if a migration is pending.
func (m *MigrationRunner) Up() error {
	if m.db == nil {
		return fmt.Errorf("database connection is nil")
	}
	if m.migrationsPath == "" {
		return fmt.Errorf("migrations path is empty")
	}

	driverName, err := m.detectDriver()
	if err != nil {
		return fmt.Errorf("failed to detect database driver: %w", err)
	}

	if driverName == "postgres" {
		provider, err := m.postgresProvider()
		if err != nil {
			return err
		}
		if _, err := provider.Up(context.Background()); err != nil {
			return fmt.Errorf("failed to apply migrations: %w", err)
		}
		return nil
	}

	// Acquire the lock to prevent concurrent migrations
	release, err := m.acquireMigrationLock()
	if err != nil {
		return fmt.Errorf("failed to acquire migration lock: %w", err)
	}
	defer release()

	if err := goose.SetDialect(driverName); err != nil {
		return fmt.Errorf("failed to set goose dialect: %w", err)
	}

	// Run migrations
	if err := goose.Up(m.db, m.migrationsPath); err != nil {
		return fmt.Errorf("failed to apply migrations: %w", err)
	}

	return nil
}

// Down rolls back the most recently applied migration.
// The rollback runs in a transaction.
func (m *MigrationRunner) Down() error {
	if m.db == nil {
		return fmt.Errorf("database connection is nil")
	}
	if m.migrationsPath == "" {
		return fmt.Errorf("migrations path is empty")
	}

	driverName, err := m.detectDriver()
	if err != nil {
		return fmt.Errorf("failed to detect database driver: %w", err)
	}

	if driverName == "postgres" {
		provider, err := m.postgresProvider()
		if err != nil {
			return err
		}
		_, err = provider.Down(context.Background())
		if errors.Is(err, goose.ErrNoNextVersion) {
			// The provider reports "no next version", which misleads for a rollback.
			err = goose.ErrNoCurrentVersion
		}
		if err != nil {
			return fmt.Errorf("failed to roll back migration: %w", err)
		}
		return nil
	}

	// Acquire migration lock to prevent concurrent operations
	release, err := m.acquireMigrationLock()
	if err != nil {
		return fmt.Errorf("failed to acquire migration lock: %w", err)
	}
	defer release()

	if err := goose.SetDialect(driverName); err != nil {
		return fmt.Errorf("failed to set goose dialect: %w", err)
	}

	// Roll back one migration
	if err := goose.Down(m.db, m.migrationsPath); err != nil {
		return fmt.Errorf("failed to roll back migration: %w", err)
	}

	return nil
}

// postgresProvider returns a goose provider that holds the lock on the connection that migrates.
// PostgreSQL binds the lock to one session, so a lock through the pool does not protect the migration.
func (m *MigrationRunner) postgresProvider() (*goose.Provider, error) {
	// The provider looks for its version table only in the current schema. If the table is in another
	// schema of the search_path, the provider would create a second one and run all migrations again.
	var tableSchema, searchPath, currentSchema string
	err := m.db.QueryRow(`
		SELECT n.nspname, quote_ident(n.nspname), current_schema()
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.oid = to_regclass($1) AND n.nspname <> current_schema()
	`, goose.DefaultTablename).Scan(&tableSchema, &searchPath, &currentSchema)
	if err == nil {
		return nil, fmt.Errorf("the version table %s is in schema %q, but the current schema is %q; set search_path=%s in DATABASE_URL",
			goose.DefaultTablename, tableSchema, currentSchema, searchPath)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("failed to find the schema of the version table: %w", err)
	}

	// Try once per second for five minutes.
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockID(postgresLockID), lock.WithLockTimeout(1, 300))
	if err != nil {
		return nil, fmt.Errorf("failed to create the migration lock: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, m.db, os.DirFS(m.migrationsPath),
		goose.WithSessionLocker(locker), goose.WithVerbose(true))
	if err != nil {
		return nil, fmt.Errorf("failed to read the migrations in %s: %w", m.migrationsPath, err)
	}
	return provider, nil
}

// Status returns the current migration version.
// Returns 0 if no migrations have been applied.
func (m *MigrationRunner) Status() (int64, error) {
	if m.db == nil {
		return 0, fmt.Errorf("database connection is nil")
	}
	if m.migrationsPath == "" {
		return 0, fmt.Errorf("migrations path is empty")
	}

	// Detect database driver and set goose dialect
	driverName, err := m.detectDriver()
	if err != nil {
		return 0, fmt.Errorf("failed to detect database driver: %w", err)
	}

	if err := goose.SetDialect(driverName); err != nil {
		return 0, fmt.Errorf("failed to set goose dialect: %w", err)
	}

	// Get current version
	version, err := goose.GetDBVersion(m.db)
	if err != nil {
		return 0, fmt.Errorf("failed to get migration version: %w", err)
	}

	return version, nil
}

// Version is an alias for Status(). Returns the current migration version.
func (m *MigrationRunner) Version() (int64, error) {
	return m.Status()
}

// detectDriver detects the database driver from the connection.
// Returns the goose dialect name: "sqlite3", "postgres", or "mysql".
func (m *MigrationRunner) detectDriver() (string, error) {
	if m.db == nil {
		return "", fmt.Errorf("database connection is nil")
	}

	// Get driver name from connection
	driverName := m.db.Driver()
	if driverName == nil {
		return "", fmt.Errorf("driver is nil")
	}

	driverType := fmt.Sprintf("%T", driverName)

	// Detect SQLite
	if driverType == "*sqlite3.SQLiteDriver" || driverType == "*sqlite3.SQLiteConn" {
		return "sqlite3", nil
	}

	// Detect PostgreSQL (common drivers: lib/pq, pgx, pgx/stdlib)
	// pgx/stdlib registers as *stdlib.Driver when using sql.Open("pgx", ...)
	if driverType == "*pq.driver" || driverType == "*pgx.Conn" || driverType == "*pgxpool.Pool" ||
		driverType == "*stdlib.Driver" {
		return "postgres", nil
	}

	// Detect MySQL (common driver: go-sql-driver/mysql)
	if driverType == "*mysql.MySQLDriver" {
		return "mysql", nil
	}

	// Try to detect via database-specific queries
	// First, try PostgreSQL-specific query
	var version string
	pgErr := m.db.QueryRow("SELECT version()").Scan(&version)
	if pgErr == nil && strings.HasPrefix(version, "PostgreSQL") {
		// version() is PostgreSQL-specific and returns something like "PostgreSQL 15.x ..."
		return "postgres", nil
	}

	// Try MySQL-specific query
	var mysqlVersion string
	mysqlErr := m.db.QueryRow("SELECT VERSION()").Scan(&mysqlVersion)
	if mysqlErr == nil && (strings.Contains(mysqlVersion, "MySQL") || strings.Contains(mysqlVersion, "MariaDB")) {
		// MySQL and MariaDB return version strings containing "MySQL" or "MariaDB"
		return "mysql", nil
	}

	// Try SQLite-specific pragma
	var journalMode string
	pragmaErr := m.db.QueryRow("PRAGMA journal_mode").Scan(&journalMode)
	if pragmaErr == nil {
		return "sqlite3", nil
	}

	// Default to sqlite3 for backward compatibility
	return "sqlite3", nil
}

// acquireMigrationLock acquires a lock to prevent concurrent migrations on SQLite and MySQL.
// Returns a release function that must be called to release the lock.
func (m *MigrationRunner) acquireMigrationLock() (func(), error) {
	driverName, err := m.detectDriver()
	if err != nil {
		return nil, fmt.Errorf("failed to detect driver for locking: %w", err)
	}

	switch driverName {
	case "sqlite3":
		return m.acquireSQLiteLock()
	case "mysql":
		return m.acquireMySQLLock()
	default:
		return m.acquireSQLiteLock() // Default to SQLite lock for backward compatibility
	}
}

// acquireSQLiteLock acquires a lock using a SQLite lock table.
// This prevents concurrent migrations when multiple instances start simultaneously.
func (m *MigrationRunner) acquireSQLiteLock() (func(), error) {
	// Create lock table if it doesn't exist
	_, err := m.db.Exec(`
		CREATE TABLE IF NOT EXISTS migration_lock (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			locked BOOLEAN NOT NULL DEFAULT 0,
			locked_at DATETIME,
			locked_by TEXT,
			process_id INTEGER
		)
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to create lock table: %w", err)
	}

	// Initialize lock row if it doesn't exist
	_, _ = m.db.Exec(`INSERT OR IGNORE INTO migration_lock (id, locked) VALUES (1, 0)`)

	// Try to acquire lock with retries
	maxRetries := 10
	retryDelay := 100 * time.Millisecond
	processID := os.Getpid()

	for i := 0; i < maxRetries; i++ {
		// Use a transaction to atomically check and acquire lock
		tx, err := m.db.Begin()
		if err != nil {
			return nil, fmt.Errorf("failed to begin transaction: %w", err)
		}

		var locked bool
		err = tx.QueryRow(`SELECT locked FROM migration_lock WHERE id = 1`).Scan(&locked)
		if err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("failed to read lock status: %w", err)
		}

		if locked {
			_ = tx.Rollback()
			if i < maxRetries-1 {
				time.Sleep(retryDelay)
				continue
			}
			return nil, fmt.Errorf("migration lock is already held by another process (retried %d times)", maxRetries)
		}

		// Acquire lock
		result, err := tx.Exec(`
			UPDATE migration_lock 
			SET locked = 1, locked_at = CURRENT_TIMESTAMP, locked_by = ?, process_id = ?
			WHERE id = 1 AND locked = 0
		`, fmt.Sprintf("pid-%d", processID), processID)
		if err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("failed to acquire lock: %w", err)
		}

		// Verify that the update actually affected a row (lock was acquired)
		rowsAffected, err := result.RowsAffected()
		if err != nil || rowsAffected == 0 {
			_ = tx.Rollback()
			if i < maxRetries-1 {
				time.Sleep(retryDelay)
				continue
			}
			return nil, fmt.Errorf("failed to acquire lock: another process may have acquired it")
		}

		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("failed to commit lock acquisition: %w", err)
		}

		// Verify lock was acquired
		var isLocked bool
		err = m.db.QueryRow(`SELECT locked FROM migration_lock WHERE id = 1`).Scan(&isLocked)
		if err != nil || !isLocked {
			if i < maxRetries-1 {
				time.Sleep(retryDelay)
				continue
			}
			return nil, fmt.Errorf("failed to verify lock acquisition")
		}

		// Return release function
		release := func() {
			_, _ = m.db.Exec(`UPDATE migration_lock SET locked = 0 WHERE id = 1`)
		}

		return release, nil
	}

	return nil, fmt.Errorf("failed to acquire migration lock after %d retries", maxRetries)
}

// NOTE: acquireMySQLLock is defined in mysql_lock.go (with mysql build tag)
// and mysql_lock_stub.go (without mysql build tag).
