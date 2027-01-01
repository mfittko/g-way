---
title: Configuration Reference
parent: Getting Started
nav_order: 3
---

# Configuration Reference

This document provides a comprehensive reference for all LLM Proxy configuration options.

## Configuration Methods

LLM Proxy supports configuration through:

1. **Environment Variables** (highest priority)
2. **Configuration Files** (`.env`, `api_providers.yaml`)
3. **Command-line Flags** (for CLI commands)

### Precedence

When the same setting is defined in multiple places:
```
Command-line flags > Environment variables > Configuration files > Defaults
```

## Core Configuration

### Server Settings

| Variable | Type | Default | Required | Description |
|----------|------|---------|----------|-------------|
| `MANAGEMENT_TOKEN` | string | - | **Yes** | Admin API access token. It must have at least 16 characters and differ from the example value of `.env.example`. Generate with `openssl rand -base64 32` |
| `LISTEN_ADDR` | string | `:8080` | No | Server listen address and port |
| `REQUEST_TIMEOUT` | duration | `30s` | No | Limit for receiving a request (header and body) on every route, and for the responses of all routes outside `/v1/`. The provider setting [`timeouts.request`](../guides/api-configuration.md#api-provider-configuration) limits the responses on `/v1/`. |
| `MAX_REQUEST_SIZE` | int | `10485760` | No | Maximum body size of a proxied request in bytes, without a unit. `0` means no limit. Images and files inside a request count with their base64 size. A larger request gets 413. |
| `LLM_PROXY_ENFORCE_PROJECT_ACTIVE` | bool | `true` | No | Requests of an inactive project get 403 `project_inactive`. `false` lets them pass. |
| `LLM_PROXY_ACTIVE_CACHE_TTL` | duration | `5s` | No | A change of the project status takes effect at the latest after this time. |
| `ENABLE_STREAMING` | bool | `true` | No | Enable support for streaming responses |

### Database Configuration

LLM Proxy supports SQLite (default), PostgreSQL, and MySQL databases.

#### SQLite (Default)

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DB_DRIVER` | string | `sqlite` | Database driver |
| `DATABASE_PATH` | string | `./data/llm-proxy.db` | Path to SQLite database file |

#### PostgreSQL

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DB_DRIVER` | string | `sqlite` | Set to `postgres` for PostgreSQL |
| `DATABASE_URL` | string | - | PostgreSQL connection string |

**PostgreSQL Connection String Format:**
```
postgres://user:password@host:port/database?sslmode=require
```

**Example:**
```bash
DATABASE_URL=postgres://llmproxy:secret@localhost:5432/llmproxy?sslmode=require
```

**Build Requirement:** Binary must be built with `-tags postgres` flag.

#### MySQL

> **v0.6.0 is the last version with MySQL.** Use PostgreSQL for a new installation. For an existing one, see [Move From MySQL to PostgreSQL](../database/mysql-to-postgresql.md).

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DB_DRIVER` | string | `sqlite` | Set to `mysql` for MySQL |
| `DATABASE_URL` | string | - | MySQL connection string |

**MySQL Connection String Format:**
```
user:password@tcp(host:port)/database?parseTime=true&tls=true
```

**Example:**
```bash
DATABASE_URL=llmproxy:secret@tcp(localhost:3306)/llmproxy?parseTime=true&tls=true
```

**Build Requirement:** Binary must be built with `-tags mysql` flag.

**Version Compatibility:**
- MySQL 8.0 or higher
- MariaDB 10.11 or higher

#### Connection Pool (All Drivers)

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DATABASE_POOL_SIZE` | int | `10` | Maximum open connections |
| `DATABASE_MAX_IDLE_CONNS` | int | `5` | Maximum idle connections |
| `DATABASE_CONN_MAX_LIFETIME` | duration | `1h` | Maximum connection lifetime |

### Encryption at Rest

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `ENCRYPTION_KEY` | string | - | Base64-encoded 32-byte key. When set, API keys are encrypted (AES-256-GCM) and bearer tokens are hashed (SHA-256) in the database. |
| `REQUIRE_ENCRYPTION_KEY` | bool | `false` | If `true`, the server fails fast on startup when `ENCRYPTION_KEY` is not set. Useful to prevent accidental plaintext storage in production. |

See [Encryption at Rest](../security/encryption.md) for details.

## Caching Configuration

HTTP response caching improves performance by storing and reusing responses.

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `HTTP_CACHE_ENABLED` | bool | `true` | Enable HTTP response caching |
| `HTTP_CACHE_BACKEND` | string | `in-memory` | Cache backend (`redis` or `in-memory`) |
| `HTTP_CACHE_STREAM_RESPONSES` | bool | `false` | Cache completed streaming responses when requests explicitly opt in |
| `REDIS_ADDR` | string | `localhost:6379` | Redis server address (shared with event bus) |
| `REDIS_DB` | int | `0` | Redis database number |
| `REDIS_CACHE_URL` | string | (auto) | Optional Redis URL for the cache. By default, the cache uses `REDIS_ADDR`, `REDIS_DB` and the [login and TLS settings](#event-bus-and-instrumentation) of the event bus. If the URL is set, the cache ignores these settings, and TLS needs the scheme `rediss://` |
| `REDIS_CACHE_KEY_PREFIX` | string | `llmproxy:cache:` | Prefix for Redis cache keys |
| `HTTP_CACHE_MAX_OBJECT_BYTES` | int | `1048576` | Maximum size of a cached response, streams included (1 MB). It also limits the body of a POST request that can use the cache. The value must be a positive integer |
| `CACHE_STATS_BUFFER_SIZE` | int | `1000` | Buffer size for cache hit tracking |
| `USAGE_STATS_BUFFER_SIZE` | int | `1000` | Buffer size for async unlimited-token usage tracking (falls back to `CACHE_STATS_BUFFER_SIZE`) |

### Cache Behavior

- **GET/HEAD requests**: Cached by default when upstream permits
- **POST requests**: Only cached when client explicitly opts in via `Cache-Control` header
- **Authentication**: Cached responses for authenticated requests are only served if marked as publicly cacheable
- **Projects**: The cache key contains the project ID, so a project receives only its own entries
- **Memory**: The in-memory cache holds at most 64 MiB and evicts the least recently used entries first. It stores no response larger than this total, whatever `HTTP_CACHE_MAX_OBJECT_BYTES` allows
- **Purge**: An exact purge deletes all variants of the URL for all projects

See [Caching Strategy](../observability/caching-strategy.md) for detailed caching behavior.

## Logging Configuration

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `LOG_LEVEL` | string | `info` | Log level: `debug`, `info`, `warn`, `error` |
| `LOG_FORMAT` | string | `json` | Log format: `json` or `text` |
| `LOG_FILE` | string | - | Path to log file (stdout if empty) |
| `LOG_MAX_SIZE_MB` | int | `10` | Rotate log after this size in MB |
| `LOG_MAX_BACKUPS` | int | `5` | Number of rotated log files to keep |

## Audit Logging

Audit logging records security-sensitive operations for compliance.

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `AUDIT_ENABLED` | bool | `true` | Enable audit logging |
| `AUDIT_LOG_FILE` | string | `./data/audit.log` | Audit log file path. An empty value turns only the file off |
| `AUDIT_STORE_IN_DB` | bool | `true` | Store audit events in database |
| `AUDIT_CREATE_DIR` | bool | `true` | Create audit log directories |
| `TRUSTED_PROXIES` | string | loopback and private addresses | Addresses and CIDR ranges that may state the client address, separated by commas. Set the same value for the server and the admin UI. See [Client Address](../deployment/security.md#client-address) |

### Audit Storage Options

```bash
# File-only audit logging
AUDIT_ENABLED=true
AUDIT_LOG_FILE=./data/audit.log
AUDIT_STORE_IN_DB=false

# Database-only audit logging
AUDIT_ENABLED=true
AUDIT_LOG_FILE=""
AUDIT_STORE_IN_DB=true

# Both file and database
AUDIT_ENABLED=true
AUDIT_LOG_FILE=./data/audit.log
AUDIT_STORE_IN_DB=true
```

See [Security Best Practices](../deployment/security.md#audit-logging) for detailed audit configuration.

## Event Bus and Instrumentation

The async event bus handles observability events for all API calls.

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `OBSERVABILITY_ENABLED` | bool | `true` | Write an event with the prompt and the answer of each API call to the event bus. With `false`, the proxy writes no events. |
| `OBSERVABILITY_BUFFER_SIZE` | int | `1000` | Event buffer size (for in-memory backend) |
| `OBSERVABILITY_MAX_REQUEST_BODY_BYTES` | int64 | `65536` | Max bytes of request body captured into observability events (does not affect proxying) |
| `OBSERVABILITY_MAX_RESPONSE_BODY_BYTES` | int64 | `262144` | Max bytes of response body captured into observability events (does not affect proxying). A longer uncompressed event stream also keeps its last 16 KB. |
| `FILE_EVENT_LOG` | string | - | Path to the event log file of the server. Only for the `in-memory` bus; with another bus, the server refuses to start. |
| `LLM_PROXY_EVENT_BUS` | string | `redis-streams` | Event bus backend: `redis-streams` or `in-memory` |
| `REDIS_ADDR` | string | `localhost:6379` | Redis address for event bus |
| `REDIS_DB` | int | `0` | Redis database number |
| `REDIS_PASSWORD` | string | - | Password for Redis |
| `REDIS_USERNAME` | string | - | Name of a Redis ACL user. It has an effect only with a password. |
| `REDIS_TLS` | bool | `false` | `true` connects with TLS 1.2 or newer and checks the certificate and the host name. With an invalid value, the proxy and the dispatcher do not start if they use the event bus `redis-streams`. The proxy also does not start if `HTTP_CACHE_BACKEND` is `redis` and `REDIS_CACHE_URL` is empty. |

### Redis Streams Configuration (Recommended for Production)

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `REDIS_STREAM_KEY` | string | `llm-proxy-events` | Stream key name |
| `REDIS_CONSUMER_GROUP` | string | `llm-proxy-dispatchers` | Consumer group name |
| `REDIS_CONSUMER_NAME` | string | auto-generated | Consumer name (unique per instance) |
| `REDIS_STREAM_MAX_LEN` | int | `10000` | Max stream length (0 = unlimited) |
| `REDIS_STREAM_BLOCK_TIME` | duration | `5s` | Block timeout for reading. The dispatcher uses the default for 0 or a negative value. |
| `REDIS_STREAM_CLAIM_TIME` | duration | `30s` | Min idle time before claiming pending messages. The dispatcher uses the default for 0 or a negative value. |
| `REDIS_STREAM_BATCH_SIZE` | int | `100` | Batch size for reading messages |

### Event Dispatcher

For external observability platforms:

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `LLM_PROXY_API_KEY` | string | - | API key for external service |
| `LLM_PROXY_ENDPOINT` | string | - | Default endpoint URL |

See [Instrumentation Guide](../observability/instrumentation.md) for event system details.

## Admin UI Configuration

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `ADMIN_UI_ENABLED` | bool | `true` | Enable/disable the Admin UI |
| `ADMIN_UI_PATH` | string | `/admin` | Base path for Admin UI |
| `ADMIN_UI_API_BASE_URL` | string | - | API base URL for Admin UI service |

## Security Configuration

### CORS Settings

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `CORS_ALLOWED_ORIGINS` | string | `*` | Allowed origins (comma-separated) |
| `CORS_ALLOWED_METHODS` | string | `GET,POST,PUT,DELETE,OPTIONS` | Allowed HTTP methods |
| `CORS_ALLOWED_HEADERS` | string | `Authorization,Content-Type` | Allowed request headers |
| `CORS_MAX_AGE` | int | `86400` | Preflight cache duration (seconds) |

> **Security Note**: For production, specify exact origins instead of wildcard (`*`).

### TLS/HTTPS

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `ENABLE_TLS` | bool | `false` | Enable TLS |
| `TLS_CERT_FILE` | string | `./certs/server.crt` | Path to TLS certificate |
| `TLS_KEY_FILE` | string | `./certs/server.key` | Path to TLS private key |
| `TLS_MIN_VERSION` | string | `1.2` | Minimum TLS version |

### Rate Limiting

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `GLOBAL_RATE_LIMIT` | int | `100` | Max requests per minute globally |
| `IP_RATE_LIMIT` | int | `30` | Max requests per minute per IP |

#### Distributed Rate Limiting (Redis)

For multi-instance deployments:

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DISTRIBUTED_RATE_LIMIT_ENABLED` | bool | `false` | Enable Redis-backed rate limiting |
| `DISTRIBUTED_RATE_LIMIT_PREFIX` | string | `ratelimit:` | Redis key prefix |
| `DISTRIBUTED_RATE_LIMIT_WINDOW` | duration | `1m` | Sliding window duration |
| `DISTRIBUTED_RATE_LIMIT_MAX` | int | `60` | Max requests per window |
| `DISTRIBUTED_RATE_LIMIT_FALLBACK` | bool | `true` | Fallback to in-memory when Redis unavailable |
| `DISTRIBUTED_RATE_LIMIT_KEY_SECRET` | string | - | HMAC secret for hashing token IDs |

### Encryption

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `ENCRYPTION_KEY` | string | - | 32-byte key for encrypting API keys at rest |

Generate encryption key:
```bash
openssl rand -base64 32
```

Save the key in a safe place before you set it as `ENCRYPTION_KEY`. Without the key, encrypted API keys cannot be recovered.

### Token Security

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DEFAULT_TOKEN_LIFETIME` | duration | `30d` | Default token lifetime |
| `DEFAULT_TOKEN_REQUEST_LIMIT` | int | `5000` | Default max requests per token |
| `TOKEN_CLEANUP_INTERVAL` | duration | `1h` | Interval for cleaning up expired tokens |

### Client Enrollment

These settings control `POST /enroll`, which gives each install of a client app its own token.

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `ENROLLMENT_KEY` | string | - | Key that client apps send as a bearer token. When it is empty, the endpoint does not exist. Must differ from `MANAGEMENT_TOKEN`. |
| `ENROLLMENT_PROJECT_ID` | string | - | Project of the enrolled tokens. Required when `ENROLLMENT_KEY` is set. |
| `ENROLLMENT_TOKEN_DURATION_MINUTES` | int | `43200` | Token lifetime in minutes, from 1 to 525600 |
| `ENROLLMENT_TOKEN_MAX_REQUESTS` | int | - | Request limit of each token, from 1 to 2147483647. Required when `ENROLLMENT_KEY` is set. |
| `ENROLLMENT_MAX_PER_HOUR` | int | `100` | Enrollment limit, at least 1: a burst of this size and the same number per hour on average. Each proxy process counts on its own, and a restart resets the count. |

When `ENROLLMENT_KEY` is set and a value is missing or out of range, the proxy does not start and the error names the setting. The proxy also does not start when `ENROLLMENT_KEY` equals `MANAGEMENT_TOKEN`, and the error names both settings. Correct the setting or unset `ENROLLMENT_KEY`. If `ENROLLMENT_TOKEN_DURATION_MINUTES` or `ENROLLMENT_MAX_PER_HOUR` is not an integer, the proxy uses the default of that setting without an error.

See [Client App Enrollment](../guides/token-management.md#client-app-enrollment) for the endpoint and the threat model.

### API Key Security

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `MASK_API_KEYS` | bool | `true` | Mask API keys in logs |
| `VALIDATE_API_KEY_FORMAT` | bool | `true` | Validate API key format |

## API Provider Configuration

Advanced API provider settings are configured in `api_providers.yaml`.

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `API_CONFIG_PATH` | string | `./config/api_providers.yaml` | Path to API providers config |
| `DEFAULT_API_PROVIDER` | string | `openai` | Default API provider |
| `OPENAI_API_URL` | string | `https://api.openai.com` | Base URL for OpenAI API |

Endpoints match exactly, or by an entry that ends in `/*`. An empty `allowed_endpoints` or `allowed_methods` list denies every request of the provider. If the file is missing or invalid, the proxy uses a built-in OpenAI configuration with the same allowlists as the shipped `openai` entry.

See [API Configuration Guide](../guides/api-configuration.md) for detailed provider configuration.

## Performance Tuning

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `MAX_CONCURRENT_REQUESTS` | int | `100` | Max concurrent requests |
| `WORKER_POOL_SIZE` | int | `10` | Worker goroutines for background tasks |
| `LLM_PROXY_API_KEY_CACHE_TTL` | duration | `30s` | TTL for per-project upstream API key cache (reduces DB reads on hot path) |
| `LLM_PROXY_API_KEY_CACHE_MAX` | int | `10000` | Max entries for per-project upstream API key cache |
| `OBSERVABILITY_MAX_RESPONSE_BODY_BYTES` | int64 | `262144` | Cap bytes captured from response bodies for observability events (also bounds OpenAI metadata extraction). A longer uncompressed event stream also keeps its last 16 KB. |

## Metrics and Monitoring

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `ENABLE_METRICS` | bool | `true` | Enable metrics endpoints |
| `METRICS_PATH` | string | `/metrics` | Base path for metrics endpoints (JSON at base, Prometheus at `<base>/prometheus`) |
| `ENABLE_PROJECT_METRICS` | bool | `false` | Add the request, token and cost metrics by project and model, and the project names, to the Prometheus page |
| `MODEL_PRICES` | JSON | empty | Prices in US dollars for one million tokens that replace or add models of the built-in price list, for example `{"gpt-6-luna": {"input": 0.10, "cached_input": 0.01, "cache_write": 0.125, "output": 0.50}}` |

### Available Metrics Endpoints

- **`/metrics`**: Provider-agnostic JSON format (default)
- **`/metrics/prometheus`**: Prometheus text exposition format

Both endpoints expose the same core metrics (uptime, requests, errors, cache statistics) in different formats. The Prometheus endpoint is registered at `METRICS_PATH + "/prometheus"`. See [Instrumentation Guide](../observability/instrumentation.md#prometheus-metrics-endpoint) for Prometheus scraping configuration.

`ENABLE_PROJECT_METRICS=true` adds `llm_proxy_api_requests_total`, `llm_proxy_request_duration_seconds`, `llm_proxy_time_to_first_byte_seconds`, `llm_proxy_requests_running`, `llm_proxy_tokens_total`, `llm_proxy_responses_without_usage_total`, `llm_proxy_estimated_cost_usd_total`, `llm_proxy_responses_without_price_total`, `llm_proxy_model_prices_timestamp_seconds` and `llm_proxy_project_info` to the Prometheus page. It also makes the proxy ask for the usage of streamed chat completions. The [Instrumentation Guide](../observability/instrumentation.md#request-metrics-by-project-and-model) describes each metric and label. The page has no login and then shows project IDs, project names and model names, so do not publish it. The Helm chart sets the variable to `true` when `metrics.enabled` is true, and it [refuses an ingress path that publishes the page](../../deploy/helm/llm-proxy/README.md#project-metrics-and-the-ingress-check).

The server does not start with an invalid `MODEL_PRICES`. Correct the entry that the error names, or remove the variable. [Estimated Cost](../observability/instrumentation.md#estimated-cost) describes the price list, the override and what the estimate leaves out.

### Traces

The proxy sends traces over OTLP/HTTP when one of the two endpoints is set. The OpenTelemetry SDK reads its standard variables, and the proxy has no variable of its own.

| Variable | Default | Description |
|----------|---------|-------------|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | empty | Address of the collector with its scheme, for example `http://otel-collector:4318` |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | empty | Full address for the traces, used without a change |
| `OTEL_EXPORTER_OTLP_HEADERS` | empty | Headers for the collector, for example a login. Treat the value as a secret. |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | `parentbased_always_on` | Which requests have a trace. The Helm chart sets `always_on`. |
| `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES` | `llm-proxy`, empty | Name and attributes of the service |

Each endpoint must be an `http` or `https` URL with a host. With any other value, for example `collector:4318`, the proxy logs an error and sends no traces.

`OTEL_SDK_DISABLED` and `OTEL_TRACES_EXPORTER` have no effect. To turn the traces off, remove the endpoint. The [Instrumentation Guide](../observability/instrumentation.md#traces) describes the setup, the spans, the sampling and the links from Grafana logs.

## Example Configuration Files

### Minimal `.env`

```bash
# Required
MANAGEMENT_TOKEN=your-secure-random-token

# Recommended
LOG_LEVEL=info
```

### Development `.env`

```bash
# Core
MANAGEMENT_TOKEN=dev-management-token
LISTEN_ADDR=:8080

# Database (SQLite)
DB_DRIVER=sqlite
DATABASE_PATH=./data/llm-proxy.db

# Logging
LOG_LEVEL=debug
LOG_FORMAT=text

# Caching (in-memory for development)
HTTP_CACHE_ENABLED=true
HTTP_CACHE_BACKEND=in-memory

# Admin UI
ADMIN_UI_ENABLED=true
```

### Production `.env`

```bash
# Core
MANAGEMENT_TOKEN=<secure-random-token>
LISTEN_ADDR=:8080

# Database (PostgreSQL)
DB_DRIVER=postgres
DATABASE_URL=postgres://llmproxy:${POSTGRES_PASSWORD}@postgres:5432/llmproxy?sslmode=require
DATABASE_POOL_SIZE=20
DATABASE_MAX_IDLE_CONNS=10
DATABASE_CONN_MAX_LIFETIME=30m

# Logging
LOG_LEVEL=info
LOG_FORMAT=json
LOG_FILE=/var/log/llm-proxy/app.log

# Audit
AUDIT_ENABLED=true
AUDIT_LOG_FILE=/var/log/llm-proxy/audit.log
AUDIT_STORE_IN_DB=true

# Caching (Redis)
HTTP_CACHE_ENABLED=true
HTTP_CACHE_BACKEND=redis

# Redis (shared by cache and event bus)
LLM_PROXY_EVENT_BUS=redis-streams
REDIS_ADDR=redis:6379
REDIS_DB=0
REDIS_STREAM_KEY=llm-proxy-events
REDIS_CONSUMER_GROUP=llm-proxy-dispatchers
REDIS_STREAM_MAX_LEN=50000
OBSERVABILITY_BUFFER_SIZE=2000

# Security
ENCRYPTION_KEY=<32-byte-base64-key>
CORS_ALLOWED_ORIGINS=https://app.example.com,https://admin.example.com
ENABLE_TLS=false  # Use reverse proxy for TLS termination

# Rate Limiting
DISTRIBUTED_RATE_LIMIT_ENABLED=true
DISTRIBUTED_RATE_LIMIT_WINDOW=1m
DISTRIBUTED_RATE_LIMIT_MAX=100

# Performance
MAX_CONCURRENT_REQUESTS=200
WORKER_POOL_SIZE=20
```

### `api_providers.yaml` Example

```yaml
default_api: openai

apis:
  openai:
    base_url: https://api.openai.com
    allowed_endpoints:
      - /v1/chat/completions
      - /v1/completions
      - /v1/models
      - /v1/embeddings
    allowed_methods:
      - GET
      - POST
    param_whitelist:
      model:
        - gpt-4o
        - gpt-4o-mini
        - gpt-4
        - gpt-3.5-turbo
    timeouts:
      request: 600s  # idle limit of a call
      idle_connection: 90s
      flush_interval: 100ms
    connection:
      max_idle_conns: 100
      max_idle_conns_per_host: 20
```

## Configuration Validation

The proxy validates configuration at startup and will fail if:

- `MANAGEMENT_TOKEN` is not set, has fewer than 16 characters or is the example value of `.env.example` (the admin service also fails)
- `DATABASE_URL` is invalid (when using PostgreSQL)
- `ENCRYPTION_KEY` is not 32 bytes (when provided)
- `ENCRYPTION_KEY` is missing and the database holds encrypted or hashed values, or the key decrypts none of the encrypted provider keys (see [Fail-Fast Enforcement](../security/encryption.md#fail-fast-enforcement))
- An enrollment setting is missing or out of range (when `ENROLLMENT_KEY` is set)
- `ENROLLMENT_KEY` equals `MANAGEMENT_TOKEN`

A malformed API provider configuration does not stop the proxy. It logs a warning and uses the built-in OpenAI configuration.

Check logs for configuration errors:
```bash
# Docker
docker logs llm-proxy | grep -i "config\|error"

# From source
./bin/gway server 2>&1 | grep -i "config\|error"
```

## Related Documentation

- [Installation Guide](installation.md)
- [API Configuration Guide](../guides/api-configuration.md)
- [Security Best Practices](../deployment/security.md)
- [Performance Tuning Guide](../deployment/performance.md)
- [PostgreSQL Troubleshooting](../database/postgresql-troubleshooting.md)
