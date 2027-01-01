---
title: Troubleshooting & FAQ
parent: Guides
nav_order: 5
---

# Troubleshooting & FAQ

This guide covers common issues and their solutions when using LLM Proxy.

## Quick Diagnostics

Before diving into specific issues, run these quick checks:

```bash
# Check if proxy is running
curl http://localhost:8080/health

# Check logs for errors
docker logs llm-proxy | tail -50

# Verify configuration
docker inspect llm-proxy | grep -A 20 "Env"
```

## Installation Issues

### Docker Container Won't Start

**Symptom**: Container exits immediately after starting.

**Check logs**:
```bash
docker logs llm-proxy
```

**Common causes**:

1. **Missing MANAGEMENT_TOKEN**
   ```bash
   # Error: MANAGEMENT_TOKEN environment variable is required
   
   # Solution: Set the environment variable
   export MANAGEMENT_TOKEN="$(openssl rand -base64 32)"
   docker run -e MANAGEMENT_TOKEN ...
   ```

   **Weak MANAGEMENT_TOKEN**: The proxy also refuses a token below 16 characters and the example value of `.env.example`. The log says `Failed to load configuration`, the reason and the command that generates a token:
   ```text
   Failed to load configuration: MANAGEMENT_TOKEN must have at least 16 characters. Generate a token with: openssl rand -base64 32
   Failed to load configuration: MANAGEMENT_TOKEN is the public example value of .env.example. Generate a token with: openssl rand -base64 32
   ```
   With compose, the container restarts in a loop, and each start logs the message again. In Kubernetes, the new pod fails with the message in its log. The admin service exits with the same reason. `gway server -d` does not show the message, so start the server without `-d` to see it.

   Set a new value for the proxy and the admin service, and restart both. With compose, change the value in `.env` and run `docker compose up -d`. `docker compose restart` keeps the old value in the proxy container. The database does not store the management token. Scripts and CLI calls that use the old token need the new one.

2. **Port already in use**
   ```bash
   # Error: bind: address already in use
   
   # Check what's using port 8080
   lsof -i :8080  # macOS/Linux
   netstat -an | findstr :8080  # Windows
   
   # Solution: Use a different port
   docker run -p 9000:8080 ...
   ```

3. **Volume permission issues**
   ```bash
   # Error: permission denied
   
   # Solution: Fix permissions
   sudo chown -R $(id -u):$(id -g) ./data
   ```

### Build from Source Fails

**Go version mismatch**:
```bash
# Error: requires go >= 1.27.5

# Check version
go version

# Solution: Update Go from https://go.dev/dl/
```

**Missing dependencies**:
```bash
# Solution: Download all dependencies
go mod download
go mod tidy
```

**Lint failures**:
```bash
# Run linter to see issues
make lint

# Fix formatting
make fmt
```

## Authentication Errors

### 401 Unauthorized - Invalid Token

**Symptom**: `{"error": "unauthorized"}`

**Causes & Solutions**:

1. **Token is expired**
   ```bash
   # Check token details
   curl -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
     "http://localhost:8080/manage/tokens/<token-id>"
   
   # Look for expires_at - if in the past, generate a new token
   ```

2. **Token value is incorrect**
   - Verify you're using the full token value
   - Check for extra whitespace or newlines
   - Ensure correct Authorization header format: `Bearer <token>`

3. **Token is revoked**
   ```bash
   # Check is_active field
   curl -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
     "http://localhost:8080/manage/tokens/<token-id>"
   
   # If is_active: false, generate a new token or reactivate
   ```

### 401 Unauthorized - Invalid Management Token

**Symptom**: Management API returns 401.

**Solutions**:

1. **Verify the management token is set**
   ```bash
   # Check environment
   echo $MANAGEMENT_TOKEN
   
   # In Docker
   docker inspect llm-proxy | grep MANAGEMENT_TOKEN
   ```

