# EventBus Package

Asynchronous, non-blocking event bus for observability and instrumentation events in the LLM proxy.

## Purpose & Responsibilities

- **Non-blocking Event Publishing**: Events published asynchronously to avoid blocking request handling
- **Fan-out Broadcasting**: Multiple subscribers receive all published events (in-memory backend only)
- **Backend Flexibility**: In-memory (single process) or Redis Streams (distributed, see [Delivery Guarantee](#delivery-guarantee))
- **Graceful Degradation**: Buffer overflow drops events rather than blocking (in-memory backend)
- **At-least-once Delivery**: Redis Streams backend with consumer groups, acknowledgment, and crash recovery

## Architecture

```mermaid
flowchart TB
    subgraph Publishers
        P1[Proxy Instance 1]
        P2[Proxy Instance 2]
    end
    
    subgraph EventBus["Event Bus (In-Memory or Redis Streams)"]
        Buffer[Event Buffer]
    end
    
    subgraph Subscribers
        D[Dispatcher Service]
        M[Metrics Collector]
    end
    
    P1 -->|Publish| Buffer
    P2 -->|Publish| Buffer
    Buffer -->|Subscribe| D
    Buffer -->|Subscribe| M
```

## Implementations

### In-Memory EventBus

Best for single-process deployments and local development.

| Feature | Behavior |
|---------|----------|
| Delivery | Single process only |
| Buffer | Configurable size (default: 1000) |
| Overflow | Events dropped (non-blocking) |
| Retry | Up to 3 retries with exponential backoff |
| Shutdown | Graceful close of subscriber channels |

**Key Functions**: `NewInMemoryEventBus(bufferSize)`, `Publish()`, `Subscribe()`, `Stop()`, `Stats()`

### Redis Streams EventBus (Recommended for Production)

Best for distributed deployments that need durable delivery with consumer groups. It needs Redis 7.0 or newer, because older versions keep trimmed messages pending.

| Feature | Behavior |
|---------|----------|
| Delivery | At-least-once with acknowledgment |
| Storage | Redis Streams with JSON serialization |
| Consumer Groups | Multiple dispatcher instances share workload |
| Acknowledgment | The subscriber calls `Acknowledge()` with the `StreamID` of the event. The bus repeats a failed XACK. |
| Pending Recovery | Claims messages that no consumer renewed for the claim time, after a stop, a crash or a lost reply |
| Trimming | Automatic via MaxLen (approximate) |
| Backlog Warning | Logs a warning three times per claim time while unread and pending events reach 80 percent of MaxLen ([details](../../docs/observability/instrumentation.md#backlog-warning)) |
| Blocking Read | Configurable block timeout for efficiency |

**Key Functions**: `NewRedisStreamsEventBus()`, `Publish()`, `Subscribe()`, `Stop()`, `Acknowledge()`

#### Consumer Group Semantics

Redis Streams implements the competing consumers pattern:

1. **Publishing**: Events are added to stream via XADD
2. **Consuming**: Dispatchers read via XREADGROUP with consumer groups
3. **Acknowledgment**: The dispatcher acknowledges a message with XACK when the backend accepted or refused it
4. **Renewal**: XCLAIM with JUSTID resets the idle time of the messages in progress, three times per claim time
5. **Recovery**: XAUTOCLAIM takes over messages that nobody renewed, at the start and then once per claim time

#### Delivery Guarantee

An event is lost in these cases:

- The backend refuses it, or answers 500 to it on four attempts. The dispatcher logs the request ID.
- The backlog exceeds `REDIS_STREAM_MAX_LEN`, so Redis deletes the oldest events.
- Redis loses its data, or the proxy cannot write to Redis.
- The dispatcher cannot read or convert it. It logs the message ID or the request ID.

An event is sent twice in these cases:

- The backend accepted it, and its answer did not arrive.
- The dispatcher stopped or crashed before it acknowledged the event.
- Redis was unreachable for longer than the claim time while the event was in progress.
- Somebody deleted the consumer group, and the event is still in the stream.
- Redis restored an older state, and the event was acknowledged since then.

The [Instrumentation Guide](../../docs/observability/instrumentation.md#delivery-guarantee) lists each situation with its limits.

```mermaid
sequenceDiagram
    participant Proxy
    participant Stream as Redis Stream
    participant D1 as Dispatcher 1
    participant D2 as Dispatcher 2
    
    Proxy->>Stream: XADD event
    D1->>Stream: XREADGROUP (blocks)
    Stream->>D1: Event (assigned to D1)
    D1->>D1: Process Event
    D1->>Stream: XACK (acknowledge)
    
    Note over D2: D2 claims stuck messages<br/>if D1 crashes
    D2->>Stream: XAUTOCLAIM pending msgs
```

## Event Schema

The `Event` struct captures HTTP request/response data for observability. Only a request that the proxy sends to the provider publishes an event.

| Field | Type | Description |
|-------|------|-------------|
| `LogID` | `int64` | Monotonic event ID (Redis only) |
| `RequestID` | `string` | Unique request identifier |
| `Method` | `string` | HTTP method |
| `Path` | `string` | Request path |
| `Status` | `int` | Response status code |
| `Duration` | `time.Duration` | Request duration |
| `RequestBody` | `[]byte` | Request body as the client sent it, cut at the capture limit |
| `ResponseBody` | `[]byte` | Response body, cut at the capture limit; a longer uncompressed event stream also keeps its last 16 KB |
| `ResponseHeaders` | `http.Header` | Response headers |
| `ProjectID` | `string` | Project of the caller |
| `TokenID` | `string` | Obfuscated token, never the raw token |
| `Model` | `string` | Model that the request names, cut to at most 256 bytes; set for `/v1/chat/completions`, `/v1/responses` and `/v1/messages` only |
| `ImageInputs` | `int` | Number of image inputs in the request; set under the same conditions as `Model` |
| `Incomplete` | `bool` | `true` when the answer ended in the middle; `ResponseBody` then has the part that the proxy received |
| `StreamID` | `string` | Redis message ID, empty for the in-memory bus; never part of the JSON |

## Configuration Options

### General Options

| Environment Variable | Description | Default |
|---------------------|-------------|---------|
| `OBSERVABILITY_BUFFER_SIZE` | Event buffer size for in-memory bus | `1000` |
| `LLM_PROXY_EVENT_BUS` | Backend type: `in-memory` or `redis-streams` | `redis-streams` |
| `REDIS_ADDR` | Redis server address | `localhost:6379` |
| `REDIS_DB` | Redis database number | `0` |

### Redis Streams Options

| Environment Variable | Description | Default |
|---------------------|-------------|---------|
| `REDIS_STREAM_KEY` | Stream key name | `llm-proxy-events` |
| `REDIS_CONSUMER_GROUP` | Consumer group name | `llm-proxy-dispatchers` |
| `REDIS_CONSUMER_NAME` | Consumer name (auto-generated if empty) | `` |
| `REDIS_STREAM_MAX_LEN` | Max stream length (0 = unlimited) | `10000` |
| `REDIS_STREAM_BLOCK_TIME` | Block timeout for XREADGROUP | `5s` |
| `REDIS_STREAM_CLAIM_TIME` | Min idle time before claiming pending messages | `30s` |
| `REDIS_STREAM_BATCH_SIZE` | Batch size for reading messages | `100` |

## Integration Flow

```mermaid
sequenceDiagram
    participant Client
    participant Proxy
    participant Middleware
    participant EventBus
    participant Dispatcher
    participant Backend
    
    Client->>Proxy: HTTP Request
    Proxy->>Middleware: Process Request
    Middleware->>EventBus: Publish(Event)
    EventBus-->>Middleware: (non-blocking)
    Middleware->>Proxy: Response
    Proxy->>Client: HTTP Response
    
    EventBus->>Dispatcher: Event (via Subscribe)
    Dispatcher->>Backend: SendEvents(batch)
```

## Testing Guidance

- **Unit Tests**: Create a mock implementing `EventBus` interface to capture published events
- **Integration Tests**: Use `NewInMemoryEventBus` with small buffer size to test overflow behavior
- **Redis Streams Tests**: Use miniredis for integration testing with Redis Streams
- **Existing Tests**: See `eventbus_test.go` and `redis_streams_test.go` for comprehensive examples

## Related Documentation

- [Dispatcher Package](../dispatcher/README.md) - Event processing and backend delivery
- [Instrumentation Guide](../../docs/observability/instrumentation.md) - Complete observability documentation

## Files

| File | Description |
|------|-------------|
| `eventbus.go` | Core interfaces, Event struct, In-Memory implementation |
| `redis_streams.go` | Redis Streams implementation with consumer groups |
