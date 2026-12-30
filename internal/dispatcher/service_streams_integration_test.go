package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/sofatutor/llm-proxy/internal/eventbus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
)

const (
	waitLimit = 20 * time.Second // generous for a busy runner, the tests need less than 2 seconds
	pollTime  = 5 * time.Millisecond
)

// redisHook runs a Redis command and can change its result.
type redisHook func(cmd redis.Cmder, run func() error) error

func (h redisHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h redisHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func (h redisHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := h(cmd, func() error { return next(ctx, cmd) })
		cmd.SetErr(err)
		return err
	}
}

// recorder is a plugin that counts the accepted sends of each request ID.
type recorder struct {
	mu     sync.Mutex
	counts map[string]int
}

func (r *recorder) Init(map[string]string) error { return nil }

func (r *recorder) Close() error { return nil }

func (r *recorder) SendEvents(_ context.Context, events []EventPayload) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.counts == nil {
		r.counts = map[string]int{}
	}
	for _, event := range events {
		r.counts[event.Metadata["request_id"].(string)]++
	}
	return nil
}

func (r *recorder) sent() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.counts)
}

// streamsEnv is a miniredis with a consumer group and a client that no hook changes.
type streamsEnv struct {
	*testing.T
	mr     *miniredis.Miniredis
	client *redis.Client
	config eventbus.RedisStreamsConfig
}

func newStreamsEnv(t *testing.T) *streamsEnv {
	t.Parallel()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	config := eventbus.DefaultRedisStreamsConfig()
	config.BlockTimeout = 100 * time.Millisecond
	config.ClaimMinIdleTime = 300 * time.Millisecond
	config.BatchSize = 5
	require.NoError(t, client.XGroupCreateMkStream(context.Background(), config.StreamKey, config.ConsumerGroup, "0").Err())
	return &streamsEnv{T: t, mr: mr, client: client, config: config}
}

func (e *streamsEnv) bus(client *redis.Client) *eventbus.RedisStreamsEventBus {
	return eventbus.NewRedisStreamsEventBus(&eventbus.RedisStreamsClientAdapter{Client: client}, e.config)
}

func (e *streamsEnv) publish(events ...eventbus.Event) {
	for _, evt := range events {
		e.bus(e.client).Publish(context.Background(), evt)
	}
}

// start runs a dispatcher until the end of the test or until the caller stops it.
func (e *streamsEnv) start(cfg Config, hook redisHook) *Service {
	client := redis.NewClient(&redis.Options{Addr: e.mr.Addr()})
	e.Cleanup(func() { _ = client.Close() })
	if hook != nil {
		client.AddHook(hook)
	}
	cfg.FlushInterval = 20 * time.Millisecond
	svc, err := NewServiceWithBus(cfg, zaptest.NewLogger(e, zaptest.Level(zap.ErrorLevel)), e.bus(client))
	require.NoError(e, err)
	go func() { _ = svc.Run(context.Background(), false) }()
	<-svc.startedCh
	e.Cleanup(func() { _ = svc.Stop() })
	return svc
}

// readAsDead assigns all events to a consumer that never handles them.
func (e *streamsEnv) readAsDead() {
	require.NoError(e, e.client.XReadGroup(context.Background(), &redis.XReadGroupArgs{
		Group: e.config.ConsumerGroup, Consumer: "dead", Streams: []string{e.config.StreamKey, ">"},
	}).Err())
}

func (e *streamsEnv) pending() int64 {
	pending, err := e.client.XPending(context.Background(), e.config.StreamKey, e.config.ConsumerGroup).Result()
	if err != nil {
		return -1
	}
	return pending.Count
}

func (e *streamsEnv) waitPending(want int64) {
	e.Helper()
	require.Eventually(e, func() bool { return e.pending() == want }, waitLimit, pollTime, "expected %d pending events", want)
}