2. **Ensure correct header format**
   ```bash
   curl -H "Authorization: Bearer $MANAGEMENT_TOKEN" ...
   ```

3. **Token value mismatch** - The token in your request must match exactly what the server was started with.

### 403 Forbidden - Project Inactive

**Symptom**: `{"error": "Project is inactive", "code": "project_inactive"}`

**Solution**: Activate the project. Its requests succeed at once on the process that handles the change. On other processes, they succeed when `LLM_PROXY_ACTIVE_CACHE_TTL` (default 5 seconds) has passed. No restart is necessary:
```bash
curl -X PATCH http://localhost:8080/manage/projects/<project-id> \
  -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"is_active": true}'
```

### Database Failures

If the database refuses the connection or returns an error, the token check and the Management API report a server error:

| Request | Status | Body |
|---------|--------|------|
| `/v1/*` | 503 | `{"error": "Service temporarily unavailable", "code": "service_unavailable"}` |
| `/manage/*`, `/enroll` | 500 | For example `{"error": "failed to get project"}` |

If the database hangs, `/v1/*` answers 503 only after `timeouts.request` of the provider entry. A client that leaves earlier counts as status 408, so the alert `LLMProxyErrors` can stay silent. `/manage/*` and `/enroll` send no answer after `REQUEST_TIMEOUT`. The connection closes when the database returns.

