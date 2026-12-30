package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sofatutor/llm-proxy/internal/eventbus"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
	"go.uber.org/zap/zaptest/observer"
)

// mockPlugin is a mock implementation of BackendPlugin for testing
type mockPlugin struct {
	mu       sync.Mutex
	events   [][]EventPayload
	initCfg  map[string]string
	closeErr error
	OnSend   func([]EventPayload) error
}

func (m *mockPlugin) Init(cfg map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.initCfg = cfg
	return nil
}

func (m *mockPlugin) SendEvents(ctx context.Context, events []EventPayload) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, events)
	if m.OnSend != nil {
		return m.OnSend(events)
	}
	return nil
}

func (m *mockPlugin) Close() error {
	return m.closeErr
}

func (m *mockPlugin) getEvents() [][]EventPayload {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Return a copy to avoid races
	result := make([][]EventPayload, len(m.events))
	copy(result, m.events)
	return result
}

func TestNewService(t *testing.T) {
	plugin := &mockPlugin{}
	logger := zaptest.NewLogger(t)

	// Test with valid config
	cfg := Config{
		Plugin: plugin,
	}

	service, err := NewService(cfg, logger)
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}

	if service == nil {
		t.Fatal("Expected non-nil service")
	}

	// Test defaults are applied
	if service.config.BufferSize != 1000 {
		t.Errorf("Expected BufferSize 1000, got %d", service.config.BufferSize)
	}

	if service.config.BatchSize != 100 {
		t.Errorf("Expected BatchSize 100, got %d", service.config.BatchSize)
	}

	// Test without plugin
	cfg.Plugin = nil
	_, err = NewService(cfg, logger)
	if err == nil {
		t.Fatal("Expected error when plugin is nil")
	}
}

func TestServiceProcessEvents(t *testing.T) {
	plugin := &mockPlugin{}
	logger := zaptest.NewLogger(t)

	cfg := Config{
		Plugin:        plugin,
		BufferSize:    10,
		BatchSize:     2,
		FlushInterval: 50 * time.Millisecond,
	}

	service, err := NewService(cfg, logger)
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}

	// Start processing in background
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	service.wg.Add(1)
	go func() {
		service.processEvents(ctx)
	}()

	// Give the goroutine time to start
	time.Sleep(10 * time.Millisecond)

	// Send some events
	bus := service.EventBus()
	bus.Publish(context.Background(), eventbus.Event{
		RequestID: "test1",
		Method:    "POST",
		Path:      "/test",
		Status:    200,
	})

	bus.Publish(context.Background(), eventbus.Event{
		RequestID: "test2",
		Method:    "POST",
		Path:      "/test",
		Status:    200,
	})

	// Wait for events to be processed with exponential backoff
	maxWait := 2 * time.Second
	waitTime := 10 * time.Millisecond
	start := time.Now()

	for time.Since(start) < maxWait {
		events := plugin.getEvents()
		if len(events) > 0 {
			break
		}
		time.Sleep(waitTime)
		if waitTime < 100*time.Millisecond {
			waitTime *= 2
		}
	}

	events := plugin.getEvents()

	// Check that events were sent
	if len(events) == 0 {
		t.Fatal("Expected events to be sent to plugin")
	}

	if len(events[0]) != 2 {
		t.Fatalf("Expected batch size 2, got %d", len(events[0]))
	}

	// Stop service
	cancel()
	time.Sleep(50 * time.Millisecond)
}

// closedBus delivers its events and then a closed channel, so processEvents runs synchronously.
type closedBus struct{ events []eventbus.Event }

func (b closedBus) Publish(context.Context, eventbus.Event) {}

func (b closedBus) Subscribe() <-chan eventbus.Event {
	ch := make(chan eventbus.Event, len(b.events))
	for _, evt := range b.events {
		ch <- evt
	}
	close(ch)
	return ch
}

func (b closedBus) Stop() {}

type transformerFunc func(eventbus.Event) (*EventPayload, error)

func (f transformerFunc) Transform(evt eventbus.Event) (*EventPayload, error) { return f(evt) }