// waitSent waits until the events of postEvents(n) are sent, and checks that each was sent once.
func (e *streamsEnv) waitSent(plugin *recorder, n int) {
	e.Helper()
	missing := func() (ids []string) {
		sent := plugin.sent()
		for _, evt := range postEvents(n) {
			if sent[evt.RequestID] == 0 {
				ids = append(ids, evt.RequestID)
			}
		}
		return ids
	}
	if !assert.Eventually(e, func() bool { return len(missing()) == 0 }, waitLimit, pollTime) {
		e.Fatalf("not sent: %v", missing())
	}
	for id, count := range plugin.sent() {
		assert.Equal(e, 1, count, "sends of %s", id)
	}
}

func TestStreams_PendingUntilBackendAnswers(t *testing.T) {
	for name, answer := range map[string]error{"accepted": nil, "refused": &PermanentBackendError{Msg: "refused"}} {
		t.Run(name, func(t *testing.T) {
			env := newStreamsEnv(t)
			env.publish(postEvents(3)...)
			// The flush interval can split the batch, so up to three sends can start.
			started, release := make(chan struct{}, 3), make(chan struct{})
			env.start(Config{BatchSize: 3, Plugin: sendFunc(func(context.Context, []EventPayload) error {
				started <- struct{}{}
				<-release
				return answer
			})}, nil)

			<-started
			assert.EqualValues(t, 3, env.pending(), "pending during the send")
			close(release)
			env.waitPending(0)
		})
	}
}

func TestStreams_UnsendableEntryDoesNotStayPending(t *testing.T) {
	addRaw := func(e *streamsEnv, values ...any) {
		require.NoError(e, e.client.XAdd(context.Background(), &redis.XAddArgs{Stream: e.config.StreamKey, Values: values}).Err())
	}
	tests := map[string]func(e *streamsEnv){
		"filtered out":           func(e *streamsEnv) { e.publish(eventbus.Event{RequestID: "bad", Method: "GET"}) },
		"dropped by transformer": func(e *streamsEnv) { e.publish(eventbus.Event{RequestID: "bad", Method: "POST"}) },
		"no data field":          func(e *streamsEnv) { addRaw(e, "other", "x") },
		"invalid JSON":           func(e *streamsEnv) { addRaw(e, "data", "not-json") },
		"trimmed": func(e *streamsEnv) {
			e.publish(eventbus.Event{RequestID: "trimmed", Method: "POST"})
			e.readAsDead()
			require.NoError(e, e.client.XTrimMaxLen(context.Background(), e.config.StreamKey, 0).Err())
		},
	}
	for name, prepare := range tests {
		t.Run(name, func(t *testing.T) {
			env := newStreamsEnv(t)
			prepare(env)
			env.publish(postEvents(1)...)
			plugin := &recorder{}
			env.start(Config{BatchSize: 1, Plugin: plugin, EventTransformer: transformerFunc(func(evt eventbus.Event) (*EventPayload, error) {
				if evt.RequestID == "bad" && evt.Method == "POST" {
					return nil, errors.New("bad event")
				}
				return NewDefaultEventTransformer(false).Transform(evt)
			})}, nil)

			env.waitSent(plugin, 1)
			env.waitPending(0)
			assert.Len(t, plugin.sent(), 1)
		})
	}
}

func TestStreams_RecoveryAfterStop(t *testing.T) {
	env := newStreamsEnv(t)
	env.publish(postEvents(20)...)
	svc := env.start(Config{BatchSize: 1, Workers: 2, RetryBackoff: time.Hour, Plugin: sendFunc(func(context.Context, []EventPayload) error {
		return errors.New("unreachable")
	})}, nil)
	env.waitPending(10) // two workers and the channel are full, so the second read batch waits
	require.NoError(t, svc.Stop())
	assert.EqualValues(t, 10, env.pending(), "pending after the stop")

	plugin := &recorder{}
	env.start(Config{BatchSize: 1, Workers: 2, Plugin: plugin}, nil)
	env.waitSent(plugin, 20)
	env.waitPending(0)
}

func TestStreams_RecoveryAfterCrashWithSteadyTraffic(t *testing.T) {
	env := newStreamsEnv(t)
	env.publish(postEvents(13)...) // three pages
	env.readAsDead()

	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			case <-time.After(pollTime):
				env.publish(eventbus.Event{RequestID: fmt.Sprintf("new-%d", i), Method: "POST"})
			}
		}
	}()
	defer func() { close(done); <-stopped }()

	plugin := &recorder{}
	env.start(Config{BatchSize: 1, Workers: 2, Plugin: plugin}, nil)
	env.waitSent(plugin, 13)
}

