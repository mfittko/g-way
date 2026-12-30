package eventbus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisStreamsClient interface for Redis Streams operations.
// This abstraction allows for easy mocking in tests.
type RedisStreamsClient interface {
	// XAdd adds an entry to a stream
	XAdd(ctx context.Context, args *redis.XAddArgs) (string, error)
	// XReadGroup reads entries from a stream using a consumer group
	XReadGroup(ctx context.Context, args *redis.XReadGroupArgs) ([]redis.XStream, error)
	// XAck acknowledges processed messages
	XAck(ctx context.Context, stream, group string, ids ...string) (int64, error)
	// XGroupCreateMkStream creates a consumer group (and the stream if needed)
	XGroupCreateMkStream(ctx context.Context, stream, group, start string) error
	// XPending returns pending entries for a consumer group
	XPending(ctx context.Context, stream, group string) (*redis.XPending, error)
	// XAutoClaim claims one page of idle pending messages for a consumer and returns the start of the next page
	XAutoClaim(ctx context.Context, args *redis.XAutoClaimArgs) ([]redis.XMessage, string, error)
	// XClaimJustID resets the idle time of pending messages and returns their IDs
	XClaimJustID(ctx context.Context, args *redis.XClaimArgs) ([]string, error)
	// XLen returns the length of a stream
	XLen(ctx context.Context, stream string) (int64, error)
	// XInfoGroups returns consumer group info for a stream
	XInfoGroups(ctx context.Context, stream string) ([]redis.XInfoGroup, error)
}

// RedisStreamsClientAdapter adapts go-redis/v9 Client to the RedisStreamsClient interface.
type RedisStreamsClientAdapter struct {
	Client *redis.Client
}

// XAdd adds an entry to a stream
func (a *RedisStreamsClientAdapter) XAdd(ctx context.Context, args *redis.XAddArgs) (string, error) {
	return a.Client.XAdd(ctx, args).Result()
}

// XReadGroup reads entries from a stream using a consumer group
func (a *RedisStreamsClientAdapter) XReadGroup(ctx context.Context, args *redis.XReadGroupArgs) ([]redis.XStream, error) {
	return a.Client.XReadGroup(ctx, args).Result()
}

// XAck acknowledges processed messages
func (a *RedisStreamsClientAdapter) XAck(ctx context.Context, stream, group string, ids ...string) (int64, error) {
	return a.Client.XAck(ctx, stream, group, ids...).Result()
}

// XGroupCreateMkStream creates a consumer group (and the stream if needed)
func (a *RedisStreamsClientAdapter) XGroupCreateMkStream(ctx context.Context, stream, group, start string) error {
	return a.Client.XGroupCreateMkStream(ctx, stream, group, start).Err()
}

// XPending returns pending entries for a consumer group
func (a *RedisStreamsClientAdapter) XPending(ctx context.Context, stream, group string) (*redis.XPending, error) {
	return a.Client.XPending(ctx, stream, group).Result()
}

// XAutoClaim claims one page of idle pending messages for a consumer
func (a *RedisStreamsClientAdapter) XAutoClaim(ctx context.Context, args *redis.XAutoClaimArgs) ([]redis.XMessage, string, error) {
	return a.Client.XAutoClaim(ctx, args).Result()
}

// XClaimJustID resets the idle time of pending messages
func (a *RedisStreamsClientAdapter) XClaimJustID(ctx context.Context, args *redis.XClaimArgs) ([]string, error) {
	return a.Client.XClaimJustID(ctx, args).Result()
}

// XLen returns the length of a stream
func (a *RedisStreamsClientAdapter) XLen(ctx context.Context, stream string) (int64, error) {
	return a.Client.XLen(ctx, stream).Result()
}

// XInfoGroups returns consumer group info for a stream
func (a *RedisStreamsClientAdapter) XInfoGroups(ctx context.Context, stream string) ([]redis.XInfoGroup, error) {
	return a.Client.XInfoGroups(ctx, stream).Result()
}

