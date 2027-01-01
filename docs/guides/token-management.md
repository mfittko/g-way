---
title: Token Management
parent: Guides
nav_order: 3
---

# Token Management Guide

This guide covers the complete lifecycle of tokens in LLM Proxy, from creation to expiration and revocation.

## Overview

LLM Proxy uses **withering tokens** - short-lived tokens that automatically expire after a configurable duration. This provides enhanced security by limiting the exposure window if a token is compromised.

### Key Concepts

- **Project**: A logical grouping with an OpenAI API key. Tokens belong to projects.
- **Withering Token**: A time-limited access token that "withers" (expires) after a set duration.
- **Rate Limits**: Optional per-token request limits to prevent abuse.
- **Soft Deactivation**: Tokens are revoked (deactivated) rather than deleted, preserving audit history.

## Token Lifecycle

```
┌─────────────┐    ┌─────────────┐    ┌─────────────┐    ┌─────────────┐
│   Create    │───>│   Active    │───>│  Expired    │    │   Revoked   │
│   Token     │    │   (in use)  │    │(auto-wither)│    │(manual/bulk)│
└─────────────┘    └─────────────┘    └─────────────┘    └─────────────┘
                         │                                      ▲
                         │          Manual Revoke               │
                         └──────────────────────────────────────┘
```

### Token States

| State | Description | Can be used? |
|-------|-------------|--------------|
| **Active** | Valid token within its lifetime and request limits | ✅ Yes |
| **Expired** | Token has passed its expiration time | ❌ No |
| **Revoked** | Token manually deactivated | ❌ No |
| **Rate Limited** | Active but exceeded request limit | ❌ No |

## Token Properties

When creating a token, you can configure:

| Property | Description | Default |
|----------|-------------|---------|
| `project_id` | Project the token belongs to | Required |
| `duration_hours` | Hours until token expires | 24 |
| `max_requests` | Maximum requests allowed (0 = unlimited) | 0 |
| `name` | Optional descriptive name | - |

## Creating Tokens

### Using the Admin UI

1. Navigate to the Admin UI at http://localhost:8080/admin/
2. Select the project or go to **Tokens** section
3. Click **Generate Token**
4. Configure duration and request limits
5. Copy the generated token (shown only once)

See [Admin UI Token Management](../admin/tokens.md) for detailed workflows.

### Using the CLI

```bash
# Generate token with default 24-hour expiration
gway manage token generate \
  --project-id <project-id> \
  --management-token $MANAGEMENT_TOKEN

# Generate token with custom duration (168 hours = 7 days)
gway manage token generate \
  --project-id <project-id> \
  --duration 168 \
  --management-token $MANAGEMENT_TOKEN

# Generate token with request limit
gway manage token generate \
  --project-id <project-id> \
  --duration 24 \
  --max-requests 1000 \
  --management-token $MANAGEMENT_TOKEN
```

### Using the API

```bash
# Generate a token
curl -X POST http://localhost:8080/manage/tokens \
  -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "project_id": "<project-id>",
    "duration_hours": 24,
    "max_requests": 1000
  }'

# Response includes the token (shown only once)
{
  "id": "token-uuid",
  "token": "sk-wt-xxxxxxxxxxxxxxxxxxxxxxxx",
  "project_id": "<project-id>",
  "expires_at": "2024-01-02T10:00:00Z",
  "max_requests": 1000,
  "request_count": 0,
  "is_active": true
}
```

> **Important**: The token value is only returned once at creation time. Store it securely.

## Client App Enrollment

A client app can get its own token per install through `POST /enroll`. The app needs no management token and no backend of its own. The endpoint exists only when `ENROLLMENT_KEY` is set.

```bash
# Server settings
ENROLLMENT_KEY=<random key, different from MANAGEMENT_TOKEN>
ENROLLMENT_PROJECT_ID=<project-id>
ENROLLMENT_TOKEN_MAX_REQUESTS=1000

# Enroll one install
curl -X POST http://localhost:8080/enroll \
  -H "Authorization: Bearer $ENROLLMENT_KEY"

# Response: 201 Created
{
  "id": "token-uuid",
  "token": "sk-...",
  "expires_at": "2024-01-31T10:00:00Z",
  "max_requests": 1000
}
```