func TestStreams_RecoveryAfterLostReply(t *testing.T) {
	entries := func(cmd redis.Cmder) int {
		switch cmd := cmd.(type) {
		case *redis.XStreamSliceCmd:
			return len(cmd.Val())
		case *redis.XAutoClaimCmd:
			messages, _ := cmd.Val()
			return len(messages)
		}
		return 0
	}
	for _, name := range []string{"xreadgroup", "xautoclaim"} {
		t.Run(name, func(t *testing.T) {
			env := newStreamsEnv(t)
			env.publish(postEvents(3)...)
			if name == "xautoclaim" {
				env.readAsDead()
			}
			var lost atomic.Bool
			plugin := &recorder{}
			env.start(Config{BatchSize: 1, Plugin: plugin}, func(cmd redis.Cmder, run func() error) error {
				err := run()
				if cmd.Name() == name && entries(cmd) > 0 && lost.CompareAndSwap(false, true) {
					return errors.New("connection reset")
				}
				return err
			})
			env.waitSent(plugin, 3)
			assert.True(t, lost.Load(), "one reply must get lost")
			env.waitPending(0)
		})
	}
}

func TestStreams_RecoveryAfterFailedAcknowledgement(t *testing.T) {
	for _, name := range []string{"accepted event", "entry without an event"} {
		t.Run(name, func(t *testing.T) {
			env := newStreamsEnv(t)
			want := 1
			if name == "accepted event" {
				env.publish(postEvents(1)...)
			} else {
				want = 0
				require.NoError(t, env.client.XAdd(context.Background(), &redis.XAddArgs{Stream: env.config.StreamKey, Values: []string{"data", "x"}}).Err())
			}
			var failures atomic.Int32
			var works atomic.Bool
			plugin := &recorder{}
			env.start(Config{BatchSize: 1, Plugin: plugin}, func(cmd redis.Cmder, run func() error) error {
				if cmd.Name() == "xack" && !works.Load() {
					failures.Add(1)
					return errors.New("connection refused")
				}
				return run()
			})
			// Ten failures take about 900 ms, so XAUTOCLAIM returns the entry at least once in this time.
			require.Eventually(t, func() bool { return failures.Load() >= 10 }, waitLimit, pollTime, "XACK must be repeated")
			assert.EqualValues(t, 1, env.pending(), "pending while XACK fails")
			works.Store(true)
			env.waitPending(0)
			env.waitSent(plugin, want)
		})
	}
}

func TestStreams_RecoveryAfterDataLoss(t *testing.T) {
	env := newStreamsEnv(t)
	plugin := &recorder{}
	env.start(Config{BatchSize: 1, Plugin: plugin}, nil)
	env.publish(postEvents(1)...)
	env.waitSent(plugin, 1)

	env.mr.FlushAll()
	env.publish(postEvents(6)[1:]...)
	env.waitSent(plugin, 6)
	env.waitPending(0)
}