The Management API also answers 500 for a project whose provider key does not decrypt, see [the recovery](../security/encryption.md#recovery-when-provider-keys-do-not-decrypt).

**Solution**: Keep the token and repeat the request later. The answer has no `Retry-After` header. The operator finds the cause here, and the next steps in [Database Issues](#database-issues):

- Token check, `/manage/*` and `/enroll`: the field `error` of the server log.
- Project check of `/v1/*`: the field `error` of the server log, in the line `Failed to check project active status`. The audit event with the action `proxy_request` and the reason `service_unavailable` also has it. See [Audit Logging](../deployment/security.md#audit-logging).
- Provider key read of `/v1/*`: if this read fails, the answer is 503 with the code `upstream_auth_error`. The cause is in the field `error` of the server log. A provider key that does not decrypt gives the same answer.

A client that handled 401 `invalid_token` or a 404 as a possible outage needs a change: these answers now mean only a bad token or a missing record.

### 429 Too Many Requests

**Symptom**: Rate limit exceeded.

**Causes**:

1. **Token request limit reached**
   ```bash
   # Check token's request_count vs max_requests
   curl -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
     "http://localhost:8080/manage/tokens/<token-id>"
   ```

2. **Global or IP rate limiting**
   - Wait for the rate limit window to reset
   - Reduce request frequency
   - Consider increasing rate limits if appropriate

**Solutions**:
- Generate a new token with higher limits
- Implement request batching
- Use caching to reduce upstream requests

## Database Issues

### SQLite Permission Denied

**Symptom**: `unable to open database file`

**Solutions**:

1. **Check directory permissions**
   ```bash
   # Ensure data directory exists and is writable
   mkdir -p ./data
   chmod 750 ./data
   ```

2. **Check file permissions**

   The user that runs gway must be able to read and write the database file. New files have mode 0600, so only their owner has access.
   ```bash
   ls -l ./data/llm-proxy.db*
   ```
   If another program can no longer read a database or log file after an update, see [File Modes](../deployment/security.md#file-modes).

3. **Docker volume issues**
   ```bash
   # Use named volume or fix host path permissions
   docker run -v llm-proxy-data:/app/data ...
   ```

### PostgreSQL Connection Issues

See [PostgreSQL Troubleshooting Guide](../database/postgresql-troubleshooting.md) for detailed PostgreSQL issues.

**Quick checks**:

```bash
# Test connection
psql "$DATABASE_URL" -c "SELECT 1"

# Common issues:
# - Database not running
# - Wrong host/port
# - Password authentication failed
# - Database doesn't exist
# - SSL configuration mismatch
```

### Migration Errors

**Symptom**: Migrations fail to run.

```bash
# Check migration status
gway migrate status

# Run pending migrations
gway migrate up
```

If a migration on PostgreSQL is stuck, see ["failed to acquire lock"](../database/postgresql-troubleshooting.md#failed-to-acquire-lock).

## Cache Issues

### Redis Connection Failed

**Symptom**: `connection refused` to Redis.

**Solutions**:

1. **Verify Redis is running**
   ```bash
   docker ps | grep redis
   redis-cli ping  # Should return PONG
   ```

2. **Check connection settings**
   ```bash
   # Verify REDIS_ADDR format
   # Correct: hostname:6379 or localhost:6379
   # Optional: Set REDIS_DB for database selection (default: 0)
   ```

3. **Network issues in Docker**
   ```bash
   # Containers must be on same network
   docker network inspect bridge
   
   # Use container name as hostname
   REDIS_ADDR=redis:6379
   ```

### High Cache Miss Rate

**Symptom**: Low cache hit ratio in metrics.

**Causes & Solutions**:

1. **TTL too short or missing** - The lifetime comes from the `Cache-Control` header of the upstream. A client can ask for its own lifetime with `Cache-Control: public, max-age=600` on the request.

2. **Cache disabled**
   ```bash
   # Verify caching is enabled
   HTTP_CACHE_ENABLED=true
   ```

3. **Unique requests** - Each unique prompt creates a separate cache entry. This is expected behavior.

4. **POST requests not opted-in** - POST requests require explicit `Cache-Control` header to be cached.

5. **Separate entries** - Each project and each lifetime that a client asks for has its own entries.

### Cache Not Clearing

**Symptom**: Old responses being served.

**Solution**: Purge cache manually:
```bash
gway manage cache purge \
  --method GET \
  --url "/v1/models" \
  --management-token $MANAGEMENT_TOKEN
```

## Proxy Errors

### 502 Bad Gateway

**Symptom**: Upstream API unreachable.

**Causes & Solutions**:

1. **OpenAI API down** - Check [OpenAI Status](https://status.openai.com/)

2. **Network connectivity**
   ```bash
   # Test from container
   docker exec llm-proxy wget -q -O- https://api.openai.com/v1/models
   ```

3. **Invalid API key** - Verify the project's OpenAI API key is valid

4. **Low `response_header` value** - An HTTP/2 upstream that sends no header within `timeouts.response_header` gives 502. Remove the line from the provider file `api_providers.yaml`, or raise it.

### 504 Gateway Timeout

**Symptom**: `{"error": "Request timeout", "code": "timeout"}`, or a stream that ends with an incomplete body.

The client got no response data for the time of `timeouts.request` (default `600s`) in the provider file `api_providers.yaml`. The time counts from the request start and again from each piece of response data. A 504 without this JSON body comes from an ingress or load balancer in front of the proxy.

**Solutions**:

1. **Check your provider file** - `timeouts.request` had no effect in earlier versions and is now a live limit. A low value, for example `request: 60s`, ends every non-streamed answer that takes longer. Remove the line to get 10 minutes, or raise it. The same applies to `response_header: 30s`: remove the line or raise it.

2. **Raise the limits around the proxy** - An ingress or load balancer has its own idle limit. The default is 60 s for nginx, ingress-nginx and AWS ALB. Set it higher than `timeouts.request`. Otherwise it still cuts a non-streamed answer that takes longer than its own limit. The timeout of the client library must also be long enough. Example for ingress-nginx:
   ```yaml
   nginx.ingress.kubernetes.io/proxy-read-timeout: "660"
   ```

3. **Reduce request complexity** - Use simpler prompts or smaller models

4. **Check upstream latency** - OpenAI may be experiencing high load

`REQUEST_TIMEOUT` no longer limits answers on `/v1/`. If you raised it as a workaround, you can remove it, unless clients need more than 30 s to upload a request.

A shutdown waits at most 30 s for running calls. A restart or a deployment cuts longer calls.

### 413 Request Too Large

**Symptom**: `{"error": "Request body too large", "code": "request_too_large"}`

The request body is larger than `MAX_REQUEST_SIZE` (default 10485760 bytes). Images and files inside a request count with their base64 size, which is about one third larger than the file.

**Solution**: Send a smaller body, or raise the limit and restart the proxy. The value is a number of bytes without a unit. The proxy ignores a value such as `50MB` and uses the default. `0` means no limit.
```bash
# 50 MB
MAX_REQUEST_SIZE=52428800
```

## Admin UI Issues

### Cannot Access Admin UI

**Symptom**: 404 or connection refused at `/admin/`.

**Solutions**:

1. **Verify UI is enabled**
   ```bash
   ADMIN_UI_ENABLED=true
   ```

2. **Check the path**
   - Default: `http://localhost:8080/admin/`
   - Custom: Check `ADMIN_UI_PATH` setting

3. **Separate Admin service** - If running admin as separate container, check the admin container logs

### Login Fails

**Symptom**: Cannot log into Admin UI.

**Solutions**:

1. **Use management token** - The Admin UI uses the same `MANAGEMENT_TOKEN`

2. **Clear browser cache** - Try incognito/private mode

3. **Check CORS** - If accessing from different domain, configure `CORS_ALLOWED_ORIGINS`

### 403 Forbidden on Login Behind a Reverse Proxy

**Symptom**: The login page of your own Admin UI answers with 403 and `cross-origin request detected`.

**Cause**: The Admin UI refuses a POST from a foreign site. Over plain HTTP, it compares the `Origin` header of the browser with the `Host` header. The login fails when the reverse proxy changes the `Host` header or removes its port.

**Solution**: Send the original `Host` header with its port. With HTTPS, also send `X-Forwarded-Proto`. For nginx:

```nginx
proxy_set_header Host $http_host;
proxy_set_header X-Forwarded-Proto $scheme;
proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
```

The audit trail needs `X-Forwarded-For` for the client address, see [Client Address](../deployment/security.md#client-address).

Without `X-Forwarded-Proto: https`, the session cookie has no `Secure` attribute, and nothing warns you. To check it, look for `Secure` in the `Set-Cookie` header of the login response.

### Signed Out of the Admin UI

A restart of the admin service signs out every administrator, also with "Keep me logged in". Without that option, a session ends after 24 hours. Sign in again.

### Stale Data in Admin UI

**Symptom**: Changes not reflected immediately.

**Solutions**:

1. **Refresh the page** - Data is fetched on page load

2. **Clear browser cache**
   ```
   Ctrl+Shift+R (Windows/Linux)
   Cmd+Shift+R (macOS)
   ```

## Event Bus Issues

### Events Not Being Delivered

**Symptom**: Dispatcher not receiving events.

**Solutions**:

1. **In-memory vs Redis Streams** - For multi-process, use Redis Streams (default):
   ```bash
   LLM_PROXY_EVENT_BUS=redis-streams
   REDIS_ADDR=redis:6379
   ```

2. **Check dispatcher is running**
   ```bash
   docker ps | grep dispatcher
   docker logs llm-proxy-logger
   ```

3. **Buffer overflow** - Increase buffer size:
   ```bash
   OBSERVABILITY_BUFFER_SIZE=2000
   ```

### Event Loss

**Symptom**: Gaps in event log.

**Causes**:
- The backlog exceeds `REDIS_STREAM_MAX_LEN`, so Redis deletes the oldest events before the dispatcher delivers them
- Dispatcher falling behind
- The backend refuses an event. The dispatcher logs `Dropping events that the backend does not accept` with the request IDs.
- The dispatcher waits for the backend, for example because of a wrong API key. It logs `Failed to send batch, retrying with exponential backoff` with the status.

**Solutions**:
- Increase `REDIS_STREAM_MAX_LEN` for the proxy and the dispatcher
- Correct the API key or the endpoint if the log shows status 401, 403 or 404
- Set `--endpoint` (Helm: `dispatcher.endpoint`) to the final address, for example with `https://` in place of `http://`, if the log shows a 3xx status. The dispatcher does not follow redirects. `curl -s -o /dev/null -w '%{redirect_url}' -X POST <endpoint>` prints the next address, without a key or an event in the request.
- For the file service, increase `--batch-size`. It has no effect for Lunary and Helicone, which get one event in each request and up to 20 requests at the same time.
- Run more dispatcher instances with the same `REDIS_CONSUMER_GROUP`
- Monitor dispatcher lag

See [Instrumentation Guide - Redis Streams Backend](../observability/instrumentation.md#redis-streams-backend-recommended-for-production).

## Performance Issues

See [Performance Tuning Guide](../deployment/performance.md) for detailed optimization.

### High Latency

**Quick checks**:
```bash
# Enable debug logging
LOG_LEVEL=debug

# Check cache headers
curl -v -H "Authorization: Bearer $TOKEN" \
  -H "Cache-Control: public, max-age=60" \
  http://localhost:8080/v1/models
# Look for X-PROXY-CACHE: hit vs stored
```

### Memory Usage High

**Solutions**:
1. Reduce connection pool size
2. Reduce event buffer size
3. Enable caching to reduce upstream requests

## FAQ

### How do I rotate the management token?

1. Update the `MANAGEMENT_TOKEN` environment variable
2. Restart the proxy
3. Update any scripts/automation using the old token

### Can I use multiple API keys?

Yes, create multiple projects, each with its own API key. Tokens are project-specific.

### How do I backup the database?

**SQLite**:
```bash
cp ./data/llm-proxy.db ./backups/llm-proxy-$(date +%Y%m%d).db
```

**PostgreSQL**:
```bash
pg_dump -U llmproxy llmproxy > backup.sql
```

### How do I check token usage?

```bash
# Via API
curl -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  "http://localhost:8080/manage/tokens/<token-id>"

# Check request_count and cache_hit_count fields
```

### Can I extend a token's expiration?

No, tokens cannot be extended. Generate a new token before the old one expires.

### How do I completely remove a project?

Projects cannot be deleted (405 Method Not Allowed) for data safety. Instead:
1. Deactivate the project
2. Revoke all its tokens
3. The project remains in the database for audit purposes

### Why are my requests not being cached?

1. POST requests require explicit opt-in via `Cache-Control: public` header
2. Responses with `Cache-Control: no-store` are not cached
3. Responses larger than `HTTP_CACHE_MAX_OBJECT_BYTES` are not cached
4. Each unique request creates a separate cache entry

### How do I enable Prometheus metrics?

```bash
ENABLE_METRICS=true
METRICS_PATH=/metrics
```

Access at `http://localhost:8080/metrics`

### Can I run multiple proxy instances?

Yes, for horizontal scaling:
1. Use PostgreSQL (not SQLite) for shared database
2. Use Redis for distributed caching and rate limiting
3. Use Redis for distributed event bus
4. Use a load balancer in front

See [Performance Tuning - Horizontal Scaling](../deployment/performance.md#horizontal-scaling).

## Getting Help

If you're still experiencing issues:

1. **Check logs** with `LOG_LEVEL=debug`
2. **Search [GitHub Issues](https://github.com/mfittko/gway/issues)**
3. **Review documentation** for your specific use case
4. **Open a new issue** with:
   - Error message and stack trace
   - LLM Proxy version
   - Configuration (redact sensitive values)
   - Steps to reproduce

## Related Documentation

- [Installation Guide](../getting-started/installation.md)
- [Configuration Reference](../getting-started/configuration.md)
- [PostgreSQL Troubleshooting](../database/postgresql-troubleshooting.md)
- [Performance Tuning Guide](../deployment/performance.md)
- [Security Best Practices](../deployment/security.md)