func TestServiceProcessEvents_IsolatesBadEvent(t *testing.T) {
	const marker = "body-marker"
	defaultTransformer := NewDefaultEventTransformer(false)
	post := func(requestID, body string) eventbus.Event {
		return eventbus.Event{RequestID: requestID, ProjectID: "project-" + requestID, Method: "POST", Path: "/v1/anything", RequestBody: []byte(body)}
	}
	options := post("options", marker)
	options.Method = "OPTIONS"

	tests := []struct {
		name        string
		event       eventbus.Event
		transformer EventTransformer
		wantDropped int64
	}{
		{
			name:  "panic in transformer",
			event: post("bad", marker),
			transformer: transformerFunc(func(evt eventbus.Event) (*EventPayload, error) {
				if evt.RequestID == "bad" {
					panic("cannot handle " + string(evt.RequestBody))
				}
				return defaultTransformer.Transform(evt)
			}),
			wantDropped: 1,
		},
		{
			name:        "nested arrays exceed the encoding limit",
			event:       post("bad", strings.Repeat("[", 9999)+`"`+marker+`"`+strings.Repeat("]", 9999)),
			transformer: defaultTransformer,
			wantDropped: 1,
		},
		{
			name:        "nested objects exceed the encoding limit",
			event:       post("bad", strings.Repeat(`{"`+marker+`":`, 9999)+"1"+strings.Repeat("}", 9999)),
			transformer: defaultTransformer,
			wantDropped: 1,
		},
		{
			name:        "filtered event is not dropped",
			event:       options,
			transformer: defaultTransformer,
			wantDropped: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attempts := 0
			var delivered []string
			plugin := &mockPlugin{OnSend: func(events []EventPayload) error {
				attempts++
				if _, err := json.Marshal(events); err != nil {
					return err
				}
				for _, evt := range events {
					delivered = append(delivered, fmt.Sprint(evt.Metadata["request_id"]))
				}
				return nil
			}}
			core, logs := observer.New(zap.ErrorLevel)
			bus := closedBus{events: []eventbus.Event{post("before", `{}`), tt.event, post("after", `{}`)}}
			svc, err := NewServiceWithBus(Config{
				Plugin:           plugin,
				EventTransformer: tt.transformer,
				RetryAttempts:    1,
				RetryBackoff:     time.Millisecond,
			}, zap.New(core), bus)
			if err != nil {
				t.Fatalf("NewServiceWithBus failed: %v", err)
			}

			svc.wg.Add(1)
			svc.processEvents(context.Background())

			if attempts != 1 || !slices.Equal(delivered, []string{"before", "after"}) {
				t.Errorf("expected before and after at the first attempt, got %v after %d attempts", delivered, attempts)
			}
			processed, dropped, sent := svc.Stats()
			if processed != 2 || dropped != tt.wantDropped || sent != 2 {
				t.Errorf("unexpected stats: processed=%d dropped=%d sent=%d", processed, dropped, sent)
			}
			entries := logs.All()
			if int64(len(entries)) != tt.wantDropped {
				t.Fatalf("expected %d error entries, got %d", tt.wantDropped, len(entries))
			}
			for _, entry := range entries {
				fields := entry.ContextMap()
				if fields["request_id"] != "bad" || fields["project_id"] != "project-bad" {
					t.Errorf("expected request and project ID in the log entry, got %v", fields)
				}
				if text := fmt.Sprint(entry.Message, fields); strings.Contains(text, marker) {
					t.Errorf("log entry contains body text: %.500s", text)
				}
			}
		})
	}
}

func TestServiceRun(t *testing.T) {
	plugin := &mockPlugin{}
	logger := zaptest.NewLogger(t)

	cfg := Config{
		Plugin:     plugin,
		BufferSize: 10,
		BatchSize:  2,
	}

	service, err := NewService(cfg, logger)
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}

	// Test foreground run (should return quickly when context is cancelled)
	ctx, cancel := context.WithCancel(context.Background())

	// Start Run in goroutine
	errCh := make(chan error, 1)
	go func() {
		errCh <- service.Run(ctx, false) // foreground mode
	}()

	// Give it time to start
	time.Sleep(50 * time.Millisecond)

	// Cancel context
	cancel()

	// Should return without error
	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("Run returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after context cancellation")
	}
}