// TestServiceWithRedisStreams tests the dispatcher with Redis Streams backend
func TestServiceWithRedisStreams(t *testing.T) {
	// Start mini redis
	mr := miniredis.RunT(t)
	defer mr.Close()

	client := redis.NewClient(&redis.Options{
		Addr: mr.Addr(),
	})
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Errorf("redis client close: %v", err)
		}
	})

	// Create Redis Streams event bus
	config := eventbus.DefaultRedisStreamsConfig()
	config.ConsumerName = "test-consumer"
	config.BlockTimeout = 100 * time.Millisecond
	config.BatchSize = 5

	adapter := &eventbus.RedisStreamsClientAdapter{Client: client}
	streamsBus := eventbus.NewRedisStreamsEventBus(adapter, config)

	ctx := context.Background()
	err := streamsBus.EnsureConsumerGroup(ctx)
	if err != nil {
		t.Fatalf("Failed to ensure consumer group: %v", err)
	}

	// Create dispatcher
	plugin := &mockPlugin{}
	logger := zaptest.NewLogger(t)

	cfg := Config{
		Plugin:        plugin,
		BufferSize:    100,
		BatchSize:     5,
		FlushInterval: 200 * time.Millisecond,
		RetryAttempts: 2,
		RetryBackoff:  50 * time.Millisecond,
		PluginName:    "test-plugin",
	}

	service, err := NewServiceWithBus(cfg, logger, streamsBus)
	if err != nil {
		t.Fatalf("NewServiceWithBus failed: %v", err)
	}

	// Publish events to the stream
	for i := 0; i < 10; i++ {
		streamsBus.Publish(ctx, eventbus.Event{
			RequestID: fmt.Sprintf("req-%d", i),
			Method:    "POST",
			Path:      "/test",
			Status:    200,
		})
	}

	// Start the dispatcher
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	go func() {
		_ = service.Run(runCtx, false)
	}()

	// Wait for processing
	time.Sleep(1 * time.Second)
	_ = service.Stop()

	// Check stats
	processed, _, sent := service.Stats()
	if processed == 0 {
		t.Error("Expected some events to be processed")
	}
	if sent == 0 {
		t.Error("Expected some events to be sent")
	}

	// Check stream metrics
	stats := service.DetailedStats()
	if stats["events_processed"].(int64) == 0 {
		t.Error("Expected events_processed > 0")
	}
}

// TestServiceRecoveryFromDowntime tests recovery from dispatcher downtime
func TestServiceRecoveryFromDowntime(t *testing.T) {
	// Start mini redis
	mr := miniredis.RunT(t)
	defer mr.Close()

	client := redis.NewClient(&redis.Options{
		Addr: mr.Addr(),
	})
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Errorf("redis client close: %v", err)
		}
	})

	// Create Redis Streams event bus
	config := eventbus.DefaultRedisStreamsConfig()
	config.ConsumerName = "test-consumer-recovery"
	config.BlockTimeout = 100 * time.Millisecond
	config.BatchSize = 5

	adapter := &eventbus.RedisStreamsClientAdapter{Client: client}
	streamsBus := eventbus.NewRedisStreamsEventBus(adapter, config)

	ctx := context.Background()
	err := streamsBus.EnsureConsumerGroup(ctx)
	if err != nil {
		t.Fatalf("Failed to ensure consumer group: %v", err)
	}

	// Publish events BEFORE starting dispatcher (simulating downtime)
	for i := 0; i < 5; i++ {
		streamsBus.Publish(ctx, eventbus.Event{
			RequestID: fmt.Sprintf("req-before-%d", i),
			Method:    "POST",
			Path:      "/test",
			Status:    200,
		})
	}

	// Now create and start dispatcher
	plugin := &mockPlugin{}
	logger := zaptest.NewLogger(t)

	cfg := Config{
		Plugin:        plugin,
		BufferSize:    100,
		BatchSize:     5,
		FlushInterval: 200 * time.Millisecond,
		RetryAttempts: 2,
		RetryBackoff:  50 * time.Millisecond,
		PluginName:    "test-plugin",
	}

	service, err := NewServiceWithBus(cfg, logger, streamsBus)
	if err != nil {
		t.Fatalf("NewServiceWithBus failed: %v", err)
	}

	// Start the dispatcher
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	go func() {
		_ = service.Run(runCtx, false)
	}()

	// Wait for processing
	time.Sleep(1 * time.Second)
	_ = service.Stop()

	// Should have processed the events that were published before it started
	processed, _, _ := service.Stats()
	if processed == 0 {
		t.Error("Expected dispatcher to process events from before it started (recovery)")
	}
}

