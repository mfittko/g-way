# Proxy Package

## Purpose & Responsibilities

The `proxy` package implements a transparent HTTP reverse proxy for LLM APIs. It handles:

- Transparent request forwarding to upstream APIs (OpenAI, Anthropic, etc.)
- Token-based authentication and authorization
- Request validation and endpoint whitelisting
- HTTP response caching (in-memory and Redis backends)
- Server-Sent Events (SSE) streaming support
- Metadata extraction from responses
- Observability event publishing

## Architecture

```mermaid
graph LR
    subgraph Client
        C[Client Request]
    end
    
    subgraph Proxy["TransparentProxy"]
        V[Token Validation]
        PG[Project Guard]
        Cache[HTTP Cache]
        FWD[Forward to Upstream]
    end
    
    subgraph Upstream
        API[LLM API]
    end
    
    C --> V
    V --> PG
    PG --> Cache
    Cache -->|Miss| FWD
    Cache -->|Hit| C
    FWD --> API
    API --> Cache
    Cache --> C
```

## Request Flow

```mermaid
sequenceDiagram
    participant Client
    participant Proxy
    participant TokenValidator
    participant ProjectStore
    participant Cache
    participant Upstream

    Client->>Proxy: HTTP Request
    Proxy->>TokenValidator: Validate Token
    TokenValidator-->>Proxy: Project ID
    Proxy->>ProjectStore: Check Project Active
    ProjectStore-->>Proxy: Active Status
    Proxy->>Cache: Lookup
    alt Cache Hit
        Cache-->>Proxy: Cached Response
        Proxy-->>Client: Response
    else Cache Miss
        Proxy->>Upstream: Forward Request
        Upstream-->>Proxy: Response
        Proxy->>Cache: Store
        Proxy-->>Client: Response
    end
```

## Key Types & Interfaces

| Type | Description |
|------|-------------|
| `TransparentProxy` | Main proxy implementation with caching and metrics |
| `ProxyConfig` | Configuration for proxy behavior |
| `ProxyMetrics` | Runtime metrics (requests, errors, cache stats) |
| `TokenValidator` | Interface for token validation |
| `ProjectStore` | Interface for project data access |
| `AuditLogger` | Interface for audit event logging |

### Constructor Functions

| Function | Description |
|----------|-------------|
| `NewTransparentProxy` | Creates proxy with default logger |
| `NewTransparentProxyWithLogger` | Creates proxy with custom logger |
| `NewTransparentProxyWithObservability` | Creates proxy with event bus integration |

## Streaming Support (SSE)

The proxy fully supports Server-Sent Events for streaming responses:

- Automatic detection of streaming requests via `Accept: text/event-stream`
- Proper header handling for SSE (`Cache-Control: no-cache`)
- Configurable flush interval for real-time streaming
- Response capture for streaming with size limits

## HTTP Caching

```mermaid
graph TB
    subgraph Caching["Cache Layer"]
        CK[Cache Key Generator]
        IM[In-Memory Cache]
        RC[Redis Cache]
    end
    
    Request --> CK
    CK --> |Key| IM
    CK --> |Key| RC
    
    subgraph "Cache Key Components"
        M[Method]
        P[Path]
        Q[Query Params]
        ID[Project ID]
        U[Base URL]
        V[Vary Headers]
        B[Body Hash]
        L[Lifetime requested by the client]
    end
    
    M --> CK
    P --> CK
    Q --> CK
    ID --> CK
    U --> CK
    V --> CK
    B --> CK
    L --> CK
```

### Cache Backends

| Backend | Use Case | Configuration |
|---------|----------|---------------|
| In-Memory | Single instance, development | Default when `HTTPCacheEnabled: true` |
| Redis | Multi-instance, production | Set `RedisCacheURL` |

### Cache Metrics

The proxy exposes cache metrics via `Metrics()`:
- `CacheHits` - Responses served from cache
- `CacheMisses` - Responses fetched from upstream
- `CacheBypass` - Requests that bypassed cache
- `CacheStores` - Responses stored in cache

## Configuration

### Environment Variables