// RedisStreamsConfig holds configuration for Redis Streams event bus.
type RedisStreamsConfig struct {
	StreamKey        string        // Redis stream key name
	ConsumerGroup    string        // Consumer group name
	ConsumerName     string        // Unique consumer name within the group
	MaxLen           int64         // Max stream length (0 = unlimited, uses MAXLEN ~ approximation)
	BlockTimeout     time.Duration // Block timeout for XREADGROUP (0 = blocks without end)
	ClaimMinIdleTime time.Duration // Minimum idle time before claiming pending messages
	BatchSize        int64         // Number of messages to read at once
}

// DefaultRedisStreamsConfig returns default configuration.
func DefaultRedisStreamsConfig() RedisStreamsConfig {
	return RedisStreamsConfig{
		StreamKey:        "llm-proxy-events",
		ConsumerGroup:    "llm-proxy-dispatchers",
		ConsumerName:     "dispatcher-1",
		MaxLen:           10000,
		BlockTimeout:     5 * time.Second,
		ClaimMinIdleTime: 30 * time.Second,
		BatchSize:        100,
	}
}

// RedisStreamsEventBus implements EventBus using Redis Streams.
// It provides durable, distributed event delivery with consumer groups,
// acknowledgment, and at-least-once delivery semantics.
// An event stays pending in Redis until the subscriber calls Acknowledge with its StreamID.
type RedisStreamsEventBus struct {
	client       RedisStreamsClient
	config       RedisStreamsConfig
	stats        busStats
	stopCh       chan struct{}
	stopOnce     sync.Once
	wg           sync.WaitGroup
	subscribers  []chan Event
	subsMu       sync.RWMutex
	groupCreated atomic.Bool

	// inProgress holds the message IDs that this process received and Redis still has as pending.
	// The value is true when the event is done and only its XACK failed.
	inProgress   map[string]bool
	inProgressMu sync.Mutex // never held during a Redis call
}

// NewRedisStreamsEventBus creates a new Redis Streams event bus.
func NewRedisStreamsEventBus(client RedisStreamsClient, config RedisStreamsConfig) *RedisStreamsEventBus {
	return &RedisStreamsEventBus{
		client:     client,
		config:     config,
		stopCh:     make(chan struct{}),
		inProgress: make(map[string]bool),
	}
}

// EnsureConsumerGroup creates the consumer group if it doesn't exist.
// This should be called before starting to consume messages.
func (b *RedisStreamsEventBus) EnsureConsumerGroup(ctx context.Context) error {
	if b.groupCreated.Load() {
		return nil
	}

	// Try to create the group; if it already exists, that's fine
	err := b.client.XGroupCreateMkStream(ctx, b.config.StreamKey, b.config.ConsumerGroup, "0")
	if err != nil {
		// Check if error is because group already exists
		if isGroupExistsError(err) {
			b.groupCreated.Store(true)
			return nil
		}
		return fmt.Errorf("failed to create consumer group: %w", err)
	}
	b.groupCreated.Store(true)
	return nil
}

// isGroupExistsError checks if the error indicates the group already exists.
func isGroupExistsError(err error) bool {
	if err == nil {
		return false
	}
	// Redis returns "BUSYGROUP Consumer Group name already exists" error
	return err.Error() == "BUSYGROUP Consumer Group name already exists"
}

// Publish adds an event to the Redis stream using XADD.
func (b *RedisStreamsEventBus) Publish(ctx context.Context, evt Event) {
	data, err := json.Marshal(evt)
	if err != nil {
		log.Printf("[eventbus] Failed to marshal event: %v", err)
		b.stats.dropped.Add(1)
		return
	}

	args := &redis.XAddArgs{
		Stream: b.config.StreamKey,
		Values: map[string]interface{}{
			"data": string(data),
		},
	}

	// Apply MaxLen if configured
	if b.config.MaxLen > 0 {
		args.MaxLen = b.config.MaxLen
		args.Approx = true // Use ~ for better performance
	}

	_, err = b.client.XAdd(ctx, args)
	if err != nil {
		log.Printf("[eventbus] Failed to publish event to stream %s: %v", b.config.StreamKey, err)
		b.stats.dropped.Add(1)
		return
	}
	b.stats.published.Add(1)
}