// TestServiceLagMonitoring tests lag monitoring for Redis Streams
func TestServiceLagMonitoring(t *testing.T) {
	// Start mini redis
	mr := miniredis.RunT(t)
	defer mr.Close()

	client := redis.NewClient(&redis.Options{
		Addr: mr.Addr(),
	})
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Errorf("redis client close: %v", err)
		}
	})

	// Create Redis Streams event bus
	config := eventbus.DefaultRedisStreamsConfig()
	config.ConsumerName = "test-consumer-lag"
	config.BlockTimeout = 100 * time.Millisecond
	config.BatchSize = 2

	adapter := &eventbus.RedisStreamsClientAdapter{Client: client}
	streamsBus := eventbus.NewRedisStreamsEventBus(adapter, config)

	ctx := context.Background()
	err := streamsBus.EnsureConsumerGroup(ctx)
	if err != nil {
		t.Fatalf("Failed to ensure consumer group: %v", err)
	}

	// Create a slow plugin to create lag
	var processedCount atomic.Int64
	plugin := &mockPlugin{}
	plugin.OnSend = func(batch []EventPayload) error {
		time.Sleep(100 * time.Millisecond) // Slow processing
		processedCount.Add(int64(len(batch)))
		return nil
	}

	logger := zaptest.NewLogger(t)

	cfg := Config{
		Plugin:        plugin,
		BufferSize:    100,
		BatchSize:     2,
		FlushInterval: 50 * time.Millisecond,
		RetryAttempts: 2,
		RetryBackoff:  50 * time.Millisecond,
		PluginName:    "test-plugin",
	}

	service, err := NewServiceWithBus(cfg, logger, streamsBus)
	if err != nil {
		t.Fatalf("NewServiceWithBus failed: %v", err)
	}

	// Start the dispatcher
	runCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	go func() {
		_ = service.Run(runCtx, false)
	}()

	// Publish events rapidly to create lag
	for i := 0; i < 10; i++ {
		streamsBus.Publish(ctx, eventbus.Event{
			RequestID: fmt.Sprintf("req-%d", i),
			Method:    "POST",
			Path:      "/test",
			Status:    200,
		})
	}

	// Wait a bit for metrics to update
	time.Sleep(500 * time.Millisecond)

	// Wait for processing to complete
	time.Sleep(2 * time.Second)
	_ = service.Stop()

	if processedCount.Load() == 0 {
		t.Error("Expected slow plugin to process at least one event")
	}

	// Eventually all should be processed
	finalProcessed, _, _ := service.Stats()
	if finalProcessed == 0 {
		t.Error("Expected some events to be processed")
	}
}

// TestServiceHealthCheckWithStreams tests health check with Redis Streams
func TestServiceHealthCheckWithStreams(t *testing.T) {
	// Start mini redis
	mr := miniredis.RunT(t)
	defer mr.Close()

	client := redis.NewClient(&redis.Options{
		Addr: mr.Addr(),
	})
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Errorf("redis client close: %v", err)
		}
	})

	// Create Redis Streams event bus
	config := eventbus.DefaultRedisStreamsConfig()
	config.ConsumerName = "test-consumer-health"
	config.BlockTimeout = 100 * time.Millisecond

	adapter := &eventbus.RedisStreamsClientAdapter{Client: client}
	streamsBus := eventbus.NewRedisStreamsEventBus(adapter, config)

	ctx := context.Background()
	err := streamsBus.EnsureConsumerGroup(ctx)
	if err != nil {
		t.Fatalf("Failed to ensure consumer group: %v", err)
	}

	// Create dispatcher
	plugin := &mockPlugin{}
	logger := zaptest.NewLogger(t)

	cfg := Config{
		Plugin:        plugin,
		BufferSize:    100,
		BatchSize:     5,
		FlushInterval: 200 * time.Millisecond,
		PluginName:    "test-plugin",
	}

	service, err := NewServiceWithBus(cfg, logger, streamsBus)
	if err != nil {
		t.Fatalf("NewServiceWithBus failed: %v", err)
	}

	// Check initial health
	health := service.Health(ctx)
	if !health.Healthy {
		t.Error("Expected initial health to be healthy")
	}

	// Start service and process some events
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	go func() {
		_ = service.Run(runCtx, false)
	}()

	// Publish a few events
	for i := 0; i < 5; i++ {
		streamsBus.Publish(ctx, eventbus.Event{
			RequestID: fmt.Sprintf("req-%d", i),
			Method:    "POST",
		})
	}

	time.Sleep(500 * time.Millisecond)

	// Check health again
	health = service.Health(ctx)
	if !health.Healthy {
		t.Errorf("Expected healthy status after processing, got: %v", health)
	}

	_ = service.Stop()
}
