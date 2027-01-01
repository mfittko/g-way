# Encryption at Rest

This document describes the encryption-at-rest security features for protecting sensitive data in the LLM Proxy database.

## Overview

The LLM Proxy encrypts sensitive data when the `ENCRYPTION_KEY` environment variable is set:

- **Bearer tokens**: Hashed with SHA-256 for fast lookups (irreversible)
- **API keys**: Encrypted with AES-256-GCM (reversible for upstream calls)

This protects credentials even if the database is compromised.

### Tokens From Earlier Versions

A token holds 128 random bits. Nobody can find it from its hash.

Earlier versions created tokens with the creation time and only 62 random bits. An attacker can find such a token from its hash with a large amount of GPU time. The token must still be valid. The attacker finds the hash in a copy of the database or in an answer of the Management API, for example `GET /manage/tokens`. With the log or the events of the proxy as well, a few minutes on one GPU are enough.

The log of an earlier version alone can also be enough. If a count failed during a database failure, its entry with `failed to increment` contains a part of the hash. Its entry `token created` contains a part of the token.

These tokens continue to work after the update to the version whose changelog names issue 48. If nobody else could read your database, its backups, the token lists and the logs, let them expire.

If somebody else could read one of them, replace the tokens that were created before the update. Create new tokens, give them to the clients, and [revoke the old tokens](../guides/token-management.md#revoking-tokens). An installed app that uses `/enroll` must enroll again.

## Configuration

### Generating an Encryption Key

```bash
# Generate a secure 32-byte key
openssl rand -base64 32
```

### Setting the Key

Add to your `.env` file or environment:

```bash
ENCRYPTION_KEY=<your-base64-encoded-key>
```

⚠️ **Important**: Store this key securely! Without it, you cannot decrypt API keys, and the server rejects hashed tokens. If the key is lost, see [Recovery](#recovery-when-provider-keys-do-not-decrypt).

### Fail-Fast Enforcement

At each start, the server compares `ENCRYPTION_KEY` with the stored data. It exits before it listens in these cases:

- `ENCRYPTION_KEY` is not set, and the database holds an encrypted provider key or a hashed token. The error gives both counts. See [All Provider Keys Fail](#all-provider-keys-fail).
- `ENCRYPTION_KEY` is set, and none of the encrypted provider keys decrypts with it. The error gives the count and the project IDs. See [All Provider Keys Fail](#all-provider-keys-fail).
- The server cannot read the stored data for this check.

If only some encrypted provider keys do not decrypt, the server starts. It logs an error at each start with the failing count, the total and the project IDs. See [Some Provider Keys Fail](#some-provider-keys-fail).

If the database holds no encrypted provider key, the server cannot detect a wrong key, because token hashes do not depend on the key.

In daemon mode, the parent process still reports a start. The reason for a refusal is in the log file.

If `ENCRYPTION_KEY` is not set and the database holds no encrypted or hashed value, the server starts, logs a warning and stores sensitive data in plaintext. For production deployments, you can force a hard failure instead:

```bash
REQUIRE_ENCRYPTION_KEY=true
```

When `REQUIRE_ENCRYPTION_KEY=true` and `ENCRYPTION_KEY` is missing, the server exits on startup.

## Migration

### Encrypting Existing Data

If the database holds plaintext data, follow this order:

1. Save the key. Generate it with `openssl rand -base64 32`, store a copy in a safe place, and set it as `ENCRYPTION_KEY` in the environment or in the `.env` file. If you already use a key, use the same key.
2. Stop the server.
3. [Make a backup](#backup-before-the-migration).
4. Run `gway migrate encrypt`.
5. Start the server with this key only after the command reports success.
6. Replace the provider keys that were stored in plaintext. Older backups and logs can still contain them.
7. Delete the backup when the migration works and the provider keys are replaced.

The command opens the database that `DB_DRIVER`, `DATABASE_URL` and `DATABASE_PATH` select, also when these variables are only in the `.env` file. It prints the driver, and for SQLite the path. `--db` selects another SQLite file. The command never creates a SQLite file.

If the command fails or stops, correct the cause and run it again with the same key. A new run skips converted data and completes the migration. A crash can leave encrypted provider keys next to plaintext tokens. A server with the key rejects these tokens until `migrate encrypt` runs again. For this reason, start the server only after the command reports success.

On SQLite, the command also removes the former plaintext values from the database file and the `-wal` file. This step temporarily needs free disk space of up to twice the size of the database file. It also cleans a file that an older version migrated. On PostgreSQL and MySQL, old row versions, logs and backups can still contain the former values. Replacing the provider keys covers them.

### Backup Before the Migration

Stop the server first. Then use the command for your database:

```bash
# SQLite
sqlite3 "file:<path-to-database>?mode=rw" ".backup backup.db"

# PostgreSQL
pg_dump -h <host> -U <user> -d <database> -f backup.sql

# MySQL
mysqldump -h <host> -u <user> -p --result-file=backup.sql <database>
```

For SQLite, the path is the `DATABASE_PATH` of the server, by default `data/llm-proxy.db`. Continue only if the command reports no error. A wrong path gives an error and can leave an empty `backup.db`.

The Docker image has no `sqlite3` program. Without it, copy the `.db`, `-wal` and `-shm` files together. A copy of the `.db` file alone can be empty.

The backup contains the secrets in plaintext. Store it safely, and delete it when the migration works and the provider keys are replaced.

### Checking Encryption Status

```bash
gway migrate encrypt-status
```

## Recovery When Provider Keys Do Not Decrypt

`migrate encrypt` changes no row if one or more encrypted provider keys do not decrypt with `ENCRYPTION_KEY`. The error gives the failing count, the total and the project IDs. The server makes a [similar check at each start](#fail-fast-enforcement).

### All Provider Keys Fail

The configured key is probably wrong or missing. Restore the correct `ENCRYPTION_KEY` and change no data.

If the correct key is lost and has no copy, make a backup and set a new `ENCRYPTION_KEY`. Then treat all projects in the error as in the next section. The error without a key gives no project IDs. With the new key, `migrate encrypt` gives them. A new key is necessary also when no encrypted provider key is left, because the server refuses to start without a key when hashed tokens exist. Existing tokens continue to work, because their hashes do not depend on the key.

### Some Provider Keys Fail

The database holds rows of more than one key.

1. Use the key that fits most rows.
2. Stop the server and [make a backup](#backup-before-the-migration).
3. Set `api_key` to an empty string, only for the project IDs in the error:

   ```sql
   UPDATE projects SET api_key = '' WHERE id = '<project-id>';
   ```

4. Run `gway migrate encrypt` again. Start the server after the command reports success.
5. Set a new provider key for each of these projects:

   ```bash
   curl -X PATCH http://localhost:8080/manage/projects/<project-id> \
     -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"api_key": "<new-provider-key>"}'
   ```
