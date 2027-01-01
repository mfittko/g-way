---
title: Migration Concurrency
parent: Database
nav_order: 3
---

# Migration Concurrency in Distributed Systems

## Current Situation

The llm-proxy runs migrations automatically during server startup via `database.New()`. In distributed systems with multiple server instances, this can lead to concurrency issues.

## The Problem

When multiple server instances start simultaneously:

1. Each instance calls `database.New()` during initialization
2. Each instance applies the pending migrations
3. Multiple processes may attempt to apply the same migration concurrently
4. This can lead to:
   - Race conditions on the `goose_db_version` table
   - Duplicate migration attempts
   - Database locking conflicts
   - Potential data corruption (though unlikely with idempotent migrations)

## How Goose Handles Concurrency

Each database has its own mechanism:

### SQLite
- **File-level locking**: SQLite uses file locks to serialize writes
- **WAL mode**: Allows concurrent readers, but writes are serialized
- **Implicit protection**: The `goose_db_version` table updates are serialized by SQLite's locking
- **Risk level**: **Low** - SQLite's locking prevents most issues, but there's still a small window for race conditions

### PostgreSQL

An advisory lock with the ID 3141592653 protects the whole migration. The session lock of goose takes the lock, runs the migrations and releases the lock on one connection.

- An instance without a pending migration needs no lock and starts at once.
- An instance with a pending migration tries once per second for five minutes to get the lock. Then it reads the version table again, so a migration never runs twice. After five minutes, it stops with an error.
- `gway migrate down` always needs the lock and waits in the same way.
- If an instance crashes, or gets SIGTERM or Ctrl+C before its start is complete, PostgreSQL first runs the interrupted statement to its end and then releases the lock. The next instance waits for this and applies the migration. No manual step is necessary.
- If a host disappears without closing its connection, PostgreSQL keeps the lock until it notices the loss. [PostgreSQL Troubleshooting](postgresql-troubleshooting.md#failed-to-acquire-lock) gives the recovery.
- The lock belongs to a database session. Use a direct connection or a pooler in session mode. The lock does not work with transaction pooling, for example in PgBouncer.

With the default probes of the Helm chart, Kubernetes restarts a container if the wait and the migration take more than 10 minutes. See [the startup probe](postgresql-troubleshooting.md#the-startup-probe-restarts-the-container).

## Current Implementation Behavior

```go
// internal/database/database.go
func New(config Config) (*DB, error) {
    // ... connection setup ...
    
    // Run database migrations
    if err := runMigrations(db); err != nil {
        // Migration fails, database connection is closed
        return nil, fmt.Errorf("failed to run migrations: %w", err)
    }
    
    return &DB{db: db}, nil
}
```

**What can happen with concurrent starts without a lock:**
1. Instance A opens database connection
2. Instance B opens database connection (SQLite allows this in WAL mode)
3. Instance A reads `goose_db_version` → version 1
4. Instance B reads `goose_db_version` → version 1 (before A commits)
5. Instance A applies migration 2, updates version to 2
6. Instance B tries to apply migration 2 → **May fail or succeed depending on timing**

## Mitigation Strategies

### 1. **Idempotent Migrations (Current Best Practice)**

All migrations use `IF NOT EXISTS` / `IF EXISTS` clauses:

```sql
-- +goose Up
CREATE TABLE IF NOT EXISTS projects (...);
CREATE INDEX IF NOT EXISTS idx_projects_name ON projects(name);
```

**Pros:**
- Safe to run multiple times
- Works with current implementation
- No code changes needed

**Cons:**
- Doesn't prevent race conditions, just makes them harmless
- Still causes unnecessary work and potential locking contention

### 2. **Migration Lock (Implemented)**

The migration runner in `internal/database/migrations/runner.go` takes a lock:

- SQLite: a row in the table `migration_lock`
- PostgreSQL: the advisory lock described [above](#postgresql)

### 3. **Leader Election (For Kubernetes/Orchestrated Deployments)**

Use Kubernetes init containers or leader election:

```yaml
# Kubernetes example
initContainers:
  - name: migrate
    image: llm-proxy:latest
    command: ["gway", "migrate", "up"]
```

**Pros:**
- Migrations run once before any instances start
- Clean separation of concerns
- No code changes needed

**Cons:**
- Requires orchestration platform
- Additional deployment complexity

### 4. **External Migration Runner**

Run migrations separately from application startup:

```bash
# Deployment script
gway migrate up --db /path/to/db
# Then start all server instances
```

**Pros:**
- Simple and explicit
- No concurrency issues
- Clear migration step in deployment

**Cons:**
- Requires deployment process changes
- Manual step (can be automated)

## Recommended Approach

### SQLite

The implementation is **mostly safe** because:
1. Migrations are idempotent (`IF NOT EXISTS`)
2. SQLite file locking serializes writes
3. Goose tracks versions in a table (prevents duplicate application)

### PostgreSQL

Instances can start together after an update. If a migration can take longer than the startup probe allows, run `gway migrate up` with the new version before the update.

## Best Practices for Production

1. **Run migrations before starting instances** (init containers, deployment scripts)
2. **Use idempotent migrations** (already implemented)
3. **Monitor migration status** (`gway migrate status`)
4. **Test concurrent startup scenarios** in staging

## Testing Concurrent Migrations

To test concurrent migration behavior:

```bash
# Terminal 1
gway server --db test.db

# Terminal 2 (start immediately after)
gway server --db test.db

# Both should start successfully, migrations should only run once
```

## Related Documentation

- [Migration Guide](migrations.md) - General migration workflow
- [CLI Reference](../guides/cli-reference.md) - Migration commands
- [Epic #109](https://github.com/mfittko/gway/blob/main/docs/issues/done/epic-109-database-migration-system.md) - Migration system epic