| Variable | Description |
|----------|-------------|
| `HTTP_CACHE_ENABLED` | Enable HTTP cache (`true`/`false`) |
| `HTTP_CACHE_BACKEND` | Cache backend (`redis` or in-memory) |
| `REDIS_ADDR` | Redis server address (shared with event bus) |
| `REDIS_DB` | Redis database number |
| `REDIS_CACHE_KEY_PREFIX` | Key prefix for Redis cache |

### ProxyConfig Options

| Field | Description | Default |
|-------|-------------|---------|
| `TargetBaseURL` | Upstream API base URL | Required |
| `AllowedEndpoints` | Whitelisted endpoint paths (exact, or with a `/*` suffix) | Empty: every path is denied |
| `AllowedMethods` | Whitelisted HTTP methods | Empty: every method is denied |
| `RequestTimeout` | Idle limit: a call ends when the client gets no response data for this time | `10m` |
| `ResponseHeaderTimeout` | Optional shorter limit for the upstream response header | `0`: no separate limit |
| `FlushInterval` | Streaming flush interval | `100ms` |
| `HTTPCacheEnabled` | Enable response caching | `false` |
| `EnforceProjectActive` | Require active project | `false` |
| `ProjectMetrics` | Add the request, token and cost metrics with the labels project, model, route, status, source and type, and add `stream_options.include_usage: true` to streamed chat completions that do not set it | `false` |
| `ModelPrices` | Entries that replace or add models of the built-in price list, in US dollars for one million tokens by model and token type | `nil` |
| `MaxRequestSize` | Maximum request body size in bytes. `0` or less means no limit | `0` |

## Testing Guidance

- Use `httptest.NewServer` to mock upstream APIs
- Implement `TokenValidator` and `ProjectStore` interfaces for mocking
- See `proxy_test.go` for comprehensive test patterns
- Use in-memory cache for unit tests

## Troubleshooting

### Common Issues

| Symptom | Cause | Solution |
|---------|-------|----------|
| 401 Unauthorized | Invalid or expired token | Check token format and validity |
| 403 Forbidden | Project inactive or origin not allowed | Verify project status and AllowedOrigins |
| 404 `endpoint_not_found` | Path not in the allowlist | Verify AllowedEndpoints |
| 413 `request_too_large` | Body larger than MaxRequestSize | Send a smaller body or raise `MAX_REQUEST_SIZE` |
| 502 Bad Gateway | Upstream API unreachable, or no header from an HTTP/2 upstream within ResponseHeaderTimeout | Check network and TargetBaseURL, and remove or raise `timeouts.response_header` |
| 503 `service_unavailable` | The database returned an error or did not answer during the check of the token or the project | Token check: read the field `error` in the server log. Project check: read `details.error` of the audit event `proxy_request` with the reason `service_unavailable`. See [Database Failures](../../docs/guides/troubleshooting.md#database-failures) |
| 504 `timeout` | No response data within RequestTimeout, or no header from an HTTP/1.1 upstream within ResponseHeaderTimeout | Raise `timeouts.request`, and remove or raise `timeouts.response_header` |
| Cache not working | Cache disabled or misconfigured | Verify HTTPCacheEnabled and backend config |

### Debug Headers

| Header | Description |
|--------|-------------|
| `X-Request-ID` | Unique request identifier |
| `X-Cache-Status` | Cache hit/miss/bypass status |
| `X-Cache-Debug` | Additional cache debug info |
| `X-Upstream-Response-Time` | Upstream response time in ms |

## Related Packages

| Package | Relationship |
|---------|--------------|
| [`server`](../server/README.md) | Uses proxy as handler for API requests |
| [`token`](../token/README.md) | Token validation interface |
| [`database`](../database/README.md) | Project and token storage |
| [`middleware`](../middleware/) | Observability middleware integration |
| [`eventbus`](../eventbus/README.md) | Event publishing for observability |
| [`audit`](../audit/README.md) | Audit logging integration |

## Files

| File | Description |
|------|-------------|
| `proxy.go` | Main TransparentProxy implementation |
| `interfaces.go` | Interface definitions and ProxyConfig |
| `cache.go` | In-memory cache implementation |
| `cache_redis.go` | Redis cache implementation |
| `cache_helpers.go` | Cache key generation and helpers |
| `cache_stats.go` | Cache statistics aggregation |
| `stream_capture.go` | Streaming response capture |
| `config_schema.go` | API configuration loading |
| `project_guard.go` | Project active status enforcement |