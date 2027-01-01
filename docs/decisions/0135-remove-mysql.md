# Remove MySQL

## Status

Accepted, 2027-01-01 ([issue 135](https://github.com/mfittko/gway/issues/135), [PR 148](https://github.com/mfittko/gway/pull/148))

## Context

The project supported SQLite, PostgreSQL and MySQL. MySQL needed own migrations, an own lock, own tests, an own CI job and own chart templates. It gave no function that PostgreSQL does not have.

Some faults existed only on MySQL. It refused the audit events of denied requests, and a migration that was killed blocked the next start.

The store functions were faster on PostgreSQL 15 than on MySQL 8.4.5 in a local measurement. Reading a token took 43 to 46 microseconds on PostgreSQL and 54 to 114 on MySQL. Counting a request took 73 to 80 and 224 to 302. [Issue 135](https://github.com/mfittko/gway/issues/135) has the full table and the setup.

The operator `mfittko` decided the removal and the rule for later migrations on 2027-01-01.

## Decision

v0.6.0 is the last version with MySQL. Newer versions support PostgreSQL for production and SQLite for development and small installations.

A server with `DB_DRIVER=mysql` refuses to start, and the Helm chart refuses MySQL values. Both name PostgreSQL and v0.6.0.

Each PR that adds, changes or deletes a file in `internal/database/migrations/sql` needs a decision record. The list `decisions.triggerPaths` in `.devloops` lets the merge gate check this.

Rejected alternatives:

- Keep MySQL. Each storage change then needs a second migration and a second test run.
- Keep MySQL without tests. Faults in stored keys, tokens and audit events would reach operators without a warning.

## Consequences

- An operator with MySQL moves the data to PostgreSQL with v0.6.0, see [Move From MySQL to PostgreSQL](../database/mysql-to-postgresql.md), or stays on v0.6.0 without later fixes.
- The project has no tool for the move. The guide uses the programs `mysql` and `psql`.
- A storage change needs one migration for PostgreSQL and the change of `scripts/schema.sql` for SQLite.
- A contributor adds or updates a record with each migration. Without it, the PR does not pass the merge gate.
- Rollback: supersede this record and restore the removed files from the tag v0.6.0. Migrations that were added since then need a MySQL version.