func TestServiceRunDetached(t *testing.T) {
	plugin := &mockPlugin{}
	logger := zaptest.NewLogger(t)

	cfg := Config{
		Plugin:     plugin,
		BufferSize: 10,
		BatchSize:  2,
	}

	service, err := NewService(cfg, logger)
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}

	// Test detached run (should block until context is cancelled)
	ctx, cancel := context.WithCancel(context.Background())

	// Start Run in goroutine
	errCh := make(chan error, 1)
	go func() {
		errCh <- service.Run(ctx, true) // detached mode
	}()

	// Give it time to start
	time.Sleep(100 * time.Millisecond)

	// Cancel context to stop it
	cancel()

	// Should return without error
	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("Run in detached mode returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after context cancellation")
	}
}

func TestServiceStop(t *testing.T) {
	plugin := &mockPlugin{}
	logger := zaptest.NewLogger(t)

	cfg := Config{
		Plugin:     plugin,
		BufferSize: 10,
		BatchSize:  2,
	}

	service, err := NewService(cfg, logger)
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}

	// Stop should work even if not started
	err = service.Stop()
	if err != nil {
		t.Errorf("Stop returned error: %v", err)
	}

	// Multiple stops should be safe
	err = service.Stop()
	if err != nil {
		t.Errorf("Multiple Stop calls should be safe: %v", err)
	}
	err = service.Stop()
	if err != nil {
		t.Errorf("Multiple Stop calls should be safe: %v", err)
	}
}

func TestServiceStats(t *testing.T) {
	plugin := &mockPlugin{}
	logger := zaptest.NewLogger(t)

	cfg := Config{
		Plugin:     plugin,
		BufferSize: 10,
		BatchSize:  2,
	}

	service, err := NewService(cfg, logger)
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}

	// Get initial stats
	processed, dropped, sent := service.Stats()
	if processed != 0 {
		t.Errorf("Expected processed 0, got %d", processed)
	}
	if dropped != 0 {
		t.Errorf("Expected dropped 0, got %d", dropped)
	}
	if sent != 0 {
		t.Errorf("Expected sent 0, got %d", sent)
	}
}

// postEvents returns n events with the request IDs r0, r1 and so on.
func postEvents(n int) []eventbus.Event {
	events := make([]eventbus.Event, n)
	for i := range events {
		events[i] = eventbus.Event{RequestID: fmt.Sprintf("r%d", i), Method: "POST", Path: "/v1/anything"}
	}
	return events
}

func TestServiceSendBatchErrors(t *testing.T) {
	const retryAttempts = 3
	unreachable := errors.New("unreachable")
	refused := &PermanentBackendError{Msg: "refused"}
	serverError := &PermanentBackendError{Msg: "server error", Retry: true}

	tests := []struct {
		name         string
		answers      []error // one for each attempt, the last one repeats
		wantAttempts int
		wantDropped  bool
	}{
		{"unreachable for longer than the retry attempts", append(slices.Repeat([]error{unreachable}, 6), nil), 7, false},
		{"refused at once", []error{refused}, 1, true},
		{"refused at once with a wrapped error", []error{fmt.Errorf("wrapped: %w", refused)}, 1, true},
		{"server error on every attempt", []error{serverError}, retryAttempts + 1, true},
		{"server error, later accepted", []error{serverError, serverError, serverError, nil}, 4, false},
		{"unreachable, then one server error", append(slices.Repeat([]error{unreachable}, 10), serverError, nil), 12, false},
		{"unreachable, then server error on every attempt", append(slices.Repeat([]error{unreachable}, 10), serverError), 10 + retryAttempts + 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attempts := 0
			plugin := &mockPlugin{OnSend: func(events []EventPayload) error {
				answer := tt.answers[min(attempts, len(tt.answers)-1)]
				attempts++
				return answer
			}}
			core, logs := observer.New(zap.ErrorLevel)
			svc, err := NewServiceWithBus(Config{
				Plugin:        plugin,
				BatchSize:     2,
				RetryAttempts: retryAttempts,
				RetryBackoff:  time.Nanosecond,
			}, zap.New(core), closedBus{events: postEvents(2)})
			if err != nil {
				t.Fatalf("NewServiceWithBus failed: %v", err)
			}
			svc.wg.Add(1)
			svc.processEvents(context.Background())

			if attempts != tt.wantAttempts {
				t.Errorf("expected %d attempts, got %d", tt.wantAttempts, attempts)
			}
			wantDropped, wantSent, wantEntries := int64(0), int64(2), 0
			if tt.wantDropped {
				wantDropped, wantSent, wantEntries = 2, 0, 1
			}
			if _, dropped, sent := svc.Stats(); dropped != wantDropped || sent != wantSent {
				t.Errorf("expected dropped=%d sent=%d, got dropped=%d sent=%d", wantDropped, wantSent, dropped, sent)
			}
			entries := logs.All()
			if len(entries) != wantEntries {
				t.Fatalf("expected %d error entries, got %v", wantEntries, entries)
			}
			if tt.wantDropped {
				if ids := fmt.Sprint(entries[0].ContextMap()["request_ids"]); ids != "[r0 r1]" {
					t.Errorf("expected the request ID of each dropped event, got %s", ids)
				}
			}
		})
	}
}

