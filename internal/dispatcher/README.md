# Dispatcher Package

Pluggable event dispatcher service that consumes events from the event bus and forwards them to external observability platforms.

## Purpose & Responsibilities

- **Event Consumption**: Subscribes to the event bus and processes incoming events
- **Event Transformation**: Converts internal events to formats required by external services
- **Batching**: Groups events for efficient network transmission
- **Retry Logic**: Handles transient failures with exponential backoff
- **Plugin Architecture**: Supports multiple backend services via plugins

## Architecture

```mermaid
flowchart LR
    subgraph Input
        EB[EventBus]
    end
    
    subgraph Dispatcher
        T[Transformer]
        B[Batcher]
        R[Retry Logic]
    end
    
    subgraph Plugins
        F[File Plugin]
        L[Lunary Plugin]
        H[Helicone Plugin]
    end
    
    EB --> T
    T --> B
    B --> R
    R --> F
    R --> L
    R --> H
```

## Available Backend Plugins

| Plugin | Description | Use Case |
|--------|-------------|----------|
| **File** | Writes events to JSONL file | Local storage, debugging |
| **Lunary** | Sends to [Lunary.ai](https://lunary.ai) | LLM observability |
| **Helicone** | Sends to [Helicone](https://helicone.ai) | LLM analytics |

### Plugin Configuration

| Plugin | Key | Description | Required | Default |
|--------|-----|-------------|----------|---------|
| File | `endpoint` | File path for JSONL output | Yes | - |
| Lunary | `api-key` | Lunary API key | Yes | - |
| Lunary | `endpoint` | API endpoint URL | No | `https://api.lunary.ai/v1/runs/ingest` |
| Helicone | `api-key` | Helicone API key | Yes | - |
| Helicone | `endpoint` | API endpoint URL | No | `https://api.worker.helicone.ai/custom/v1/log` |

**Helicone-Specific Features**: Automatic provider detection, token usage injection, request ID propagation, non-JSON response handling (base64).

## Service Configuration

| Parameter | Description | Default |
|-----------|-------------|---------|
| `BufferSize` | Event bus buffer size | `1000` |
| `BatchSize` | Events per batch. The CLI uses `1` for Lunary and Helicone. | `100` |
| `Workers` | Batches that are sent at the same time. The CLI uses `20` for Lunary and Helicone. | `1` |
| `FlushInterval` | Max time between flushes | `5s` |
| `RetryAttempts` | Retries after a status with limited retries, see [Rule for the HTTP Status](#rule-for-the-http-status) | `3` |
| `RetryBackoff` | Initial backoff duration | `1s` |
| `Plugin` | Backend plugin (required) | - |
| `PluginName` | Plugin name for offset tracking | - |
| `Verbose` | Include debug info in payloads | `false` |

## CLI Usage

```bash
# File output
gway dispatcher --service file --endpoint events.jsonl

# Lunary integration
gway dispatcher --service lunary --api-key $LUNARY_API_KEY

# Helicone integration
gway dispatcher --service helicone --api-key $HELICONE_API_KEY
```

### CLI Options

| Flag | Description | Default |
|------|-------------|---------|
| `--service` | Backend service (file, lunary, helicone) | `file` |
| `--endpoint` | API endpoint or file path | Service-specific |
| `--api-key` | API key for external services | - |
| `--buffer` | Event bus buffer size | `1000` |
| `--batch-size` | Events in each write of the file service. Lunary and Helicone always get one event in each request. | `100` |
| `--detach` | Run in background (daemon mode) | `false` |

## Environment Variables

| Variable | Description | Default |
|----------|-------------|---------|
| `LLM_PROXY_API_KEY` | API key for selected service | - |
| `LLM_PROXY_ENDPOINT` | Default endpoint URL | - |
| `LLM_PROXY_EVENT_BUS` | Event bus backend (`in-memory` or `redis-streams`) | `redis-streams` |

## Batching and Retry Flow

```mermaid
flowchart TD
    E[Events Arrive] --> A{Batch Full?}
    A -->|Yes| S[Send Batch]
    A -->|No| T{Flush Timer?}
    T -->|Yes| S
    T -->|No| E
    
    S --> R{Result?}
    R -->|Accepted| C[Clear Batch]
    R -->|Wait| W[Backoff Wait]
    R -->|Limited retries| B{Retries Left?}
    B -->|Yes| W
    W --> S
    B -->|No| D[Drop & Log]
    R -->|Refused| D
    
    C --> E
    D --> E
```

Each worker runs this flow with its own batch. A batch that waits occupies its worker. When all workers wait, the dispatcher sends no other event.

### Rule for the HTTP Status

The Helicone and Lunary plugins use the same rule:

| Answer | Action |
|--------|--------|
| 2xx | Accepted. For Lunary, an entry in `results` with `success: false` counts as 500. |
| No answer, every 3xx, 401, 402, 403, 404, 405, 408, 429, 502, 503, 504 | Wait and send again without a limit. These describe the key, the address, the account or the availability. The plugins do not follow a redirect. |
| 400, 413, 422 | Drop this event at once. These describe the event. |
| Every other status, 500 included | Retry `RetryAttempts` times, then drop this event. |

**Retry Behavior**:
- The wait starts at `RetryBackoff` and doubles after each attempt, up to 30 seconds.
- Only the answers of the last row count toward `RetryAttempts`.
- Dropped events are counted in `events_dropped`. The log entry `Dropping events that the backend does not accept` holds their request IDs.
- After a failed write, the file plugin continues the same batch where the write stopped. A failed sync to disk is logged, and the batch counts as accepted.
- When the dispatcher stops, it does not count the events that still wait as dropped.

## Event Transformation

The transformer converts `eventbus.Event` to `EventPayload` for external services. An event that cannot be transformed or encoded is dropped alone, counted in `events_dropped` and logged with its request ID and project ID, without its body.

**EventPayload fields**: `Type`, `Event`, `RunID`, `Timestamp`, `Input`, `Output`, `TokensUsage`, `Metadata`, `Tags`, `LogID`

**Key Functions**: `NewDefaultEventTransformer(verbose)`, `Transform(evt)`, implement `EventTransformer` interface for custom logic.

## Integration Patterns

```mermaid
flowchart TB
    subgraph "Single Process"
        P1[Proxy] --> EB1[In-Memory EventBus]
        EB1 --> D1[Dispatcher]
    end
    
    subgraph "Distributed"
        P2[Proxy 1] --> R[Redis EventBus]
        P3[Proxy 2] --> R
        R --> D2[Standalone Dispatcher]
    end
```

## Testing Guidance

- **Unit Tests**: Create a mock implementing `BackendPlugin` interface to capture sent events
- **Transformer Tests**: Use `NewDefaultEventTransformer` with test events
- **Existing Tests**: See `service_test.go`, `transformer_test.go`, `plugins/plugins_test.go`

## Related Documentation

- [EventBus Package](../eventbus/README.md) - Event publishing and subscription
- [Instrumentation Guide](../../docs/observability/instrumentation.md) - Complete observability documentation

## Files

| File | Description |
|------|-------------|
| `service.go` | Main dispatcher service implementation |
| `plugin.go` | BackendPlugin interface and EventPayload struct |
| `transformer.go` | Event transformation logic |
| `errors.go` | Error types including PermanentBackendError |
| `plugins/registry.go` | Plugin factory registry |
| `plugins/status.go` | Rule for the HTTP status of Lunary and Helicone |
| `plugins/file.go` | File backend plugin |
| `plugins/lunary.go` | Lunary.ai backend plugin |
| `plugins/helicone.go` | Helicone backend plugin |