// Subscribe returns a channel that receives events from the stream.
// This starts a background goroutine that reads from the stream using consumer groups,
// and one that keeps the events in progress assigned to this consumer.
// The subscriber must call Acknowledge for each event when it is done with it.
func (b *RedisStreamsEventBus) Subscribe() <-chan Event {
	ch := make(chan Event, b.config.BatchSize)
	b.subsMu.Lock()
	b.subscribers = append(b.subscribers, ch)
	b.subsMu.Unlock()

	b.wg.Add(2)
	go b.consumeLoop(ch)
	go b.renewLoop()

	return ch
}

// consumeLoop reads messages from the stream and dispatches to the subscriber channel.
func (b *RedisStreamsEventBus) consumeLoop(ch chan Event) {
	defer b.wg.Done()
	defer close(ch)

	ctx := context.Background()
	var lastClaim time.Time // zero, so the first claim runs at the start

	for !b.stopped() {
		err := b.EnsureConsumerGroup(ctx)
		if err == nil && time.Since(lastClaim) >= b.config.ClaimMinIdleTime {
			err = b.claimPendingMessages(ctx, ch)
			lastClaim = time.Now()
		}
		if err == nil {
			err = b.readNewMessages(ctx, ch)
		}
		if err == nil {
			continue
		}

		log.Printf("[eventbus] Error reading from stream: %v", err)
		if redis.HasErrorPrefix(err, "NOGROUP") {
			// Redis lost its data, or somebody deleted the group.
			b.groupCreated.Store(false)
		}
		select {
		case <-time.After(time.Second): // Back off on error
		case <-b.stopCh:
		}
	}
}

// stopped reports whether Stop was called.
func (b *RedisStreamsEventBus) stopped() bool {
	select {
	case <-b.stopCh:
		return true
	default:
		return false
	}
}

// readNewMessages reads one batch that no consumer of the group has received yet.
func (b *RedisStreamsEventBus) readNewMessages(ctx context.Context, ch chan<- Event) error {
	streams, err := b.client.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    b.config.ConsumerGroup,
		Consumer: b.config.ConsumerName,
		Streams:  []string{b.config.StreamKey, ">"},
		Count:    b.config.BatchSize,
		Block:    b.config.BlockTimeout,
	})
	if err != nil && !errors.Is(err, redis.Nil) {
		return fmt.Errorf("read new messages: %w", err)
	}
	for _, stream := range streams {
		b.deliver(ctx, ch, stream.Messages)
	}
	return nil
}

// claimPendingMessages takes over all messages that nobody has renewed for ClaimMinIdleTime.
// It is the only recovery after a stop, a crash or a lost reply, so it also claims from its own consumer name.
// Redis removes trimmed messages from the pending list during the claim.
func (b *RedisStreamsEventBus) claimPendingMessages(ctx context.Context, ch chan<- Event) error {
	const firstPage = "0-0"
	for start := firstPage; !b.stopped(); {
		messages, next, err := b.client.XAutoClaim(ctx, &redis.XAutoClaimArgs{
			Stream:   b.config.StreamKey,
			Group:    b.config.ConsumerGroup,
			Consumer: b.config.ConsumerName,
			MinIdle:  b.config.ClaimMinIdleTime,
			Start:    start,
			Count:    b.config.BatchSize,
		})
		if err != nil {
			return fmt.Errorf("claim pending messages: %w", err)
		}
		b.deliver(ctx, ch, messages)
		if next == firstPage {
			return nil
		}
		start = next
	}
	return nil
}

// deliver sends the messages to the subscriber, except those that are already in progress.
// It returns early on a stop. The rest then stays pending in Redis for the next consumer.
func (b *RedisStreamsEventBus) deliver(ctx context.Context, ch chan<- Event, messages []redis.XMessage) {
	// Add all IDs before the first send, because a send can block for longer than ClaimMinIdleTime.
	fresh := make([]redis.XMessage, 0, len(messages))
	b.inProgressMu.Lock()
	for _, msg := range messages {
		if _, ok := b.inProgress[msg.ID]; !ok {
			b.inProgress[msg.ID] = false
			fresh = append(fresh, msg)
		}
	}
	b.inProgressMu.Unlock()

	for _, msg := range fresh {
		evt, err := b.parseMessage(msg)
		if err != nil {
			log.Printf("[eventbus] Dropping message %s that cannot be parsed: %v", msg.ID, err)
			if err := b.Acknowledge(ctx, msg.ID); err != nil {
				log.Printf("[eventbus] Failed to acknowledge message %s, trying again later: %v", msg.ID, err)
			}
			continue
		}
		select {
		case ch <- evt:
		case <-b.stopCh:
			return
		}
	}
}