func TestRetryWait(t *testing.T) {
	for _, base := range []time.Duration{1, time.Millisecond, time.Second, 3 * time.Second, time.Hour} {
		previous := time.Duration(0)
		for attempt := range 200 {
			wait := retryWait(base, attempt)
			if wait <= 0 || wait > 30*time.Second || wait < previous {
				t.Fatalf("base %v, attempt %d: got a wait of %v after %v", base, attempt, wait, previous)
			}
			previous = wait
		}
		if previous != 30*time.Second {
			t.Errorf("base %v: expected the limit of 30s, got %v", base, previous)
		}
	}
	if got := []time.Duration{retryWait(time.Second, 0), retryWait(time.Second, 1), retryWait(time.Second, 2)}; !slices.Equal(got, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}) {
		t.Errorf("expected 1s, 2s and 4s, got %v", got)
	}
}

// sendFunc is a plugin that also sees the context of the send.
type sendFunc func(context.Context, []EventPayload) error

func (f sendFunc) Init(map[string]string) error { return nil }

func (f sendFunc) SendEvents(ctx context.Context, events []EventPayload) error { return f(ctx, events) }

func (f sendFunc) Close() error { return nil }

func TestService_StopKeepsUnsentBatch(t *testing.T) {
	tests := []struct {
		name string
		send func(ctx context.Context, started chan<- struct{}) error
	}{
		{"during a wait", func(_ context.Context, started chan<- struct{}) error {
			started <- struct{}{}
			return errors.New("unreachable")
		}},
		{"during a wait after a server error", func(_ context.Context, started chan<- struct{}) error {
			started <- struct{}{}
			return &PermanentBackendError{Msg: "server error", Retry: true}
		}},
		{"during a send", func(ctx context.Context, started chan<- struct{}) error {
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			started := make(chan struct{}, 10)
			core, logs := observer.New(zap.ErrorLevel)
			svc, err := NewServiceWithBus(Config{
				Plugin:       sendFunc(func(ctx context.Context, _ []EventPayload) error { return tt.send(ctx, started) }),
				BatchSize:    1,
				RetryBackoff: time.Hour,
			}, zap.New(core), closedBus{events: postEvents(5)})
			if err != nil {
				t.Fatalf("NewServiceWithBus failed: %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- svc.Run(ctx, false) }()
			<-started
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("Run failed: %v", err)
			}
			if processed, dropped, sent := svc.Stats(); processed != 1 || dropped != 0 || sent != 0 {
				t.Errorf("unexpected stats: processed=%d dropped=%d sent=%d", processed, dropped, sent)
			}
			if logs.Len() != 0 {
				t.Errorf("expected no error entry, got %v", logs.All())
			}
		})
	}
}

func TestService_StoppedWorkerTakesNoEvent(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name string
		ctx  context.Context
		stop bool
	}{
		{"stopped", context.Background(), true},
		{"context canceled", canceled, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, err := NewServiceWithBus(Config{Plugin: &mockPlugin{}, BatchSize: 1, Workers: 3}, zap.NewNop(), closedBus{events: postEvents(20)})
			if err != nil {
				t.Fatalf("NewServiceWithBus failed: %v", err)
			}
			if tt.stop {
				close(svc.stopCh)
			}
			svc.wg.Add(1)
			svc.processEvents(tt.ctx)
			if processed, _, _ := svc.Stats(); processed != 0 {
				t.Errorf("expected no event after the stop, got %d", processed)
			}
		})
	}
}

