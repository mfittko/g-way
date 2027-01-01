---
title: Instrumentation
parent: Observability
nav_order: 1
---

# Instrumentation Middleware: Usage & Extension Guide

## Overview
The async instrumentation middleware provides non-blocking, streaming-capable instrumentation for all API calls handled by the LLM Proxy. It captures request/response metadata and emits events to a pluggable event bus for downstream processing (e.g., file, cloud, analytics).

**Note:** Instrumentation middleware and audit logging serve different purposes:
- **Instrumentation**: Captures API request/response metadata for observability and analytics
- **Audit Logging**: Records security-sensitive operations for compliance and investigations (see [Audit Events](#audit-events))

Both systems operate independently and can be configured separately.

## Event Bus & Dispatcher Architecture
- The async event bus handles all API instrumentation events. With `OBSERVABILITY_ENABLED=false`, the proxy writes no events.
- The event bus supports multiple subscribers (fan-out), batching, retry logic, and graceful shutdown.
- Both in-memory and Redis backends are available for local and distributed event delivery.
- Persistent event logging is handled by the dispatcher CLI or, with the in-memory bus only, by the `--file-event-log` flag on the server. Both write events to a JSONL file.
- Middleware captures and restores the request body for all events, and the event context is richer for diagnostics and debugging.

### Relationship to Audit Logging

The instrumentation event bus is separate from the audit logging system:

- **Event Bus**: Captures API request/response data for observability (instrumentation middleware)
- **Audit Logger**: Records security events directly to file/database (audit middleware)

Both systems can run simultaneously:
- Instrumentation events flow through the event bus to dispatchers
- Audit events are written directly to audit logs (file and/or database)
- No overlap in captured data - instrumentation focuses on API performance, audit focuses on security events

## Audit Events

The proxy emits audit events for security-sensitive operations:

### Proxy Request Audit Events
- **Project Inactive (403)**: When a request is denied due to inactive project status
  - Action: `proxy_request`, Result: `denied`, Reason: `project_inactive`
  - Includes: project ID, token ID, client IP, user agent, HTTP method, endpoint
- **Service Unavailable (503)**: When project status check fails due to database errors
  - Action: `proxy_request`, Result: `error`, Reason: `service_unavailable`
  - Includes: error details, project ID, request metadata

### Management API Audit Events
- **Project Lifecycle**: Create, update (including `is_active` changes), delete operations
- **Token Management**: Create, update, revoke (single and batch operations)
- All events include actor identification, request IDs, and operation metadata

Audit events are stored in the database and written to audit log files for compliance and security investigations.

For complete system observability, both should be enabled in production environments.

## Persistent Event Logging
- With Redis Streams, run the dispatcher CLI. It writes events to a file or sends them to other backends. Run it with its own `REDIS_CONSUMER_GROUP` if another dispatcher service runs, see [Multiple Dispatcher Services](#multiple-dispatcher-services-fan-out):

```sh
gway dispatcher --service file --endpoint ./data/events.jsonl
```

- With the in-memory bus, use the `--file-event-log` flag of the server. With another bus, the server refuses to start with this flag, because it would take events from the dispatcher:

```sh
LLM_PROXY_EVENT_BUS=in-memory gway server --file-event-log ./data/events.jsonl
```

The two files have different JSON formats. The dispatcher writes the [payload for external services](#event-format).

## Configuration Reference
- `OBSERVABILITY_ENABLED` (bool): Write an event with the prompt and the answer of each API call to the event bus (default: `true`). With `false`, the proxy writes no events.
- `OBSERVABILITY_BUFFER_SIZE` (int): Buffer size for event bus (default: 1000)
- `OBSERVABILITY_MAX_REQUEST_BODY_BYTES` (int64): Max bytes of request body captured into observability events (default: 65536). Does not affect proxying.
- `OBSERVABILITY_MAX_RESPONSE_BODY_BYTES` (int64): Max bytes of response body captured into observability events (default: 262144). A longer uncompressed event stream also keeps its last 16 KB. Does not affect proxying.
- `FILE_EVENT_LOG`: Path to the event log file of the server. Only for the in-memory bus, see [Persistent Event Logging](#persistent-event-logging).

## Hot-Path Performance Tuning (Non-Observability)
These settings primarily affect hot-path performance characteristics rather than core observability semantics:

- `LLM_PROXY_API_KEY_CACHE_TTL` (duration): TTL for per-project upstream API key cache (default: 30s).
- `LLM_PROXY_API_KEY_CACHE_MAX` (int): Max entries for per-project upstream API key cache (default: 10000).
- `OBSERVABILITY_MAX_RESPONSE_BODY_BYTES` (int64): Cap bytes captured from response bodies for observability events (also bounds OpenAI metadata extraction). Default: 262144. A longer uncompressed event stream also keeps its last 16 KB.

## How It Works
- The middleware wraps all proxy requests and responses.
- Captures request ID, method, path, status, duration, response headers, and the request and response bodies up to their capture limits.
- Captures the caller, the requested model and the number of image inputs (see [Identity, Model and Image Inputs](#identity-model-and-image-inputs)).
- Emits an event to the async event bus (in-memory or Redis). Only a request that the proxy sends to the provider publishes an event. An `OPTIONS` request, a cached answer and a request that the proxy refuses publish none, see [Order of the Checks](../guides/api-configuration.md#order-of-the-checks). An answer that ends in the middle, for example because the client leaves during a stream, also publishes an event, see [Incomplete Answers](#incomplete-answers).
- Event delivery is fully async, non-blocking, batched, and resilient to failures.

## Event Bus Backends
- **Redis Streams** (`redis-streams`): **Recommended for production**. Provides consumer groups, acknowledgment, at-least-once delivery, and crash recovery. See [Redis Streams Backend](#redis-streams-backend-recommended-for-production).
- **In-Memory** (`in-memory`): Fast, simple, for local/dev use. Single process only. No durability or delivery guarantees.
- **Custom**: Implement the `EventBus` interface for other backends (Kafka, HTTP, etc.).

## Event Schema Example
```go
// eventbus.Event
Event {
  LogID           int64
  RequestID       string
  Method          string
  Path            string
  Status          int
  Duration        time.Duration
  ResponseHeaders http.Header
  ResponseBody    []byte
  RequestBody     []byte
  ProjectID       string
  TokenID         string
  Model           string
  ImageInputs     int
  Incomplete      bool
}
```

### Identity, Model and Image Inputs

The file event log and the dispatcher metadata carry these fields under their snake case names:

| Event field | Output key | Meaning |
|---|---|---|
| `ProjectID` | `project_id` | Project of the caller |
| `TokenID` | `token_id` | Obfuscated token: the first 8 and the last 4 characters. The raw token never appears in an event. The management API and the admin UI mask tokens in other formats. |
| `Model` | `model` | Top-level `model` string of the request, cut to at most 256 bytes |
| `ImageInputs` | `image_inputs` | Number of image inputs in the request |
| `Incomplete` | `incomplete` | `true` when the answer ended in the middle, see [Incomplete Answers](#incomplete-answers) |

`ProjectID` and `TokenID` are set in every event, because the proxy knows both before it sends a request to the provider.

The proxy sets `Model` and `ImageInputs` for JSON POST requests to `/v1/chat/completions`, `/v1/responses` and `/v1/messages`. It reads the full request body, so both fields are also correct for a body that is longer than the capture limit. They do not depend on the response status. For another path, `Model` is empty and `ImageInputs` is 0. When `param_whitelist` lists the allowed models, only those models appear.

An image input is a content part of type `image_url` or `input_image` (OpenAI) or `image` (Anthropic) in the `content` arrays under `messages` and `input`. Images inside `tool_result` content count too.

### Incomplete Answers

An answer can end in the middle, for example because the client leaves, the provider ends the connection, or the idle limit ends the call. The event then has `incomplete: true`, the part of the answer that the proxy received, up to the capture limit, and the status that the provider sent, for example 200. The provider can charge for such a request.

- The usage of a stream is in its last chunk, so it is usually missing. Helicone and Lunary then get no token counts from the proxy, so their totals can be below the bill of the provider.
- Helicone gets the mark as `meta.incomplete` with the value `"true"`. An incomplete JSON answer has no readable object, so Helicone gets an empty one. The plugin sends no event without any response body.
- A client that closes the connection right after `data: [DONE]` can also cause `incomplete: true`. The event then has the full answer and its usage.
- If the proxy wants to cache an answer that is no stream, and this answer ends in the middle, the event has no response body.
- A long answer that is only cut at the capture limit is complete and has `incomplete: false`.
- An answer without a length and without chunks over HTTP/1 ends with its connection. The proxy cannot see that such an answer is incomplete. Exception: the proxy detects the cut of a gzip answer that it decompresses, unless the body has no byte.

### Token Usage

The transformer output for the completions, chat completions and threads paths has a `token_usage` object:

| Key | Meaning | Set by |
|---|---|---|
| `prompt_tokens` | All input tokens, cached ones included | provider or estimate |
| `completion_tokens` | Output tokens | provider or estimate |
| `total_tokens` | Sum of the two | provider or estimate |
| `cached_tokens` | Input tokens read from the OpenAI prompt cache | provider |
| `estimated` | `true` when tiktoken counted the tokens. The key is absent for provider counts. | estimate |

Other keys of the provider's usage object, such as `prompt_tokens_details`, stay in `token_usage`. The dispatcher payload field `TokensUsage` holds provider counts only: `Prompt`, `Completion` and `Cached`. It is absent for an estimate. For a streamed response, the payload output is the merged completion and holds the provider's object under `usage`.

A stream without `data: [DONE]` and without reported usage has no `token_usage`, because the answer can be incomplete.

### Usage of Streamed Chat Completions

OpenAI reports the usage of a stream only when the request sets `stream_options.include_usage: true`. With observability enabled, `ENABLE_PROJECT_METRICS=true` or [traces](#traces) on, the proxy adds this option to a `/v1/chat/completions` request with `"stream": true` that does not set `include_usage`. The client then receives one more chunk with empty `choices` before `data: [DONE]`, which the OpenAI SDKs accept. An explicit `include_usage: false` stays. For a complete stream, the file event log of the server then has an estimate in `token_usage`, and the dispatcher payload has no token counts. `RequestBody` in the event shows the body that the client sent.

The usage is in the last chunk of a stream. When an uncompressed event stream is longer than the response capture limit, the event also keeps the last 16 KB of the stream. If bytes between the two parts were dropped, the SSE comment line `: response truncated by llm-proxy` marks the gap. The merged output of such a stream has the provider's usage, but it lacks the text of the dropped middle. A stream that stays compressed, for example on a path that keeps its encoding such as `/v1/messages`, has no such tail. If it is longer than the capture limit, it loses its usage.

## Example: Enabling Persistent Logging in Docker
`FILE_EVENT_LOG` needs the in-memory bus:

```sh
docker run -d \
  -e LLM_PROXY_EVENT_BUS=in-memory \
  -e FILE_EVENT_LOG=./data/events.jsonl \
  ...
```

## Extending the Middleware
- **Custom Event Schema**: Extend `eventbus.Event` or create your own struct. Update the middleware to emit your custom event type.
- **New Event Bus Backends**: Implement the `EventBus` interface (see `internal/eventbus/eventbus.go`). Plug in your backend (e.g., Redis, Kafka, HTTP, etc.).
- **New Consumers/Dispatchers**: Write a dispatcher that subscribes to the event bus and delivers events to your backend (file, cloud, analytics, etc.).

## Example: Custom EventBus Backend
```go
type MyEventBus struct { /* ... */ }
func (b *MyEventBus) Publish(ctx context.Context, evt eventbus.Event) { /* ... */ }
func (b *MyEventBus) Subscribe() <-chan eventbus.Event { /* ... */ }
```

## Dispatcher CLI Commands

The LLM Proxy now includes a powerful, pluggable dispatcher system for sending observability events to external services. The dispatcher supports multiple backends and can be run as a separate service.

### Available Backends

- **file**: Write events to JSONL file
- **lunary**: Send events to Lunary.ai platform
- **helicone**: Send events to Helicone platform

### Basic Usage

```bash
# File output
gway dispatcher --service file --endpoint events.jsonl

# Lunary integration
gway dispatcher --service lunary --api-key $LUNARY_API_KEY

# Helicone integration  
gway dispatcher --service helicone --api-key $HELICONE_API_KEY

# Custom endpoint for Lunary
gway dispatcher --service lunary --api-key $LUNARY_API_KEY --endpoint https://custom.lunary.ai/v1/runs/ingest
```

### Configuration Options

| Flag | Default | Description |
|------|---------|-------------|
| `--service` | `file` | Backend service (file, lunary, helicone) |
| `--endpoint` | service-specific | API endpoint or file path |
| `--api-key` | - | API key for external services |
| `--buffer` | `1000` | Event bus buffer size |
| `--batch-size` | `100` | Events in each write of the file service. It applies only to this service. |
| `--detach` | `false` | Run in background (daemon mode) |

### Environment Variables

- `LLM_PROXY_API_KEY`: API key for the selected service
- `LLM_PROXY_ENDPOINT`: Default endpoint URL

### Event Format

The dispatcher transforms internal events into a rich format suitable for external services:

```json
{
  "type": "llm",
  "event": "start",
  "runId": "550e8400-e29b-41d4-a716-446655440000",
  "timestamp": "2023-12-01T10:00:00Z",
  "input": {"model": "gpt-4", "messages": [...]},
  "output": {"choices": [...]},
  "metadata": {
    "method": "POST",
    "path": "/v1/chat/completions", 
    "status": 200,
    "duration_ms": 1234,
    "request_id": "req-123",
    "project_id": "7c9e6679-7425-40de-944b-e07fc1f90ae7",
    "token_id": "sk-abcde...wxyz",
    "model": "gpt-4",
    "image_inputs": 0,
    "incomplete": false
  }
}
```

With Redis Streams, `timestamp` is the time at which the proxy published the event. With the in-memory bus, it is the time at which the dispatcher handled it.

### Advanced Features

- **Automatic Retry**: Exponential backoff for failed requests
- **Batching**: The file service writes batches of `--batch-size` events. Lunary and Helicone get one event in each request, with up to 20 requests at the same time.
- **Graceful Shutdown**: SIGINT/SIGTERM handling. With Redis Streams, events that wait for the backend stay in Redis for the next start.
- **Extensible**: Easy to add new backends

## Helicone Manual Logger Integration

The Helicone dispatcher plugin transforms LLM Proxy events into Helicone's [Manual Logger format](https://docs.helicone.ai/features/advanced-usage/custom-models). This enables detailed cost tracking, analytics, and monitoring of custom model endpoints through Helicone.

### Payload Mapping Details

Our implementation maps LLM Proxy events to the Helicone Manual Logger format as follows:

```json
{
  "providerRequest": {
    "url": "/v1/chat/completions",
    "json": { "model": "gpt-4", "messages": [...] },
    "meta": {
      "Helicone-Provider": "openai",
      "Helicone-User-Id": "user-123",
      "request_id": "req-456",
      "provider": "openai"
    }
  },
  "providerResponse": {
    "status": 200,
    "headers": {},
    "json": { "choices": [...], "usage": {...} },
    "base64": "..." // for non-JSON responses
  },
  "timing": {
    "startTime": { "seconds": 1640995200, "milliseconds": 0 },
    "endTime": { "seconds": 1640995201, "milliseconds": 250 }
  }
}
```

### Key Features

**Provider Detection**: Automatically sets `Helicone-Provider` header to prevent categorization as "CUSTOM" model, enabling proper cost calculation.

**Usage Injection**: Injects token counts into the response JSON only when the provider reported them and the response JSON has no `usage` object. Estimated counts are never injected. When the provider reported cached tokens, the plugin adds them as `prompt_tokens_details.cached_tokens`:
```json
{
  "usage": {
    "prompt_tokens": 10,
    "completion_tokens": 25,
    "total_tokens": 35,
    "prompt_tokens_details": { "cached_tokens": 8 }
  }
}
```

**Request ID Propagation**: Preserves `request_id` from middleware context for correlation.

**Non-JSON Response Handling**: For binary or non-JSON responses:
- Sets `providerResponse.json` to empty object with explanatory note
- Includes `base64` field for binary data when available

**Metadata Enrichment**: Forwards relevant metadata fields and user properties to Helicone headers.

### Configuration

```bash
# Basic usage
gway dispatcher --service helicone --api-key $HELICONE_API_KEY

# Custom endpoint (e.g., for EU region)
gway dispatcher --service helicone \
  --api-key $HELICONE_API_KEY \
  --endpoint https://eu.api.helicone.ai/custom/v1/log
```

### References

- [Helicone Manual Logger Documentation](https://docs.helicone.ai/features/advanced-usage/custom-models)
- [Implementation](https://github.com/mfittko/gway/blob/main/internal/dispatcher/plugins/helicone.go): `heliconePayloadFromEvent` function
- [Tests](https://github.com/mfittko/gway/blob/main/internal/dispatcher/plugins/helicone_payload_test.go): Payload transformation examples

## HTTP Response Caching Integration

The proxy includes HTTP response caching that integrates with the instrumentation and observability system. Caching behavior affects both response headers and event publishing.

### Cache Response Headers

When caching is enabled (`HTTP_CACHE_ENABLED=true`), the proxy adds observability headers to responses:

- **`X-PROXY-CACHE`**: Indicates cache result. A miss has this header only when the proxy stores the response before it sends the headers, so a stream from the upstream has none
  - `hit`: Response served from cache
  - `conditional-hit`: Conditional request (e.g., `If-None-Match`) resulted in 304
  - `bypass`: A cached response exists, but its `Cache-Control` does not permit its use for this request
  - `stored`: Response fetched from upstream and stored
- **`X-PROXY-CACHE-KEY`**: The cache key used for the request (useful for debugging cache behavior). Sent only together with `X-PROXY-CACHE`
- **`Cache-Status`**: Standard HTTP cache status header
  - `hit`: Cache hit, response served from cache
  - `miss`: Cache miss, response fetched from upstream
  - `bypass`: A cached response exists, but its `Cache-Control` does not permit its use for this request
  - `stored`: Response was stored in cache after fetch
  - `conditional-hit`: Conditional request (e.g., `If-None-Match`) resulted in 304

### Cache Metrics

The proxy keeps lightweight, provider-agnostic counters to assess cache effectiveness:

- `cache_hits_total`: Number of requests served from cache (including conditional hits)
- `cache_misses_total`: Number of requests that missed the cache
- `cache_bypass_total`: Number of requests for which a cached response exists, but its `Cache-Control` does not permit its use
- `cache_store_total`: Number of responses stored in cache after upstream fetch

Notes:
- Counters are in-memory and surfaced via the existing metrics endpoint when enabled.
- No external metrics provider is required; Prometheus export is optional and not a core dependency.

### Event Bus Behavior with Caching

The caching system integrates with the instrumentation middleware to optimize performance:

- **Cache Hits**: Events are **not published** to the event bus for cache hits (including conditional hits). This prevents duplicate instrumentation data and reduces event bus load.
- **Cache Misses and Stores**: Events **are published** normally when responses are fetched from upstream, whether they get cached or not.

This behavior ensures that:
- Each unique API call is instrumented exactly once (when first fetched)
- Cache performance doesn't impact event bus throughput
- Downstream analytics systems receive clean, non-duplicated data

### Example Headers

```http
# Cache hit response
HTTP/1.1 200 OK
X-PROXY-CACHE: hit
X-PROXY-CACHE-KEY: <hash>|<project ID>|<hash>
Cache-Status: hit
Content-Type: application/json

# Cache miss response
HTTP/1.1 200 OK
X-PROXY-CACHE: stored
X-PROXY-CACHE-KEY: <hash>|<project ID>|<hash>|body=<hash>|ttl=max=<seconds>
Cache-Status: stored
Content-Type: application/json
```

### Debugging Cache Behavior

Use the benchmark tool with `--debug` flag to inspect cache headers:

```bash
gway benchmark \
  --base-url "http://localhost:8080" \
  --endpoint "/v1/chat/completions" \
  --token "$PROXY_TOKEN" \
  --requests 10 --concurrency 1 \
  --cache \
  --debug \
  --json '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"test"}]}'
```

This will show sample responses with all headers, making it easy to verify cache behavior.

## Prometheus Metrics Endpoint

The proxy provides an additional Prometheus-compatible metrics endpoint for monitoring and alerting. This endpoint complements the existing JSON metrics endpoint without replacing it.

### Endpoints

- **`/metrics`**: Provider-agnostic JSON metrics (default format)
- **`/metrics/prometheus`**: Prometheus text exposition format

Both endpoints are enabled when `ENABLE_METRICS=true` (default).

Both endpoints are available when `ENABLE_METRICS=true` (default).

### Available Metrics

The Prometheus endpoint exposes the following metrics:

#### Application Metrics

| Metric | Type | Description |
|--------|------|-------------|
| `llm_proxy_uptime_seconds` | gauge | Time since the server started |
| `llm_proxy_requests_total` | counter | Total number of proxy requests |
| `llm_proxy_errors_total` | counter | Total number of proxy errors |
| `llm_proxy_cache_hits_total` | counter | Total number of cache hits |
| `llm_proxy_cache_misses_total` | counter | Total number of cache misses |
| `llm_proxy_cache_bypass_total` | counter | Total number of cache bypasses |
| `llm_proxy_cache_stores_total` | counter | Total number of cache stores |

`llm_proxy_requests_total` counts every request to `/v1/` once, including streams, cache hits, denied requests and failed connections. `llm_proxy_errors_total` counts the answers with a status of 400 or above and the answers with the status `broken`.

#### Request Metrics by Project and Model

`ENABLE_PROJECT_METRICS=true` adds these metrics to `/metrics/prometheus`. The default is `false`. The Helm chart sets `true` when `metrics.enabled` is true. The page has no login, and these metrics show project IDs, project names and model names. Do not publish the page.

| Metric | Type | Labels | Description |
|--------|------|--------|-------------|
| `llm_proxy_api_requests_total` | counter | `project`, `model`, `route`, `status`, `source` | Requests to `/v1/` |
| `llm_proxy_request_duration_seconds` | histogram | `model`, `route` | Time from the request to the last byte or the abort, only for answers of the provider |
| `llm_proxy_time_to_first_byte_seconds` | histogram | `model`, `route` | Time from the request to the first body byte, or to the header of an answer without a body. Only for answers of the provider |
| `llm_proxy_requests_running` | gauge | none | Requests in progress |
| `llm_proxy_tokens_total` | counter | `project`, `model`, `type` | Tokens that the provider reported |
| `llm_proxy_responses_without_usage_total` | counter | `project` | Provider answers with a 2xx status and without token counts to `POST` requests to `/v1/chat/completions`, `/v1/completions`, `/v1/embeddings` and `/v1/responses`, and all 2xx provider answers of `/v1/messages`. Other paths do not count |
| `llm_proxy_estimated_cost_usd_total` | counter | `project`, `model` | [Estimated cost](#estimated-cost) of the reported tokens in US dollars |
| `llm_proxy_responses_without_price_total` | counter | `model` | Answers with token counts that add no cost, because the model or one of their token types has no price |
| `llm_proxy_model_prices_timestamp_seconds` | gauge | none | Date of the built-in price list as a Unix time |
| `llm_proxy_project_info` | gauge | `project`, `name` | Always 1, one series for each project in the database. The proxy reads the names at each scrape. If the database returns an error or does not answer within 2 seconds, the page has all other metrics and the log has an error |

| Label | Values |
|-------|--------|
| `project` | The project ID. `none` when the proxy refuses the request before or during the token check, for example for an unknown token. A token at its limit can have both values. Also `none` for a CORS preflight (`OPTIONS`), which the proxy answers itself without a token check. |
| `name` | The current name of the project. Two projects can have the same name. |
| `model` | The requested model name, after the provider answered it with a 2xx status once since the start. Every other name is `other`. The proxy keeps at most 100 names. `none` when the proxy did not read a model, for example for a cache hit. |
| `route` | The matching entry of `allowed_endpoints`, for example `/v1/files/*`. `other` for a denied path. |
| `status` | The HTTP status code. `broken` when the provider or the proxy ends an answer in the middle, for example at the idle limit or when the request body does not arrive within `REQUEST_TIMEOUT`. `canceled` when the client does, or when a client with a complete request body stops reading until the idle limit ends the answer. A cached answer always keeps its HTTP status. A client that leaves before the answer header has the value `408` with the source `proxy`, and the request counts in `llm_proxy_errors_total`. |
| `source` | Who answered: `provider`, `proxy` or `cache`. |
| `type` | `input`, `cached_input`, `cache_write` or `output`. The types do not overlap, so their sum is the total. `output` includes reasoning tokens. |

The proxy reads the model of `POST` requests to `/v1/chat/completions`, `/v1/completions`, `/v1/embeddings`, `/v1/responses` and `/v1/messages`.

The proxy reads the token counts from the answers to `POST` requests to the first four of these paths. The counts need no observability, event bus or dispatcher, and they contain no estimates. These rules apply:

- A cache hit and an answer with an error status add no tokens.
- An answer without usage counts in `llm_proxy_responses_without_usage_total`. Examples are a stream that ends before its usage arrives, and a stream with `include_usage: false`. Every 2xx answer of `/v1/messages` counts there too, because the proxy does not read its usage.
- The proxy searches the last 16 KB of an answer. In an answer of `/v1/responses`, the `metadata` of the client follows the usage. Very large metadata in a non-Latin script can push the usage out of this range, and the answer then counts as an answer without usage.
- With `ENABLE_PROJECT_METRICS=true`, the proxy adds `stream_options.include_usage: true` to a streamed chat completion that does not set it, also when observability is off. The client then receives [one more chunk](#usage-of-streamed-chat-completions).
- For the four paths, the proxy removes `Accept-Encoding` from the request, with any value of `ENABLE_PROJECT_METRICS`. The client receives an uncompressed answer. The provider can still send gzip to the proxy.

#### Estimated Cost

The proxy multiplies the reported tokens of an answer by the prices of the requested model. The prices are US dollars for one million tokens. The number is an estimate, and the invoice of the provider can differ.

The built-in price list `internal/proxy/model_prices.json` holds the chat, embedding and responses models of OpenAI and Anthropic. It has no completion models of OpenAI, because LiteLLM lists `gpt-3.5-turbo-instruct`, `babbage-002` and `davinci-002` under another provider name. These models need an override. The list comes from [`model_prices_and_context_window.json`](https://github.com/BerriAI/litellm/blob/main/model_prices_and_context_window.json) of LiteLLM (MIT license). The file names the upstream commit and its date. `make update-model-prices` updates it before [each release](../release-process.md#1-prepare-the-release), and the proxy itself downloads no prices.

`MODEL_PRICES` overrides or adds single models, for example to correct a price between two releases or to add a fine-tuned model:

```bash
MODEL_PRICES='{"gpt-6-luna": {"input": 0.10, "cached_input": 0.01, "cache_write": 0.125, "output": 0.50}}'
```

- An override replaces the whole entry of the model. `input` is required. An answer with a token type that is missing in the entry adds no cost.
- The server does not start with an invalid value, also when `ENABLE_PROJECT_METRICS` is `false`. The error names the model and the key.
- In the Helm chart, set `metrics.modelPrices`. A value in `env.MODEL_PRICES` wins.

These rules apply to the calculation:

- An exact model name wins. For a name without its own entry, the proxy removes a date suffix such as `-2026-12-01` and looks again. An override of `gpt-4o` therefore does not change `gpt-4o-2024-08-06`, which has its own entry in the built-in list. Override the dated name too.
- If the model or one token type of the answer has no price, the whole answer adds no cost and counts in `llm_proxy_responses_without_price_total`.
- A new price counts from the restart on. It does not change past cost.
- The estimate uses the standard price. It leaves out service tiers, batch prices, the higher price above 272,000 input tokens, the 12-hour cache write price, audio tokens, regional surcharges, tool fees and the cost of aborted streams. Answers of `/v1/messages` add no cost, because the proxy does not read their usage.
- The project is the smallest unit. Use one project for each app to see the cost of each app.

#### Go Runtime Metrics

| Metric | Type | Description |
|--------|------|-------------|
| `llm_proxy_goroutines` | gauge | Number of goroutines currently running |
| `llm_proxy_memory_heap_alloc_bytes` | gauge | Number of heap bytes allocated and currently in use |
| `llm_proxy_memory_heap_sys_bytes` | gauge | Number of heap bytes obtained from the OS |
| `llm_proxy_memory_heap_idle_bytes` | gauge | Number of heap bytes waiting to be used |
| `llm_proxy_memory_heap_inuse_bytes` | gauge | Number of heap bytes that are in use |
| `llm_proxy_memory_heap_released_bytes` | gauge | Number of heap bytes released to the OS |
| `llm_proxy_memory_total_alloc_bytes` | counter | Total number of bytes allocated (cumulative) |
| `llm_proxy_memory_sys_bytes` | gauge | Total number of bytes obtained from the OS |
| `llm_proxy_memory_mallocs_total` | counter | Total number of malloc operations |
| `llm_proxy_memory_frees_total` | counter | Total number of free operations |
| `llm_proxy_gc_runs_total` | counter | Total number of GC runs |
| `llm_proxy_gc_pause_total_seconds` | counter | Total GC pause time in seconds |
| `llm_proxy_gc_next_bytes` | gauge | Target heap size for next GC cycle |

### Example Output

```
# HELP llm_proxy_uptime_seconds Time since the server started
# TYPE llm_proxy_uptime_seconds gauge
llm_proxy_uptime_seconds 3542.12
# HELP llm_proxy_requests_total Total number of proxy requests
# TYPE llm_proxy_requests_total counter
llm_proxy_requests_total 1523
# HELP llm_proxy_errors_total Total number of proxy errors
# TYPE llm_proxy_errors_total counter
llm_proxy_errors_total 12
# HELP llm_proxy_cache_hits_total Total number of cache hits
# TYPE llm_proxy_cache_hits_total counter
llm_proxy_cache_hits_total 842
# HELP llm_proxy_cache_misses_total Total number of cache misses
# TYPE llm_proxy_cache_misses_total counter
llm_proxy_cache_misses_total 681
# HELP llm_proxy_cache_bypass_total Total number of cache bypasses
# TYPE llm_proxy_cache_bypass_total counter
llm_proxy_cache_bypass_total 0
# HELP llm_proxy_cache_stores_total Total number of cache stores
# TYPE llm_proxy_cache_stores_total counter
llm_proxy_cache_stores_total 681
# HELP llm_proxy_goroutines Number of goroutines currently running
# TYPE llm_proxy_goroutines gauge
llm_proxy_goroutines 12
# HELP llm_proxy_memory_heap_alloc_bytes Number of heap bytes allocated and currently in use
# TYPE llm_proxy_memory_heap_alloc_bytes gauge
llm_proxy_memory_heap_alloc_bytes 2097152
# HELP llm_proxy_memory_total_alloc_bytes Total number of bytes allocated (cumulative)
# TYPE llm_proxy_memory_total_alloc_bytes counter
llm_proxy_memory_total_alloc_bytes 104857600
# HELP llm_proxy_gc_runs_total Total number of GC runs
# TYPE llm_proxy_gc_runs_total counter
llm_proxy_gc_runs_total 42
```

### Prometheus Scrape Configuration

Add the following to your Prometheus configuration:

```yaml
scrape_configs:
  - job_name: 'llm-proxy'
    static_configs:
      - targets: ['localhost:8080']
    metrics_path: '/metrics/prometheus'
    scrape_interval: 15s
```

This static target fits only a single instance. With more than one replica, Prometheus needs one target for each pod. For Kubernetes, see [Monitoring](../deployment/helm.md#without-the-prometheus-operator).

### Example Queries

```promql
# Request rate (per second)
sum(rate(llm_proxy_requests_total[5m]))

# Error rate
sum(rate(llm_proxy_errors_total[5m])) / sum(rate(llm_proxy_requests_total[5m]))

# Cache hit ratio
sum(rate(llm_proxy_cache_hits_total[5m])) / (sum(rate(llm_proxy_cache_hits_total[5m])) + sum(rate(llm_proxy_cache_misses_total[5m])))

# Requests per second by project and model (needs ENABLE_PROJECT_METRICS)
sum by (project, model) (rate(llm_proxy_api_requests_total[5m]))

# Tokens of the last day by project, model and type (needs ENABLE_PROJECT_METRICS)
sum by (project, model, type) (increase(llm_proxy_tokens_total[1d]))

# Estimated cost of the last day in US dollars by project (needs ENABLE_PROJECT_METRICS)
sum by (project) (increase(llm_proxy_estimated_cost_usd_total[1d]))

# 95th percentile of the time to the first byte by model (needs ENABLE_PROJECT_METRICS)
histogram_quantile(0.95, sum by (le, model) (rate(llm_proxy_time_to_first_byte_seconds_bucket[5m])))

# Total uptime in hours
llm_proxy_uptime_seconds / 3600

# Memory usage trend
rate(llm_proxy_memory_total_alloc_bytes[5m])

# Heap allocation
llm_proxy_memory_heap_alloc_bytes

# GC frequency
rate(llm_proxy_gc_runs_total[5m])

# Active goroutines
llm_proxy_goroutines
```

### Testing

```bash
# Check Prometheus metrics
curl http://localhost:8080/metrics/prometheus

# Compare with JSON format
curl http://localhost:8080/metrics | jq .
```

### Grafana Dashboard

A ready-to-import Grafana dashboard is available for visualizing LLM Proxy metrics:

- **Dashboard JSON**: [`deploy/helm/llm-proxy/dashboards/llm-proxy.json`](../../deploy/helm/llm-proxy/dashboards/llm-proxy.json)
- **Documentation**: See the [dashboards README](../../deploy/helm/llm-proxy/dashboards/README.md) for import instructions

The dashboard includes panels for:
- Request rate, error rate, and uptime
- Usage and estimated cost by project and model
- Latency by model, errors by status and requests that the provider refuses
- Cache performance (hits, misses, bypass, stores)
- Memory usage and Go runtime metrics
- Garbage collection statistics

Import the dashboard into Grafana and configure it to use your Prometheus datasource. For Kubernetes, [Monitoring](../deployment/helm.md#monitoring) describes the full setup with the alert rules and the supported versions.

### Notes

- By default, the Prometheus endpoint is lightweight and has no external dependencies. With `ENABLE_PROJECT_METRICS=true`, each scrape reads the project names from the database and waits at most 2 seconds for them
- Metrics are in-memory and reset on server restart
- Both JSON and Prometheus endpoints can be used simultaneously
- No secrets are exposed in metrics output

## Traces

The proxy can send traces to any collector or backend that accepts OTLP over HTTP, for example an OpenTelemetry Collector or Grafana Tempo. A trace shows for one request whether the time was spent in the proxy or at the provider. The traces need no project metrics, event bus or dispatcher.

### Setup

Set the address of the collector with its scheme and restart the proxy. The port for OTLP over HTTP is 4318 by convention. Each endpoint must be an `http` or `https` URL with a host. With any other value, for example `collector:4318`, the proxy logs an error and sends no traces.

```bash
OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector:4318
OTEL_TRACES_SAMPLER=always_on
# Only if the collector needs a login. A space in a value is %20.
OTEL_EXPORTER_OTLP_HEADERS="authorization=Basic%20<credentials>"
```

In Kubernetes, use the [`otel` values of the Helm chart](../deployment/helm.md#traces).

The OpenTelemetry SDK reads the [standard variables](https://opentelemetry.io/docs/specs/otel/configuration/sdk-environment-variables/). The most important ones are:

| Variable | Default | Description |
|----------|---------|-------------|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | empty | Address of the collector. The proxy adds `/v1/traces`. |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | empty | Full address for the traces, used without a change. It wins over `OTEL_EXPORTER_OTLP_ENDPOINT`. |
| `OTEL_EXPORTER_OTLP_HEADERS` | empty | Headers for the collector in the form `name=value,name=value` |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | `parentbased_always_on` | See [Sampling](#sampling). The Helm chart sets `always_on`. |
| `OTEL_SERVICE_NAME` | `llm-proxy` | Name of the service in the backend. The Helm chart sets the full name of the release. |
| `OTEL_RESOURCE_ATTRIBUTES` | empty | More attributes in the form `name=value,name=value`. The proxy sets `service.instance.id` to its host name, which is the pod name in Kubernetes. A value in this variable wins. |

Without one of the two endpoints, the proxy sends no traces, and its log lines have no `trace_id`. To turn the traces off, remove the endpoint. The Go SDK does not support these two variables:

- `OTEL_SDK_DISABLED` has no effect.
- `OTEL_TRACES_EXPORTER` has no effect, also with the value `none`.

The proxy does not support OTLP over gRPC, which uses port 4317 by convention.

A slow or missing collector does not delay requests. The proxy keeps up to 2048 waiting spans and drops new ones when this queue is full. A failed export writes the log line `OpenTelemetry error` with the answer of the collector and without the configured headers. When the proxy stops, it waits up to 5 seconds for the last export. A crash loses the waiting spans and the spans of running streams.

With traces on, the proxy adds `stream_options.include_usage: true` to a streamed chat completion that does not set it. The client then receives [one more chunk](#usage-of-streamed-chat-completions).

### Spans

Each request to `/v1/` has one request span. A request that reaches the provider also has a provider span inside of it. The time of the request span outside the provider span is the time in the proxy.

| Span | Kind | End |
|------|------|-----|
| `POST /v1/chat/completions`: method and matching entry of `allowed_endpoints` | server | The last byte to the client, or the abort |
| `chat gpt-4o`: operation and model. For a path without a model, the name is the one of the request span. | client | The last byte from the provider, or the abort |

| Attribute of the request span | Value |
|-------------------------------|-------|
| `http.request.method` | The method. `_OTHER` for a method that is not allowed. |
| `http.route` | As the label [`route`](#request-metrics-by-project-and-model). `other` for a denied path. |
| `http.response.status_code` | The status that the client received |
| `llm_proxy.project.id` | The project ID. Missing when the proxy refuses the request before or during the token check. |
| `llm_proxy.source` | Who answered: `provider`, `proxy` or `cache` |
| `llm_proxy.request.id` | The request ID, which is also in the log lines and events. Missing when the declared length of the body is above `MAX_REQUEST_SIZE`. |
| `llm_proxy.client_aborted` | `true` when the client left before the end, or when a client with a complete request body stopped reading until the idle limit ended the answer. A cached answer can also have it when the request body does not arrive within `REQUEST_TIMEOUT`. Otherwise missing. |

| Attribute of the provider span | Value |
|--------------------------------|-------|
| `gen_ai.operation.name` | `chat`, `text_completion` or `embeddings`. Missing for other paths. |
| `gen_ai.provider.name` | Name of the provider in `api_providers.yaml` |
| `gen_ai.request.model` | As the label [`model`](#request-metrics-by-project-and-model). `other` for a name that the provider did not accept yet. |
| `gen_ai.usage.input_tokens` | All input tokens, cached ones included |
| `gen_ai.usage.cache_read.input_tokens`, `gen_ai.usage.cache_write.input_tokens` | The input tokens that the provider read from its cache or wrote to it |
| `gen_ai.usage.output_tokens` | Output tokens, reasoning tokens included |
| `http.response.status_code` | The status of the provider. Missing without an answer. |

The token counts follow the rules of the [project metrics](#request-metrics-by-project-and-model). A count of 0 is missing. The OpenTelemetry conventions for generative AI have the status Development, so the `gen_ai` names can change in a later version.

- The provider span has the status Error when the provider answers with 400 or above, does not answer, or ends the answer in the middle.
- The request span has the status Error for a 5xx status and for an answer that the provider or the proxy ends in the middle.
- An abort of the client alone does not set the status Error. The usage is then missing, because the provider does not report it.
- When the client leaves before the provider answers, the request span has `llm_proxy.client_aborted` and the status code of the answer of the proxy, for example 400, 401, 408, 502 or 503. A 5xx answer still sets the status Error.
- For an answer that ends in the middle, both spans have an event with the text `net/http: abort Handler`. The proxy ends such a request in this way. It is no crash.

A span never contains a prompt, an answer, a provider key, a proxy token, the raw path, the query or the address of the client. There is no setting to add them.

### Trace Headers

| Header | From the client | To the provider |
|--------|-----------------|-----------------|
| `traceparent` | Continues the trace of the client when traces are on. Otherwise ignored. | Removed |
| `tracestate` | Ignored | Removed |
| `baggage` | Ignored. It never enters a span, a label or a log line. | Removed |

A request without a valid `traceparent` starts a new trace. The provider receives no trace context, also when traces are on.

### Sampling

| `OTEL_TRACES_SAMPLER` | Effect |
|-----------------------|--------|
| `always_on` | Every request has a trace. The proxy ignores the sampling flag of the client and keeps its trace ID. |
| `traceidratio` | The proxy alone decides. `OTEL_TRACES_SAMPLER_ARG=0.1` keeps 10 percent of the traces. |
| `parentbased_traceidratio` | The flag of the client decides. The ratio applies to requests without a valid `traceparent`. |
| not set | The flag of the client decides. Requests without a valid `traceparent` have a trace. |

A collector can sample by result, for example to keep all errors.

### From a Log Line to a Trace in Grafana

With traces on, the log lines of requests to `/v1/` that have a `request_id` also have the `trace_id`. At the level `info`, the proxy writes such a line only for a failed request to `/v1/`. The log lines of the management API have no `trace_id`. With a sampler that drops traces, a line can have the ID of a trace that the backend does not have.

With Loki for the logs and Tempo for the traces, add a derived field to the Loki data source. The proxy must use `LOG_FORMAT=json`.

```yaml
apiVersion: 1
datasources:
  - name: Loki
    type: loki
    url: http://loki:3100
    jsonData:
      derivedFields:
        - name: trace_id
          matcherRegex: '"trace_id":"(\w+)"'
          url: '$${__value.raw}'
          datasourceUid: tempo # the uid of the Tempo data source
```

The log line then has a link that opens the trace. The `$$` is the escape for `$` in a provisioning file. In the user interface of Grafana, write `${__value.raw}`.

## Important: In-Memory vs. Redis Event Bus

- The **in-memory event bus** only works within a single process. If you run the proxy and dispatcher as separate processes or containers, they will not share events.
- For distributed, multi-process, or containerized setups, **Redis is required** as the event bus backend.

### Local Redis Setup for Manual Testing

Add the following to your `docker-compose.yml` to run Redis locally:

```yaml
redis:
  image: redis:7
  container_name: llm-proxy-redis
  ports:
    - "127.0.0.1:6379:6379"
  restart: unless-stopped
```

Configure both the proxy and dispatcher to use Redis Streams:

```bash
LLM_PROXY_EVENT_BUS=redis-streams gway server ...
LLM_PROXY_EVENT_BUS=redis-streams gway dispatcher ...
```

This enables full async event delivery and observability pipeline testing across processes.

## Redis Streams Backend (Recommended for Production)

For production deployments, use the Redis Streams backend. It needs Redis 7.0 or newer. It provides:

- **Consumer Groups**: Multiple dispatcher instances can share the workload
- **Acknowledgment**: An event stays pending until the backend accepts or refuses it
- **Crash Recovery**: Another dispatcher claims the pending events of a stopped or crashed one
- **Storage in Redis**: Events survive a restart of the proxy and of the dispatcher

### Delivery Guarantee

An event can be sent twice. The `request_id` in the metadata identifies a duplicate. The word "Nothing" in this table holds while the backlog stays below `REDIS_STREAM_MAX_LEN`. Above this limit, Redis deletes the oldest events.

| Situation | Lost | Sent twice |
|---|---|---|
| Backend does not answer, or answers with a "wait" status of the [rule for the HTTP status](../../internal/dispatcher/README.md#rule-for-the-http-status) | Nothing. Each waiting event occupies one worker. When all workers wait, no other event is sent. | An event that the backend accepted although its answer did not arrive. |
| Backend refuses one event with 400, 413 or 422 | That event. It is logged with its request ID. | Nothing. |
| Backend answers 500 for one event on four attempts, about 7 seconds with fast answers | That event. It is logged with its request ID. | Nothing. |
| Backend answers 500 to all events | Every event that is tried four times, up to 2.8 events per second with 20 workers and fast answers. | Nothing. |
| Dispatcher stops or is replaced | Nothing. | Events that the backend accepted and the dispatcher did not acknowledge. |
| Dispatcher crashes | Nothing. The next dispatcher takes over within two claim times plus one block time, 65 seconds by default. | At most the events that were being sent: 20 for Helicone and Lunary, one batch (100 by default) for the file service. |
| Redis is unreachable and keeps its data | Nothing that is already in the stream. The proxy drops new events that it cannot write. | Events in progress, when the interruption is longer than the claim time. |
| Redis loses its data | All undelivered events in Redis. Later events are delivered. | Nothing after a total loss. After a restore of an older state, the events that were acknowledged since then. |
| The dispatcher cannot read or convert an event | That event. It is logged with its message ID or its request ID. | Nothing. |
| Only the consumer group is deleted | Nothing. | All events that are still in the stream and not in progress. |

The in-memory bus has no such guarantee. A full buffer drops events, and a restart loses all waiting events.

### Enabling Redis Streams

Set the event bus backend to `redis-streams`:

```bash
LLM_PROXY_EVENT_BUS=redis-streams gway server ...
```

### Configuration Options

| Environment Variable | Description | Default |
|---------------------|-------------|---------|
| `LLM_PROXY_EVENT_BUS` | Event bus backend | `redis-streams` |
| `REDIS_ADDR` | Redis server address | `localhost:6379` |
| `REDIS_DB` | Redis database number | `0` |
| `REDIS_PASSWORD` | Password for Redis. Set the same login and TLS on the proxy and the dispatcher. | - |
| `REDIS_USERNAME` | Name of a Redis ACL user. It has an effect only with a password. | - |
| `REDIS_TLS` | `true` connects with TLS and checks the certificate. The cache also uses these three settings, unless [`REDIS_CACHE_URL`](../getting-started/configuration.md#caching-configuration) is set. | `false` |
| `REDIS_STREAM_KEY` | Stream key name | `llm-proxy-events` |
| `REDIS_CONSUMER_GROUP` | Consumer group name | `llm-proxy-dispatchers` |
| `REDIS_CONSUMER_NAME` | Consumer name (unique per instance) | Auto-generated |
| `REDIS_STREAM_MAX_LEN` | Max stream length (0 = unlimited) | `10000` |
| `REDIS_STREAM_BLOCK_TIME` | Block timeout for reading. The dispatcher uses the default for 0 or a negative value. | `5s` |
| `REDIS_STREAM_CLAIM_TIME` | Min idle time before claiming pending messages. The dispatcher uses the default for 0 or a negative value. | `30s` |
| `REDIS_STREAM_BATCH_SIZE` | Batch size for reading messages | `100` |

### Example Configuration

```bash
# Full Redis Streams configuration
export LLM_PROXY_EVENT_BUS=redis-streams
export REDIS_ADDR=redis.example.com:6379
export REDIS_DB=0
export REDIS_STREAM_KEY=llm-proxy-events
export REDIS_CONSUMER_GROUP=dispatchers
export REDIS_CONSUMER_NAME=dispatcher-1  # Set unique name per instance
export REDIS_STREAM_MAX_LEN=50000
export REDIS_STREAM_BLOCK_TIME=5s
export REDIS_STREAM_CLAIM_TIME=30s
export REDIS_STREAM_BATCH_SIZE=100

gway server
```

### How It Works

1. **Publishing**: Events are added to the stream via `XADD` with automatic ID generation
2. **Consumer Groups**: Dispatchers join a consumer group and read via `XREADGROUP`
3. **Acknowledgment**: When the backend accepted or refused an event, the dispatcher acknowledges it via `XACK`. It repeats a failed `XACK`.
4. **Renewal**: Three times per `REDIS_STREAM_CLAIM_TIME`, the dispatcher resets the idle time of the events that it still handles, so no other dispatcher claims them
5. **Recovery**: At the start and once per `REDIS_STREAM_CLAIM_TIME`, each dispatcher claims the events that nobody renewed for this time via `XAUTOCLAIM`
6. **Lost consumer group**: When Redis lost its data, the dispatcher creates the group again and reads the stream from its start

### Backlog Warning

The dispatcher logs a warning when a check finds a backlog of at least 80 percent of `REDIS_STREAM_MAX_LEN`. The backlog is the number of unread and pending events of its consumer group:

```text
[eventbus] Warning: 8000 unread and pending events of group llm-proxy-dispatchers reach 80 percent of the stream limit 10000. Redis deletes the oldest events above the limit.
```

The dispatcher checks the backlog three times per `REDIS_STREAM_CLAIM_TIME`, which is every 10 seconds by default. It repeats the warning at each check while the backlog stays high. Repair the backend, or raise `REDIS_STREAM_MAX_LEN` for the proxy and the dispatcher.

- The proxy and the dispatcher need the same `REDIS_STREAM_MAX_LEN`. The proxy trims the stream at its own value, and the dispatcher compares the backlog with its own value. The Helm chart passes `env.REDIS_STREAM_MAX_LEN` to both.
- With `REDIS_STREAM_MAX_LEN=0`, the stream has no limit and the dispatcher logs no warning.
- The number of unread events is the `lag` of `XINFO GROUPS`. It needs Redis 7.0 or newer. An older version reports no lag, so the dispatcher counts only the pending events.
- Redis cannot always calculate the lag, for example after somebody deleted entries from the stream. The dispatcher then logs `[eventbus] Warning: Redis cannot report the backlog of group llm-proxy-dispatchers`.
- When Redis does not answer, the dispatcher logs `[eventbus] Failed to read the backlog` with the error.
- Redis can delete undelivered events without an earlier warning in these cases:
  - No dispatcher of the consumer group runs, so nothing checks the backlog.
  - The backlog grows from below 80 percent to above the limit between two checks.
  - A single old event stays pending while more newer events than the limit arrive. Redis then deletes the old event, although the backlog is small.
- A higher limit needs more memory in Redis. One entry with a 100 KB response uses about 134 KB, so 10000 such entries use about 1.3 GB.

### Multiple Dispatcher Instances

Redis Streams supports running multiple dispatcher instances that share the workload:

```bash
# Instance 1
REDIS_CONSUMER_NAME=dispatcher-1 gway dispatcher --service lunary

# Instance 2 (on another host or container)
REDIS_CONSUMER_NAME=dispatcher-2 gway dispatcher --service lunary
```

Redis assigns each message to one consumer of the group at a time. If a consumer fails, its pending messages are automatically reassigned.

### Multiple Dispatcher Services (Fan-out)

If you want **multiple backends** (e.g. **file** and **helicone**) to each receive **100% of events**, do **not** run them in the same consumer group.

- **Same `REDIS_CONSUMER_GROUP`** across multiple dispatcher services = **load balancing** (each event goes to only one service)
- **Different `REDIS_CONSUMER_GROUP`** per service = **fan-out** (each service reads the full stream independently)

Example:

```bash
# File logger consumes all events
REDIS_CONSUMER_GROUP=llm-proxy-dispatchers-file \
  gway dispatcher --service file --endpoint events.jsonl

# Helicone logger also consumes all events
REDIS_CONSUMER_GROUP=llm-proxy-dispatchers-helicone \
  gway dispatcher --service helicone --api-key $HELICONE_API_KEY
```

### Redis Streams vs In-Memory

| Feature | In-Memory | Redis Streams |
|---------|-----------|---------------|
| Delivery guarantee | None (buffer overflow drops events) | At-least-once |
| Processes | Single process only | Distributed across multiple processes/hosts |
| Consumer groups | No | Yes |
| Multiple dispatchers | No | Yes (events distributed via consumer groups) |
| Crash recovery | No | Yes (pending message claiming) |
| Acknowledgment | No | Yes |
| Recommended for | Development, local testing | Production, high reliability |

## Redis Streams Rollout Checklist

Use this checklist when enabling Redis Streams in new environments:

### Prerequisites
- [ ] Redis server accessible from all proxy and dispatcher instances
- [ ] `MANAGEMENT_TOKEN` configured for admin operations

### Configuration
- [ ] Set `LLM_PROXY_EVENT_BUS=redis-streams` on proxy and dispatcher
- [ ] Set `REDIS_ADDR` to your Redis server address
- [ ] Set `REDIS_STREAM_KEY` (default: `llm-proxy-events`)
- [ ] Set `REDIS_CONSUMER_GROUP` (default: `llm-proxy-dispatchers`)
- [ ] Configure `REDIS_STREAM_MAX_LEN` based on expected throughput (default: 10000). Set the same value on proxy and dispatcher.

### Verification
- [ ] Verify consumer group exists: `redis-cli XINFO GROUPS llm-proxy-events`
- [ ] Check stream length: `redis-cli XLEN llm-proxy-events`
- [ ] Monitor pending count: `redis-cli XPENDING llm-proxy-events llm-proxy-dispatchers`
- [ ] Verify dispatcher is consuming: check logs for "Using Redis Streams event bus"
- [ ] Confirm events are being acknowledged: the pending count returns to 0 when the traffic pauses. If it stays above 0, the backend does not accept the events or a stopped dispatcher left them. Check the dispatcher logs.

### Monitoring
- [ ] Set up an alert on the dispatcher log texts `reach 80 percent of the stream limit`, `cannot report the backlog` and `Failed to read the backlog` (see [Backlog Warning](#backlog-warning))
- [ ] Monitor dispatcher logs for claim/recovery messages

### Troubleshooting

**High Pending Count:**
- Reduce `REDIS_STREAM_CLAIM_TIME` to claim stuck messages faster (default: 30s)
- Scale horizontally: add more dispatcher instances (they share workload via consumer group)
- Check dispatcher logs for errors or slow backend API calls

**Backlog Warning in the Log:**
- Repair the backend, or add dispatchers of the same consumer group
- Or raise `REDIS_STREAM_MAX_LEN` on the proxy and the dispatcher
- A stream length near the limit is normal, because an acknowledged event stays in the stream until Redis trims it

## References
- See `internal/middleware/instrumentation.go` for the middleware implementation.
- See `internal/eventbus/eventbus.go` for the event bus interface and in-memory backend.
- See `internal/dispatcher/` for the pluggable dispatcher architecture.
- See `docs/issues/done/phase-5-generic-async-middleware.md` for the original design issue.
- See `docs/issues/done/phase-5-event-dispatcher-service.md` for the dispatcher design.

---
For questions or advanced integration, open an issue or see the code comments for extension points. 