// renewLoop runs renew three times per ClaimMinIdleTime, so that one late run does not expose an event.
func (b *RedisStreamsEventBus) renewLoop() {
	defer b.wg.Done()
	ticker := time.NewTicker(max(b.config.ClaimMinIdleTime/3, time.Millisecond))
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			b.renew(context.Background())
		case <-b.stopCh:
			return
		}
	}
}

// renew repeats the failed acknowledgements. It resets the idle time of the other messages in progress,
// so that no consumer claims them.
func (b *RedisStreamsEventBus) renew(ctx context.Context) {
	var done, active []string
	b.inProgressMu.Lock()
	for id, isDone := range b.inProgress {
		if isDone {
			done = append(done, id)
		} else {
			active = append(active, id)
		}
	}
	b.inProgressMu.Unlock()

	if len(done) > 0 {
		if err := b.Acknowledge(ctx, done...); err != nil {
			log.Printf("[eventbus] Failed to acknowledge %d messages, trying again later: %v", len(done), err)
		}
	}
	if len(active) > 0 {
		if _, err := b.client.XClaimJustID(ctx, &redis.XClaimArgs{
			Stream:   b.config.StreamKey,
			Group:    b.config.ConsumerGroup,
			Consumer: b.config.ConsumerName,
			Messages: active,
		}); err != nil {
			log.Printf("[eventbus] Failed to renew %d messages in progress: %v", len(active), err)
		}
	}
}

// parseMessage extracts an Event from a Redis stream message.
func (b *RedisStreamsEventBus) parseMessage(msg redis.XMessage) (Event, error) {
	var evt Event
	data, ok := msg.Values["data"]
	if !ok {
		return evt, fmt.Errorf("message missing 'data' field")
	}

	dataStr, ok := data.(string)
	if !ok {
		return evt, fmt.Errorf("'data' field is not a string")
	}

	if err := json.Unmarshal([]byte(dataStr), &evt); err != nil {
		return evt, fmt.Errorf("failed to unmarshal event: %w", err)
	}
	evt.StreamID = msg.ID

	return evt, nil
}

// Stop gracefully stops the event bus and closes all subscriber channels.
func (b *RedisStreamsEventBus) Stop() {
	b.stopOnce.Do(func() {
		close(b.stopCh)
		b.wg.Wait()
	})
}

// Stats returns the number of published and dropped events.
func (b *RedisStreamsEventBus) Stats() (published, dropped int) {
	return int(b.stats.published.Load()), int(b.stats.dropped.Load())
}

// StreamLength returns the current length of the stream.
func (b *RedisStreamsEventBus) StreamLength(ctx context.Context) (int64, error) {
	return b.client.XLen(ctx, b.config.StreamKey)
}

// PendingCount returns the number of pending messages in the consumer group.
func (b *RedisStreamsEventBus) PendingCount(ctx context.Context) (int64, error) {
	pending, err := b.client.XPending(ctx, b.config.StreamKey, b.config.ConsumerGroup)
	if err != nil {
		return 0, err
	}
	return pending.Count, nil
}

// Client returns the underlying RedisStreamsClient.
func (b *RedisStreamsEventBus) Client() RedisStreamsClient {
	return b.client
}

// Acknowledge removes messages from the pending list when the subscriber is done with them.
// After an error, the bus repeats the acknowledgement until it succeeds or the bus stops.
func (b *RedisStreamsEventBus) Acknowledge(ctx context.Context, messageIDs ...string) error {
	_, err := b.client.XAck(ctx, b.config.StreamKey, b.config.ConsumerGroup, messageIDs...)

	b.inProgressMu.Lock()
	defer b.inProgressMu.Unlock()
	for _, id := range messageIDs {
		if err != nil {
			b.inProgress[id] = true
		} else {
			delete(b.inProgress, id)
		}
	}
	return err
}