func TestService_OneWorkerByDefault(t *testing.T) {
	var active, most atomic.Int32
	var sizes []int
	plugin := sendFunc(func(_ context.Context, events []EventPayload) error {
		most.Store(max(most.Load(), active.Add(1)))
		defer active.Add(-1)
		sizes = append(sizes, len(events))
		return nil
	})
	svc, err := NewServiceWithBus(Config{Plugin: plugin, BatchSize: 10}, zap.NewNop(), closedBus{events: postEvents(45)})
	if err != nil {
		t.Fatalf("NewServiceWithBus failed: %v", err)
	}
	svc.wg.Add(1)
	svc.processEvents(context.Background())
	if most.Load() != 1 || !slices.Equal(sizes, []int{10, 10, 10, 10, 5}) {
		t.Errorf("expected one batch of up to 10 events at a time, got the sizes %v with %d at a time", sizes, most.Load())
	}
}

func TestServiceStatsGetter(t *testing.T) {
	cfg := Config{Plugin: &mockPlugin{}}
	bus := eventbus.NewInMemoryEventBus(10)
	svc, err := NewServiceWithBus(cfg, zaptest.NewLogger(t), bus)
	if err != nil {
		t.Fatalf("NewServiceWithBus failed: %v", err)
	}
	// Increment internal counters via sendBatch
	svc.mu.Lock()
	svc.eventsProcessed = 3
	svc.eventsDropped = 1
	svc.eventsSent = 2
	svc.mu.Unlock()
	p, d, s := svc.Stats()
	if p != 3 || d != 1 || s != 2 {
		t.Fatalf("unexpected stats p=%d d=%d s=%d", p, d, s)
	}
}

func TestService_TimerFlushSendsBatch(t *testing.T) {
	// Plugin that records sends
	type recordPlugin struct {
		mu    sync.Mutex
		sends int
	}
	var rp recordPlugin
	done := make(chan struct{}, 1)
	var once sync.Once
	plugin := &mockPlugin{OnSend: func(_ []EventPayload) error {
		rp.mu.Lock()
		rp.sends++
		rp.mu.Unlock()
		once.Do(func() { done <- struct{}{} })
		return nil
	}}

	cfg := Config{
		Plugin:           plugin,
		EventTransformer: NewDefaultEventTransformer(false),
		BufferSize:       10,
		BatchSize:        10,                    // large so timer triggers flush
		FlushInterval:    10 * time.Millisecond, // short timer
		RetryAttempts:    1,
		RetryBackoff:     time.Millisecond,
	}
	bus := eventbus.NewInMemoryEventBus(10)
	svc, err := NewServiceWithBus(cfg, zaptest.NewLogger(t), bus)
	if err != nil {
		t.Fatalf("NewServiceWithBus failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Wait for service goroutine to complete to avoid race on logger
	serviceComplete := make(chan struct{})
	go func() {
		defer close(serviceComplete)
		_ = svc.Run(ctx, false)
	}()

	// Give Run/processEvents time to subscribe to the bus before publishing
	time.Sleep(20 * time.Millisecond)

	// Publish a single event and rely on timer flush
	bus.Publish(context.Background(), eventbus.Event{RequestID: "flush", Method: "POST"})

	// Wait until a send occurs or timeout
	select {
	case <-done:
		// ok
	case <-time.After(1 * time.Second):
		t.Fatal("timeout waiting for timer flush send")
	}
	cancel()
	_ = svc.Stop()
	<-serviceComplete // Wait for service goroutine to complete

	rp.mu.Lock()
	sends := rp.sends
	rp.mu.Unlock()
	if sends == 0 {
		t.Fatalf("expected at least one send via timer flush, got %d", sends)
	}
}

func TestService_StopIdempotent(t *testing.T) {
	cfg := Config{
		Plugin:           &mockPlugin{},
		EventTransformer: NewDefaultEventTransformer(false),
		BufferSize:       2,
		BatchSize:        1,
		FlushInterval:    time.Millisecond,
	}
	bus := eventbus.NewInMemoryEventBus(2)
	svc, err := NewServiceWithBus(cfg, zap.NewNop(), bus)
	if err != nil {
		t.Fatalf("NewServiceWithBus failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())

	// Wait for service goroutine to complete to avoid race on logger
	serviceComplete := make(chan struct{})
	go func() {
		defer close(serviceComplete)
		_ = svc.Run(ctx, false)
	}()

	cancel()
	if err := svc.Stop(); err != nil {
		t.Fatalf("first Stop err: %v", err)
	}
	<-serviceComplete // Wait for service goroutine to complete

	if err := svc.Stop(); err != nil {
		t.Fatalf("second Stop err: %v", err)
	}
}
