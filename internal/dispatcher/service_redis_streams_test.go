package dispatcher

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sofatutor/llm-proxy/internal/eventbus"
	"go.uber.org/zap/zaptest"
)

// TestServiceExponentialBackoff tests exponential backoff retry logic
func TestServiceExponentialBackoff(t *testing.T) {
	retryCount := 0
	retryTimes := []time.Time{}

	plugin := &mockPlugin{}
	plugin.OnSend = func(batch []EventPayload) error {
		retryCount++
		retryTimes = append(retryTimes, time.Now())
		if retryCount <= 2 {
			return fmt.Errorf("temporary error")
		}
		return nil // succeed on third attempt
	}

	logger := zaptest.NewLogger(t)

	cfg := Config{
		Plugin:        plugin,
		BufferSize:    10,
		BatchSize:     1,
		RetryAttempts: 3,
		RetryBackoff:  100 * time.Millisecond,
		FlushInterval: 50 * time.Millisecond,
	}

	service, err := NewService(cfg, logger)
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	defer func() {
		_ = service.Stop()
	}()

	// Start service in background first
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runDone := make(chan error, 1)

	go func() {
		runDone <- service.Run(ctx, false)
	}()

	// Give service time to start
	time.Sleep(100 * time.Millisecond)

	// Publish an event
	service.eventBus.Publish(context.Background(), eventbus.Event{
		RequestID: "test-1",
		Method:    "POST",
		Path:      "/test",
		Status:    200,
	})

	// Wait for retries to complete
	time.Sleep(2 * time.Second)

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Errorf("service.Run returned an error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("service.Run did not exit after cancel")
	}

	// Should have tried exactly 3 times (fail twice, then succeed).
	if retryCount != 3 {
		t.Errorf("Expected 3 retry attempts, got %d", retryCount)
	}
	if len(retryTimes) != 3 {
		t.Fatalf("Expected 3 retry timestamps, got %d", len(retryTimes))
	}

	// Check that backoff times increase exponentially.
	const minBackoffMultiplier = 1.5 // Allow some margin for scheduling delays
	firstBackoff := retryTimes[1].Sub(retryTimes[0])
	secondBackoff := retryTimes[2].Sub(retryTimes[1])

	// Second backoff should be roughly 2x the first (exponential), allowing margin.
	if secondBackoff < time.Duration(float64(firstBackoff)*minBackoffMultiplier) {
		t.Errorf("Expected exponential backoff, got first=%v, second=%v", firstBackoff, secondBackoff)
	}
}

// TestServicePermanentError tests that permanent errors don't retry
func TestServicePermanentError(t *testing.T) {
	retryCount := 0
	plugin := &mockPlugin{}
	plugin.OnSend = func(batch []EventPayload) error {
		retryCount++
		return &PermanentBackendError{Msg: "permanent failure"}
	}

	logger := zaptest.NewLogger(t)

	cfg := Config{
		Plugin:        plugin,
		BufferSize:    10,
		BatchSize:     1,
		RetryAttempts: 3,
		RetryBackoff:  50 * time.Millisecond,
		FlushInterval: 50 * time.Millisecond,
	}

	service, err := NewService(cfg, logger)
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	defer func() {
		_ = service.Stop()
	}()

	// Start service in background first
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runDone := make(chan error, 1)

	go func() {
		runDone <- service.Run(ctx, false)
	}()

	// Give service time to start
	time.Sleep(100 * time.Millisecond)

	// Publish an event
	service.eventBus.Publish(context.Background(), eventbus.Event{
		RequestID: "test-1",
		Method:    "POST",
		Path:      "/test",
		Status:    200,
	})

	// Wait for processing
	time.Sleep(500 * time.Millisecond)

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Errorf("service.Run returned an error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("service.Run did not exit after cancel")
	}

	// Should only try once (no retries for permanent errors)
	if retryCount != 1 {
		t.Errorf("Expected 1 attempt for permanent error, got %d", retryCount)
	}

	// Event should be counted as dropped
	_, dropped, _ := service.Stats()
	if dropped != 1 {
		t.Errorf("Expected 1 dropped event, got %d", dropped)
	}
}

// TestServiceMetricsTracking tests that metrics are tracked correctly
func TestServiceMetricsTracking(t *testing.T) {
	plugin := &mockPlugin{}
	logger := zaptest.NewLogger(t)

	cfg := Config{
		Plugin:        plugin,
		BufferSize:    100,
		BatchSize:     10,
		FlushInterval: 100 * time.Millisecond,
	}

	service, err := NewService(cfg, logger)
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	defer func() {
		_ = service.Stop()
	}()

	// Start service first
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runDone := make(chan error, 1)

	go func() {
		runDone <- service.Run(ctx, false)
	}()

	// Give service time to start
	time.Sleep(100 * time.Millisecond)

	// Publish multiple events
	for i := 0; i < 50; i++ {
		service.eventBus.Publish(context.Background(), eventbus.Event{
			RequestID: fmt.Sprintf("test-%d", i),
			Method:    "POST",
			Path:      "/test",
			Status:    200,
		})
	}

	// Wait for processing and metrics updates
	time.Sleep(1 * time.Second)

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Errorf("service.Run returned an error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("service.Run did not exit after cancel")
	}

	// Check stats
	processed, _, sent := service.Stats()
	if processed == 0 {
		t.Error("Expected some events to be processed")
	}
	if sent == 0 {
		t.Error("Expected some events to be sent")
	}
}
