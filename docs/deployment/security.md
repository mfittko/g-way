---
title: Security Best Practices
parent: Deployment
nav_order: 3
---

# Security Best Practices

This document outlines security best practices for deploying, configuring, and using the LLM Proxy.

## Secrets Management

### API Keys

- **Never hardcode** API keys or sensitive credentials in source code
- Store API keys in environment variables or secure secrets management systems
- Rotate API keys periodically (recommended: every 30-90 days)
- Use different API keys for development, testing, and production environments
- Consider implementing API key encryption at rest in the database

### Environment Variables

- Store sensitive configuration in `.env` files for local development
- **Never commit** `.env` files to version control
- Use secrets management services in production (AWS Secrets Manager, HashiCorp Vault, etc.)
- Restrict environment variable access to only the necessary processes
- Implement validation for required environment variables before application startup

## Token Security

### Management Token

- Use a cryptographically secure random generator for the management token
  ```bash
  # Generate a secure random token
  openssl rand -base64 32
  ```
- Rotate the management token periodically
- Store the management token securely and limit access to authorized personnel
- Consider IP restrictions for management API access

### Access Tokens

- Implement appropriate lifetimes for access tokens (recommended: 30 days or less)
- Enforce token expiration and provide secure refresh mechanisms
- Store token hashes rather than the tokens themselves when possible
- Implement rate limiting per token to prevent abuse
- Enable token revocation and maintain a blocklist for revoked tokens
- Track token usage and implement anomaly detection

## Container Security

### Non-Root Container Execution

The Dockerfile is configured to run as a non-root user:
- Application runs as `appuser` with restricted permissions
- File permissions are set to minimal required access
- Volumes are owned by the non-root user

### Container Hardening

- Use the latest base images and keep them updated
- Remove unnecessary packages and utilities from the container
- Set appropriate file permissions (principle of least privilege)
- Enable security scanning in CI/CD pipelines
- Use security-focused linters for Dockerfiles
- Implement container runtime security (seccomp, AppArmor, SELinux)

### Docker Recommendations

- Run containers with read-only filesystem where possible
- Limit container resources (CPU, memory)
- Use user namespaces to further isolate container processes
- Implement container-level network policies
- Scan images for vulnerabilities before deployment

### Docker Compose

These rules apply to the `docker-compose.yml` of the repository.

Redis, PostgreSQL and MySQL listen only on `127.0.0.1` of the host, because Redis holds prompts and has no password, and the databases have a public default password. The proxy and the admin service listen on all interfaces. Use Docker 28 or newer. Older versions do not fully protect ports on `127.0.0.1` from computers in the same network segment.

The containers run as UID 100. If `.env` has mode 0600 and another owner, they cannot read it, and the server logs a warning and continues. Compose passes `MANAGEMENT_TOKEN`, `ENCRYPTION_KEY`, `REQUIRE_ENCRYPTION_KEY` and `OBSERVABILITY_ENABLED` to the proxy, so these settings also apply in this case. For any other setting that `docker-compose.yml` does not pass, for example `ENROLLMENT_KEY`, add the name without a value to `docker-compose.override.yml`:

```yaml
services:
  llm-proxy:
    environment:
      ENROLLMENT_KEY:
```

An exported variable of the shell wins over `.env`. An empty `ENCRYPTION_KEY` in the shell turns the encryption off, and another value is a wrong key. Run `unset ENCRYPTION_KEY REQUIRE_ENCRYPTION_KEY OBSERVABILITY_ENABLED` before the compose commands if the values are in `.env`.

#### Connect From Another Computer

Use a tunnel, for example `ssh -L 5432:127.0.0.1:5432 <host>`. If a direct connection to a database is necessary:

1. Set own passwords, for example from `openssl rand -hex 32`: `POSTGRES_PASSWORD` for PostgreSQL, `MYSQL_PASSWORD` and `MYSQL_ROOT_PASSWORD` for MySQL. Compose puts the password of the user `llmproxy` into `DATABASE_URL` without escaping, so a base64 value can break the URL. An existing volume keeps the old passwords. Change them there with `ALTER USER` for `llmproxy` and, with MySQL, for each `root` account (`'root'@'localhost'` and `'root'@'%'`).
2. Replace the port in `docker-compose.override.yml`. This needs Compose 2.24.4 or newer:

   ```yaml
   services:
     postgres:
       ports: !override
         - "5432:5432"
   ```