The proxy does not read a request body. Project, lifetime and request limit come from the server settings only. See the [configuration reference](../getting-started/configuration.md#client-enrollment) for all settings and defaults.

| Status | Meaning | Counts against the limit | Audit event |
|--------|---------|--------------------------|-------------|
| 201 | Token created | Yes | Yes |
| 401 | Enrollment key missing or wrong | No | No |
| 403 | Enrollment project inactive | Yes | Yes |
| 404 | Enrollment project unknown | Yes | Yes |
| 429 | Enrollment limit used up | No | No |
| 500 | Enrollment project not readable, or token not generated or not stored | Yes | Yes |

Without `ENROLLMENT_KEY`, every request to `/enroll` gets 404 and no audit event. Audit events have the action `token.create` and the actor `enrollment`. The answers 401 and 429 appear only in the request log.

An install enrolls again when its token expires.

### Enrollment Limit

`ENROLLMENT_MAX_PER_HOUR` is one global limit for all installs. It allows a burst of that size and the same number per hour on average, so at most about twice that number in one hour. Each proxy process counts on its own, so replicas multiply the limit. A restart resets the count.

### Threat Model

The enrollment key ships inside the client app, and anyone can extract it from there. Whoever holds the key can do the following:

- Create tokens up to the enrollment limit. Each token is bounded by its expiry and by `ENROLLMENT_TOKEN_MAX_REQUESTS`, which has no default and must be set.
- Use up the enrollment limit. New installs then get 429 until the limit refills.

The key does not reveal the provider key. It gives no access to the management API. The proxy refuses to start when `ENROLLMENT_KEY` and `MANAGEMENT_TOKEN` are equal.

The proxy does not verify that a request comes from a genuine app or device.

To revoke one install, revoke its token by the `id` from the enrollment response, as described in [Individual Token Revocation](#individual-token-revocation). Revocation does not block the install from enrolling again with the key.

To rotate the key, set a new `ENROLLMENT_KEY`, restart the proxy and release a new version of the client app. App versions with the old key can no longer enroll. Tokens that already exist stay valid until they expire or are revoked.

## Using Tokens

Tokens are used to authenticate proxy requests:

```bash
# Use token to proxy a request to OpenAI
curl -X POST http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer sk-wt-your-token-here" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4o",
    "messages": [{"role": "user", "content": "Hello!"}]
  }'
```

### Token Validation

When a request is made, the proxy validates:

1. **Token exists** and is active
2. **Token not expired** (expiration time not passed)
3. **Project is active** (parent project not deactivated)
4. **Request limit not exceeded** (if max_requests is set)

If any validation fails, the request is rejected with an appropriate error.

## Listing Tokens

### Using the API

```bash
# List all tokens
curl -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  "http://localhost:8080/manage/tokens"

# List tokens for a specific project
curl -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  "http://localhost:8080/manage/tokens?project_id=<project-id>"

# List only active tokens
curl -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  "http://localhost:8080/manage/tokens?active_only=true"

# Combined filters
curl -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  "http://localhost:8080/manage/tokens?project_id=<project-id>&active_only=true"
```

### Query Parameters

| Parameter | Type | Description |
|-----------|------|-------------|
| `project_id` | string | Filter by project |
| `active_only` | bool | Only return active tokens |

## Getting Token Details

### Using the API

```bash
curl -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  "http://localhost:8080/manage/tokens/<token-id>"

# Response
{
  "id": "<token-id>",
  "project_id": "<project-id>",
  "expires_at": "2024-01-02T10:00:00Z",
  "max_requests": 1000,
  "request_count": 42,
  "cache_hit_count": 15,
  "is_active": true,
  "created_at": "2024-01-01T10:00:00Z"
}
```

### Token Fields

| Field | Description |
|-------|-------------|
| `id` | Unique token identifier |
| `project_id` | Parent project ID |
| `expires_at` | Token expiration timestamp |
| `max_requests` | Maximum allowed requests (0 = unlimited) |
| `request_count` | Current request count |
| `cache_hit_count` | Requests served from cache |
| `is_active` | Whether token is active |
| `created_at` | Token creation timestamp |

## Revoking Tokens

A revocation or a new request limit applies at once on the proxy process that handles it. It applies within 30 seconds on other proxy processes. A request that already runs continues.

A change of the provider key or of the project status also applies at once on the process that handles it. On other processes, `LLM_PROXY_API_KEY_CACHE_TTL` (default 30 seconds) sets the limit for provider keys, and `LLM_PROXY_ACTIVE_CACHE_TTL` (default 5 seconds) sets it for the project status.

### Individual Token Revocation

#### Using the API

```bash
# Revoke (soft delete) a single token
curl -X DELETE \
  -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  "http://localhost:8080/manage/tokens/<token-id>"

# Response
{
  "message": "Token revoked successfully"
}
```

### Bulk Token Revocation

Revoke all tokens for a project:

#### Using the API

```bash
# Revoke all tokens for a project
curl -X POST \
  -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  "http://localhost:8080/manage/projects/<project-id>/tokens/revoke"

# Response
{
  "revoked_count": 5,
  "already_revoked_count": 2,
  "total_tokens": 7
}
```

If a revocation fails, the server tries the other tokens and returns 500. The body then also contains `error` and `failed_count`. Repeat the request until it returns 200.

`PATCH /manage/projects/<project-id>` with `{"is_active": false, "revoke_tokens": true}` deactivates the project and revokes all its tokens. It also works if the project is already inactive. If a revocation fails, it returns 500. The other changes are then already saved. Repeat the same request.

> **Note**: Bulk revocation is useful when rotating API keys or decommissioning a project.

## Updating Tokens

### Using the API

```bash
# Reactivate a revoked token
curl -X PATCH \
  -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"is_active": true}' \
  "http://localhost:8080/manage/tokens/<token-id>"

# Deactivate a token (same as revoke but reversible)
curl -X PATCH \
  -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"is_active": false}' \
  "http://localhost:8080/manage/tokens/<token-id>"
```

## Token Security Best Practices

### 1. Use Short Lifetimes

Set appropriate token durations based on use case:

| Use Case | Recommended Duration |
|----------|---------------------|
| CI/CD pipelines | 1-4 hours |
| Development | 24 hours |
| Weekly batch jobs | 168 hours (7 days) |
| Long-running services | 720 hours (30 days) max |

### 2. Set Request Limits

Prevent abuse by setting appropriate request limits:

```bash
# Create token with 1000 request limit
gway manage token generate \
  --project-id <project-id> \
  --duration 24 \
  --max-requests 1000 \
  --management-token $MANAGEMENT_TOKEN
```

### 3. Never Share Tokens

- Store tokens in environment variables or secret managers
- Never commit tokens to version control
- Use different tokens for different environments

### 4. Monitor Token Usage

Check token usage through the Admin UI or API:

```bash
# Get token details including usage
curl -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  "http://localhost:8080/manage/tokens/<token-id>"

# Check request_count vs max_requests
```

### 5. Rotate Tokens Regularly

Implement token rotation in your deployment:

```bash
# 1. Generate new token
NEW_TOKEN=$(curl -s -X POST http://localhost:8080/manage/tokens \
  -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"project_id": "<project-id>", "duration_hours": 24}' \
  | jq -r '.token')

# 2. Update your application with new token
# 3. Revoke old token
curl -X DELETE \
  -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  "http://localhost:8080/manage/tokens/<old-token-id>"
```

### 6. Revoke Compromised Tokens Immediately

If a token is compromised:

```bash
# Immediately revoke the specific token
curl -X DELETE \
  -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  "http://localhost:8080/manage/tokens/<compromised-token-id>"

# Or revoke all tokens for the project if scope is uncertain
curl -X POST \
  -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  "http://localhost:8080/manage/projects/<project-id>/tokens/revoke"
```

## Integration with Projects

Tokens inherit behavior from their parent project:

### Project Deactivation

When a project is deactivated:
- All existing tokens for that project become unusable
- No new tokens can be generated for the project
- Tokens are NOT automatically revoked (can be reactivated when project is reactivated)

```bash
# Deactivate project
curl -X PATCH http://localhost:8080/manage/projects/<project-id> \
  -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"is_active": false}'
```

### Creating Tokens for Projects

Tokens can only be created for active projects:

```bash
# This will fail if project is inactive
curl -X POST http://localhost:8080/manage/tokens \
  -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"project_id": "<inactive-project-id>", "duration_hours": 24}'

# Response: 400 Bad Request
# {"error": "cannot generate tokens for inactive project"}
```

## Audit Trail

All token operations are logged for security:

- Token creation (actor, project, duration, limits)
- Token usage (obfuscated token ID, result)
- Token revocation (actor, reason)
- Bulk operations (project, count)

View audit logs via the Admin UI or directly in the audit log file.

See [Security Best Practices - Audit Logging](../deployment/security.md#audit-logging) for details.

## Troubleshooting

### Token Authentication Fails

**Error**: `401 Unauthorized`

**Causes**:
1. Token is expired - generate a new token
2. Token is revoked - check if accidentally revoked
3. Token value is incorrect - verify the token string
4. Project is deactivated - check project status

**Debug**:
```bash
# Check token status
curl -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  "http://localhost:8080/manage/tokens/<token-id>"
```

### Rate Limit Exceeded

**Error**: `429 Too Many Requests`

**Causes**:
1. Token `max_requests` limit reached
2. Global or IP rate limiting

**Solutions**:
1. Generate a new token with higher limit
2. Use multiple tokens for high-volume applications
3. Implement request batching

### Cannot Generate Token

**Error**: `400 Bad Request` - cannot generate tokens for inactive project

**Solution**: Activate the project first:
```bash
curl -X PATCH http://localhost:8080/manage/projects/<project-id> \
  -H "Authorization: Bearer $MANAGEMENT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"is_active": true}'
```

## Related Documentation

- [Admin UI Token Management](../admin/tokens.md)
- [CLI Reference - Token Commands](cli-reference.md#token-management)
- [Security Best Practices](../deployment/security.md)
- [Troubleshooting Guide](troubleshooting.md)