#### Update an Existing Compose Stack

This order applies to an update from v0.4.0 or older. `ENCRYPTION_KEY` now also reaches a proxy that could not read `.env`, or that had the key only in the shell. The key is new for the proxy if its log contains `ENCRYPTION_KEY not set`. The proxy then refuses tokens that are stored as plaintext until step 4 is done. If `REQUIRE_ENCRYPTION_KEY` is `true` and no key is set, the proxy does not start. Set `ENCRYPTION_KEY` and do steps 3 and 4.

Steps 4 and 5 can create the Redis container again. Its waiting events can then be lost, so step 2 waits until they are delivered.

> **v0.6.0 is the last version with MySQL.** For an existing installation, see [Move From MySQL to PostgreSQL](../database/mysql-to-postgresql.md).

First build the new image with `docker compose build llm-proxy`, because compose reuses an existing `llm-proxy:latest`. The MySQL stack also starts `llm-proxy` with PostgreSQL, and both proxies use this image. For the MySQL stack, build it with both drivers: `docker compose build --build-arg MYSQL_SUPPORT=true llm-proxy`.

1. Run `docker compose stop llm-proxy`. For the MySQL stack, run `docker compose --profile mysql stop llm-proxy llm-proxy-mysql`.
2. Run `docker compose exec redis redis-cli XINFO GROUPS llm-proxy-events` until `pending` and `lag` are 0 for each dispatcher in use. Without `HELICONE_API_KEY`, the group `llm-proxy-dispatchers-helicone` never gets to 0. Ignore it.
3. Only if the encryption key is new for the proxy, save the key in a safe place. Then [make a backup](../security/encryption.md#backup-before-the-migration). For the MySQL stack, back up PostgreSQL and MySQL into two different files.
4. Only in this case, run `docker compose run --rm llm-proxy migrate encrypt`. For the MySQL stack, also run `docker compose --profile mysql run --rm llm-proxy-mysql migrate encrypt`. Continue only if each command reports success.
5. Run `docker compose up -d`. For the MySQL stack, add `--profile mysql` after `docker compose`.

If the key was new, also do steps 6 and 7 of [Encrypting Existing Data](../security/encryption.md#encrypting-existing-data).

## Network Security

### TLS Configuration

- Always enable HTTPS in production with proper TLS certificates
- Use TLS 1.2 or higher (TLS 1.3 preferred)
- Configure secure cipher suites
- Implement HTTP Strict Transport Security (HSTS)
- Consider using Let's Encrypt for certificate automation

### Redis

Redis holds prompts and events. If Redis is outside your own network, set a password with `REDIS_PASSWORD` and turn on TLS with `REDIS_TLS=true`. For a running Helm installation, follow [Protect Redis](helm.md#protect-redis).

### API Security

- Implement strict CORS policies (avoid wildcard `*` origins in production)
- Use rate limiting to prevent abuse
- Validate and sanitize all inputs
- Return appropriate error codes without leaking sensitive information
- Implement request timeout to prevent DoS attacks

The proxy removes these headers of the client before it sends a request to the provider. There is no setting for this.

- Trace context: `traceparent`, `tracestate` and `baggage`. The `baggage` header can hold user data.
- Client address and forwarding data: `X-Forwarded-For`, `X-Forwarded-Host`, `X-Forwarded-Proto`, `X-Forwarded`, `Forwarded`, `X-Real-IP`, `X-Client-IP`, `X-Cluster-Client-IP`, `True-Client-IP`, `X-Original-Forwarded-For`, `X-Envoy-External-Address`, `Fastly-Client-IP`, `CF-Connecting-IP`, `CF-Connecting-IPv6` and `CF-IPCountry`
- Billing: `OpenAI-Organization` and `OpenAI-Project`, see [Billing Headers](#billing-headers)
- Proxy token: `Authorization`. The proxy sets the provider key in its place.
- Cache key: `X-Body-Hash`. Only the proxy sets this header.
- Compression: `Accept-Encoding`, only for [four paths](../architecture/architecture.md#key-design-principles)
- Connection: headers that apply to one connection, such as `Connection` and `Keep-Alive`. The provider still receives `TE: trailers`, and the `Connection` and `Upgrade` headers of a protocol upgrade.

The proxy replaces the client values of `X-Request-ID`, `X-Proxy`, `X-Proxy-Version`, `X-Proxy-ID` and `X-UPSTREAM-REQUEST-START` with its own values.

The proxy does not add the address of the client. If your load balancer writes the address into a header that is not in this list, remove that header at the load balancer.

If `base_url` is the address of your own gateway, this gateway can use other values:

| Removed header | Use this instead |
|---|---|
| `X-Forwarded-For` and the other address headers | `X-Proxy-ID`, the ID of the project, for example for a limit per project |
| `X-Forwarded-Proto` | A `base_url` with `https://`, or set the value in the gateway |
| `X-Forwarded-Host` | The `Host` header. It contains the host of `base_url`. |

The proxy removes query parameters that contain `;` or an invalid `%` sequence, and it then sorts the others. Write `;` as `%3B`, and a single `%` as `%25`.

#### Billing Headers

The provider key of the project alone selects the OpenAI organization and project that pay. A client cannot change this with `OpenAI-Organization` or `OpenAI-Project`.

If your clients sent these headers on purpose, store a key of the intended OpenAI project as the provider key before you update the proxy. Otherwise OpenAI uses the default of the key, and the cost can move without an error. For several OpenAI projects, create one proxy project for each of them.

## Logging and Monitoring

### Secure Logging

- Implement structured logging for better analysis
- Set appropriate log levels (avoid DEBUG in production)
- Secure log storage and transmission
- Implement log rotation and retention policies

These lists apply to the logs of the server, the admin UI and the dispatcher at every log level.

The logs contain:

- The method, the path, the status, the duration and the request ID of requests, the client IP address, and the user agent of management requests
- The path of requests to `/v1/`, which can contain the ID of a file or an answer
- The query string of requests to the admin UI, for example the search text of the audit page
- Project names, project IDs and token IDs
- At the level `debug`, proxy tokens in masked form if the buffer for the usage counts or the cache hit counts is full
- The run ID and the status of a failed delivery to Helicone
- File paths and addresses from the configuration, for example the base URL of the provider and the endpoint of the dispatcher. Do not put a key into these addresses.

The logs never contain:

- A provider key or the API key of the dispatcher
- The management token, or a part of it
- The value of the headers `Authorization`, `X-Api-Key` and `Cookie`, or of a header that the proxy does not know
- The query string of requests to `/v1/`
- The lines of a `.env` file that cannot be loaded
- Prompts, answers, and the error text that Helicone returns

Three cases are limits of these lists. In the first two cases, the client puts the secret into the URL itself:

- The path of management requests is in the log. Use the token ID in `/manage/tokens/{id}`. A client that sends the token in its place writes the token to the log. This also applies to a client without a valid management token, because the log entry comes before the check.
- The URL of a cache purge is in the log with its query string. Do not send a URL that contains a key.
- An error of the PostgreSQL driver can show a part of the password in `DATABASE_URL`. If the password contains an `@`, write it as `%40`. Otherwise, the part after the `@` can appear in the error as a host name.

The event file of the dispatcher and of `--file-event-log` (in-memory bus only) contains prompts and answers. Protect it like the database.

#### File Modes

This rule applies to the application log, the audit log, the event files, and the SQLite file with `-wal` and `-shm`:

- A new file gets mode 0600. Only the owner can read it.
- At each start, gway removes the rights of other users from an existing file. 0644 becomes 0640, and 0664 and 0666 become 0660. The content and the rights of the owner and the group stay.
- If the mode cannot be changed, gway logs a warning with the path and continues. With `gway server -d`, the warnings for the application log, the audit log and the SQLite files are not shown, so check the modes of these files with `ls -l` after the start.
- A device or a pipe keeps its mode. If `LOG_FILE` is `/dev/stdout` and the shell redirects the output to a file, the rule applies to that file.

The members of the group of an existing file can still read it. On some systems, all local users share one group, for example `staff` on macOS. Run `chmod 600 <file>` there. The rule does not change directories, backups and rotated logs.

**Who reads the files today**

| Setup | Files | Who loses access |
|---|---|---|
| Binary on a host | `LOG_FILE`, `AUDIT_LOG_FILE`, the event file, the SQLite files | A log collector, backup job or administrator with another user ID. Members of the group keep the access to existing files and lose it for new files. The user root keeps all access. |
| Docker image | `/app/data` and `/app/logs` with mode 0750, UID 100 | Nobody for named volumes. Other users had no access to the directories before. |
| `docker-compose.yml` | `./tmp/llm-proxy-data/audit.log` and `./tmp/llm-proxy-logs/events.jsonl` on the host | On a Linux host, the user who runs compose can no longer read these files directly. Use `docker compose exec llm-proxy cat /app/data/audit.log` and `docker compose exec logger cat /app/logs/events.jsonl`. The containers share UID 100 and keep the access. |
| Helm chart, proxy | `/app/data` with `audit.log` and the SQLite files | Nobody in the pods of the chart, which all use UID 100. The default volume is an `emptyDir`, so each new pod creates new files with mode 0600. An added container that reads them must run with user ID 100. |
| Helm chart, dispatcher | `/app/data/events.jsonl` on the persistent volume | Nobody in the pods of the chart. An added container with another user ID and the same `fsGroup` keeps the access to existing files and loses it for new files. |

To keep a reader, add its user to a group and run these commands once for each file. A restart keeps this mode.

```bash
chgrp <group> <file>
chmod 640 <file>
```

The reader also needs access to the directory, for example with mode 750 and the same group.

For the database, run the commands also for `-wal` and `-shm` if these files exist. SQLite can delete these two files and create them again. They then get the mode of the database file, but their group can change. To keep the group, also run these commands for the directory of the database:

```bash
chgrp <group> <directory>
chmod 2750 <directory>
```

With log rotation, `copytruncate` keeps the file and its mode, and a `create` line has no effect. If you rotate without `copytruncate`, put the mode into the `create` line, for example `create 640 <owner> <group>`, and restart gway after the rotation, because it keeps the old file open.

### Audit Logging

The LLM Proxy provides comprehensive audit logging for security-sensitive operations, designed for compliance and security investigations.

#### Configuration

Audit logging is controlled by these environment variables:

- **`AUDIT_ENABLED`** (default: `true`): Enable/disable audit logging entirely
- **`AUDIT_LOG_FILE`** (default: `./data/audit.log`): Path to audit log file
- **`AUDIT_CREATE_DIR`** (default: `true`): Create parent directories if they don't exist
- **`AUDIT_STORE_IN_DB`** (default: `true`): Store audit events in database for analytics

#### Enabling and Disabling

```bash
# Enable audit logging (default)
AUDIT_ENABLED=true
AUDIT_LOG_FILE=./data/audit.log
AUDIT_STORE_IN_DB=true

# Disable audit logging
AUDIT_ENABLED=false

# File-only audit logging (no database storage)
AUDIT_ENABLED=true
AUDIT_LOG_FILE=./data/audit.log
AUDIT_STORE_IN_DB=false

# Database-only audit logging (no file)
AUDIT_ENABLED=true
AUDIT_LOG_FILE=""
AUDIT_STORE_IN_DB=true
```

An unset `AUDIT_LOG_FILE` has the default path. Only an empty value turns the file off. With an empty `AUDIT_LOG_FILE` and `AUDIT_STORE_IN_DB=false`, the audit has no target and the server does not start. To start it, set one of the two targets or `AUDIT_ENABLED=false`.

#### Client Address

The server and the admin UI read `X-Forwarded-For` only if the connection comes from a trusted proxy. By default, the loopback and private addresses are trusted: `127.0.0.0/8`, `::1`, `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16` and `fc00::/7`. The program reads the header from the right and uses the first address that is not a trusted proxy. If all addresses are trusted, it uses the left one. Without the header, it reads `X-Real-IP`. For each other connection, the client address is the address of the connection.

Each trusted proxy must append the address of its client to `X-Forwarded-For` or replace the header. A proxy that only sets `X-Real-IP` passes the `X-Forwarded-For` of the client on, and the client can then state any address.

`TRUSTED_PROXIES` replaces this list, for example `TRUSTED_PROXIES=10.0.0.5,10.1.0.0/16`. Give the server and the admin UI the same value. In the Helm chart, `env.TRUSTED_PROXIES` sets both.

| Setup | What to do |
|-------|------------|
| Ingress in the same Kubernetes cluster, and the admin UI of the Helm chart | Nothing in the gateway, if the pods have private addresses. Set `externalTrafficPolicy: Local` on the service of the ingress controller, see below. A cluster with other pod addresses, for example `100.64.0.0/10`, needs `TRUSTED_PROXIES` with the range of the pods. |
| Load balancer or CDN with public addresses in front | List its ranges and the ranges of the ingress and the admin UI. Otherwise the events contain the address of the load balancer. |
| Kubernetes service of the type `LoadBalancer` or `NodePort` without an ingress | Set `externalTrafficPolicy: Local`, see below. |
| Published port of a Docker container without a proxy | Docker can replace the client address with the address of its gateway, for example `172.17.0.1`. List only the admin UI. The events then contain the address of the gateway. For the real address, put a reverse proxy in front and list it too. |
| Admin UI that reaches the server through a public address | Use the internal address in `ADMIN_UI_API_BASE_URL`. Otherwise a proxy on the way can replace the address of the browser. |
| Clients in the private network, directly or through an ingress that appends to the header | List only the proxies and the admin UI, for example the range of the pods. |

The default has one limit: a client that reaches the program from a private address can state any address. Kubernetes and Docker can also give a client from the internet a private address, if they replace the source address with the one of a node or a gateway. In these setups, `client_ip` is no evidence until the table is applied. It never gives a right.

From a trusted proxy, the server also reads `X-Admin-Origin`, `X-Forwarded-User-Agent` and `X-Forwarded-Referer`, which the admin UI sends. An ingress forwards these headers of other clients too. The detail `origin` is therefore only a hint and gives no right. Remove the three headers at the ingress of the server if other clients use it.

#### Refused Management Tokens

The server writes the warning `management token refused` with `client_ip` and `request_id` to its log for each wrong management token, also for a failed login in the admin UI. There is no audit event and no limit for these attempts. Use a random token of 32 bytes, and limit the requests to `/manage/` and `/auth/login` at the load balancer.

#### Time Filters

`GET /manage/audit` accepts `start_time` and `end_time` as RFC 3339 times, for example `2026-01-31T12:00:00Z`. Both limits belong to the result. Encode the `+` of an offset as `%2B`. Any other value gets the status 400.

#### Request ID and Text Limits

The server gives each request outside `/v1` its own `request_id`, and the answer contains it in `X-Request-ID`. The `X-Request-ID` of the client is in the detail `client_request_id` of these requests. The filter `request_id` of `/manage/audit` finds the ID of the server: read it from the answer, or use the filter `search` with the ID of the client. For `/v1`, the proxy also creates the `request_id`, but its events do not contain the ID of the client. An event contains at most 191 bytes of the project ID and the request ID, and 1024 bytes of each text in the details. Longer texts are cut, and the character `�` replaces invalid bytes.

#### Privacy and Data Protection

**Token Obfuscation Guarantees:**
- Audit events mask the value of the field `token_id`, which holds the ID of a token
- Original tokens are never stored in audit logs in plaintext
- The mask depends only on the length of the value. Prefixes and settings have no effect
- Up to 4 characters: all characters become asterisks
- 5 to 12 characters: the first 2 characters stay, and the rest become asterisks
- More than 12 characters: the first 8 characters, `...` and the last 4 characters stay
- Example: `tok-1234567890abcdef` becomes `tok-1234...cdef`
- Example: `abcd1234efgh5678` becomes `abcd1234...5678`

**No-Secrets Policy:**
- API keys are never logged in audit events
- Request/response bodies containing sensitive data are not logged
- Only metadata (method, endpoint, status, duration) is captured
- Personal Identifiable Information (PII) is not logged

**Data Minimization:**
- Audit events contain only necessary information for security investigations
- Client IP addresses are logged
- User-Agent strings are logged for security analysis
- Request IDs enable correlation without exposing sensitive data

#### Retention Guidance

**File Backend Retention:**
- Implement log rotation using standard tools (logrotate, Docker volume rotation)
- Recommended retention: 90 days minimum for compliance, 1 year for enhanced security
- Give rotated logs and their backups mode 600 or 640. [File Modes](#file-modes) describes the mode of the current file
- Consider encryption at rest for sensitive environments

```bash
# Example logrotate configuration
./data/audit.log {
    daily
    rotate 90
    compress
    delaycompress
    missingok
    notifempty
    copytruncate
}
```

**Database Backend Retention:**
- Database storage enables structured queries and analytics
- Implement automated cleanup of old audit events
- Consider partitioning by date for large deployments
- Recommended indexes on timestamp, action, and project_id fields

```sql
-- Example cleanup query (run via scheduled job)
-- For databases that support LIMIT in DELETE (e.g., MySQL, SQLite):
DELETE FROM audit_events 
WHERE timestamp < datetime('now', '-90 days')
LIMIT 1000;

-- Repeat the cleanup job until no more rows match the condition.

-- For databases that do not support LIMIT in DELETE (e.g., PostgreSQL), consider using a CTE:
-- WITH del AS (
--   SELECT ctid FROM audit_events WHERE timestamp < NOW() - INTERVAL '90 days' LIMIT 1000
-- )
-- DELETE FROM audit_events WHERE ctid IN (SELECT ctid FROM del);

-- Recommended indexes
CREATE INDEX idx_audit_timestamp ON audit_events(timestamp);
CREATE INDEX idx_audit_action ON audit_events(action);
CREATE INDEX idx_audit_project ON audit_events(project_id);
```

#### Event Format

Audit events are stored in JSONL format (file backend) or structured database records:

```json
{
  "timestamp": "2023-12-01T10:00:00Z",
  "action": "token.create",
  "actor": "management",
  "project_id": "proj-123",
  "request_id": "req-456",
  "client_ip": "192.168.1.100",
  "result": "success",
  "details": {
    "http_method": "POST",
    "endpoint": "/manage/tokens",
    "duration_minutes": 60,
    "token_id": "tok-1234****cdef"
  }
}
```

#### Audited Events

The following operations generate audit events:

- **Token Operations**: create, revoke, delete, validate, access
- **Project Operations**: create, read, update, delete
- **Management API**: all administrative operations

#### Usage Examples

**Basic Audit Logger Setup**:
```go
// File-only audit logging
auditConfig := audit.LoggerConfig{
    FilePath:  "./data/audit.log",
    CreateDir: true,
}
auditLogger, err := audit.NewLogger(auditConfig)
if err != nil {
    log.Fatal(err)
}
defer auditLogger.Close()

// Log a token creation event
event := audit.NewEvent(audit.ActionTokenCreate, audit.ActorManagement, audit.ResultSuccess).
    WithProjectID("proj-123").
    WithRequestID("req-456").
    WithTokenID("tok-1234567890abcdef").
    WithDetail("duration_minutes", 60)

err = auditLogger.Log(event)
if err != nil {
    log.Printf("Failed to log audit event: %v", err)
}
```

**Dual Storage (File + Database)**:
```go
// Enable both file and database storage
auditConfig := audit.LoggerConfig{
    FilePath:       "./data/audit.log",
    CreateDir:      true,
    DatabaseStore:  db,
    EnableDatabase: true,
}
auditLogger, err := audit.NewLogger(auditConfig)
```

**Audit Event Correlation**:
```go
// Create audit event with request context
func (s *Server) auditTokenAccess(r *http.Request, tokenID, projectID string, result audit.ResultType) {
    requestID, _ := logging.GetRequestID(r.Context())
    clientIP := utils.ClientIP(r)
    
    event := audit.NewEvent(audit.ActionTokenAccess, audit.ActorClient, result).
        WithRequestID(requestID).
        WithProjectID(projectID).
        WithTokenID(tokenID).
        WithClientIP(clientIP).
        WithHTTPMethod(r.Method).
        WithEndpoint(r.URL.Path)
    
    _ = s.auditLogger.Log(event)
}
```

**Query Audit Events**:
```bash
# Search audit log file for token events
grep "token\." /data/audit.log | jq '.timestamp, .action, .result'

# Extract events for specific project
grep '"project_id":"proj-123"' /data/audit.log
```

### Security Monitoring

- Monitor for unusual access patterns
- Set up alerts for potential security incidents
- Regularly review audit logs for security investigations
- Consider implementing a Web Application Firewall (WAF)
- Use audit logs for compliance reporting and forensic analysis

## Database Security

### SQLite Security

- **File Permissions**: gway creates the database file with mode 0600 and removes the rights of other users from an existing file. [File Modes](#file-modes) has the rule, its limit for group members, and the commands that keep a reader
- **Directory Permissions**: Secure the data directory
  ```bash
  chmod 700 ./data
  ```
- **Encryption**: Consider SQLite encryption extensions for sensitive deployments
- **Backup Security**: Encrypt database backups and secure backup storage

### PostgreSQL Security

- **Connection Security**: Always use SSL in production
  ```bash
  DATABASE_URL=postgres://user:pass@host:5432/db?sslmode=require
  ```
- **Authentication**: Use strong passwords and consider certificate-based authentication
- **Network Security**: Limit PostgreSQL port access to application servers only
- **User Privileges**: Create a dedicated database user with minimal required privileges
  ```sql
  CREATE USER llmproxy WITH PASSWORD 'secure_password';
  GRANT CONNECT ON DATABASE llmproxy TO llmproxy;
  GRANT USAGE ON SCHEMA public TO llmproxy;
  GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO llmproxy;
  GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO llmproxy;
  -- Ensure future tables/sequences also get privileges:
  ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO llmproxy;
  ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO llmproxy;
  ```
- **Encryption at Rest**: Enable PostgreSQL data encryption for sensitive data
- **Audit Logging**: Enable PostgreSQL audit logging for compliance
  ```sql
  ALTER SYSTEM SET log_statement = 'ddl';
  ALTER SYSTEM SET log_connections = 'on';
  ALTER SYSTEM SET log_disconnections = 'on';
  ```

### Connection Pool Security

- **Limit Pool Size**: Set appropriate connection limits to prevent resource exhaustion
  ```bash
  DATABASE_POOL_SIZE=10
  DATABASE_MAX_IDLE_CONNS=5
  ```
- **Connection Lifetime**: Rotate connections periodically
  ```bash
  DATABASE_CONN_MAX_LIFETIME=30m
  ```

### Data Protection

#### Encryption at Rest

The LLM Proxy supports encryption of sensitive data at rest. When enabled:

- **API Keys**: Encrypted using AES-256-GCM with random nonces
- **Tokens**: Hashed using SHA-256 for lookup

**Enabling Encryption for a New Database:**

```bash
# Generate a 32-byte encryption key
openssl rand -base64 32

# Save the key in a safe place, then set it
export ENCRYPTION_KEY=<your-base64-encoded-key>

# Start the server - encryption is enabled automatically
gway server
```

**Migrating Existing Data:**

If the database already holds data, follow the order in [Encrypting Existing Data](../security/encryption.md#encrypting-existing-data) before you start the server with the key.

**Important:**
- Store the `ENCRYPTION_KEY` securely - loss of this key means data cannot be decrypted
- Back up the key separately from the database
- Use a secrets manager in production (AWS Secrets Manager, HashiCorp Vault, etc.)
- A server with the key still reads plaintext API keys, but it rejects plaintext tokens until `migrate encrypt` hashes them

#### API Key Storage

With encryption enabled:
- API keys are encrypted before storage using AES-256-GCM
- Each encryption uses a unique random nonce
- Encrypted values are prefixed with `enc:v1:` for identification
- Decryption happens transparently when reading

Without encryption (not recommended for production):
- API keys are stored in plaintext
- A warning is logged at server startup

#### Token Storage

With hashing enabled (automatic when `ENCRYPTION_KEY` is set):
- Tokens are hashed using SHA-256 for database lookup
- Original tokens are never stored in the database. For tokens of earlier versions, see [Tokens From Earlier Versions](../security/encryption.md#tokens-from-earlier-versions)
- Token validation uses the hash for lookup

- **PII Handling**: Minimize storage of personally identifiable information
- **Data Retention**: Implement automated data cleanup policies

## Regular Security Practices

- Update dependencies regularly to patch security vulnerabilities
- Conduct security code reviews
- Implement automated security scanning in CI/CD
- Follow the principle of least privilege for all components
- Document and test incident response procedures

## Development Security

- Validate and sanitize all inputs
- Use prepared statements for database queries
- Implement proper error handling without leaking sensitive information
- Follow secure coding guidelines
- Keep security dependencies updated