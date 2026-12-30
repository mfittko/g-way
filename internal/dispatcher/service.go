package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/sofatutor/llm-proxy/internal/eventbus"
	"go.uber.org/zap"
)

// maxBackoffDuration is the maximum backoff duration for retries
const maxBackoffDuration = 30 * time.Second

// Config holds configuration for the dispatcher service
type Config struct {
	BufferSize       int
	BatchSize        int
	Workers          int // Number of batches that are sent at the same time, default 1
	FlushInterval    time.Duration
	RetryAttempts    int // Retries after a PermanentBackendError with Retry. Other errors are retried without a limit.
	RetryBackoff     time.Duration
	Plugin           BackendPlugin
	EventTransformer EventTransformer
	PluginName       string
	Verbose          bool // If true, include response_headers and extra debug info
}

// Service represents the event dispatcher service
type Service struct {
	config   Config
	eventBus eventbus.EventBus
	logger   *zap.Logger
	stopCh   chan struct{}
	wg       sync.WaitGroup
	stopOnce sync.Once
	// startedCh is closed after the event processing goroutine has been added
	// to the WaitGroup. This avoids a data race between Wait() and Add(1).
	startedCh chan struct{}

	// metrics
	mu              sync.Mutex
	eventsProcessed int64
	eventsDropped   int64
	eventsSent      int64
}

// NewService creates a new dispatcher service
func NewService(cfg Config, logger *zap.Logger) (*Service, error) {
	if cfg.Plugin == nil {
		return nil, fmt.Errorf("backend plugin is required")
	}

	if cfg.EventTransformer == nil {
		cfg.EventTransformer = NewDefaultEventTransformer(cfg.Verbose)
	}

	if cfg.BufferSize <= 0 {
		cfg.BufferSize = 1000
	}

	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 100
	}

	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = 5 * time.Second
	}

	if cfg.RetryAttempts <= 0 {
		cfg.RetryAttempts = 3
	}

	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = time.Second
	}

	if logger == nil {
		logger = zap.NewNop()
	}

	// Create event bus for the dispatcher
	bus := eventbus.NewInMemoryEventBus(cfg.BufferSize)

	return &Service{
		config:    cfg,
		eventBus:  bus,
		logger:    logger,
		stopCh:    make(chan struct{}),
		startedCh: make(chan struct{}),
	}, nil
}

// NewServiceWithBus creates a new dispatcher service with a provided event bus.
func NewServiceWithBus(cfg Config, logger *zap.Logger, bus eventbus.EventBus) (*Service, error) {
	if cfg.Plugin == nil {
		return nil, fmt.Errorf("backend plugin is required")
	}

	if cfg.EventTransformer == nil {
		cfg.EventTransformer = NewDefaultEventTransformer(cfg.Verbose)
	}

	if cfg.BufferSize <= 0 {
		cfg.BufferSize = 1000
	}

	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 100
	}

	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = 5 * time.Second
	}

	if cfg.RetryAttempts <= 0 {
		cfg.RetryAttempts = 3
	}

	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = time.Second
	}

	if logger == nil {
		logger = zap.NewNop()
	}

	if bus == nil {
		return nil, fmt.Errorf("event bus must not be nil")
	}

	return &Service{
		config:    cfg,
		eventBus:  bus,
		logger:    logger,
		stopCh:    make(chan struct{}),
		startedCh: make(chan struct{}),
	}, nil
}

// Run starts the dispatcher service and blocks until stopped
func (s *Service) Run(ctx context.Context, detach bool) error {
	s.logger.Info("Starting event dispatcher service")

	if detach {
		return s.runDetached(ctx)
	}

	return s.runForeground(ctx)
}

// runDetached runs the service in background mode
func (s *Service) runDetached(ctx context.Context) error {
	s.logger.Info("Running in detached mode")

	// For detached mode, we still run in foreground but could be enhanced
	// to fork the process or use systemd/supervisor in production
	return s.runForeground(ctx)
}

// runForeground runs the service in foreground mode
func (s *Service) runForeground(ctx context.Context) error {
	// Handle graceful shutdown
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)

	// Add to the WaitGroup before closing startedCh to avoid racing Wait() with Add().
	s.wg.Add(1)
	close(s.startedCh)
	go s.processEvents(ctx)

	// Wait for shutdown signal
	select {
	case <-sigs:
		s.logger.Info("Received shutdown signal")
	case <-ctx.Done():
		s.logger.Info("Context cancelled")
	}

	return s.Stop()
}

// Stop gracefully stops the dispatcher service
func (s *Service) Stop() error {
	s.stopOnce.Do(func() {
		s.logger.Info("Stopping event dispatcher service")

		close(s.stopCh)
		// Avoid racing Wait() with a concurrent Add(1) during startup.
		select {
		case <-s.startedCh:
			s.wg.Wait()
		default:
			// Not started; nothing to wait for
		}

		if s.eventBus != nil {
			s.eventBus.Stop()
		}

		if s.config.Plugin != nil {
			if err := s.config.Plugin.Close(); err != nil {
				s.logger.Error("Error closing plugin", zap.Error(err))
			}
		}

		s.logger.Info("Event dispatcher service stopped")
	})
	return nil
}

// EventBus returns the event bus for this service (for connecting with other components)
func (s *Service) EventBus() eventbus.EventBus {
	return s.eventBus
}

// processEvents starts the workers on one subscription and waits for them
func (s *Service) processEvents(ctx context.Context) {
	defer s.wg.Done()

	sub := s.eventBus.Subscribe()
	var workers sync.WaitGroup
	for range max(1, s.config.Workers) {
		workers.Go(func() { s.processBatches(ctx, sub) })
	}
	workers.Wait()
}

// stopped reports whether the service must not take another event
func (s *Service) stopped(ctx context.Context) bool {
	select {
	case <-s.stopCh:
		return true
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

// acknowledge tells Redis that the events are done. The in-memory bus needs no acknowledgement.
func (s *Service) acknowledge(ctx context.Context, streamIDs ...string) {
	bus, ok := s.eventBus.(*eventbus.RedisStreamsEventBus)
	if !ok {
		return
	}
	// The backend already has the events, so a stop must not cancel this.
	if err := bus.Acknowledge(context.WithoutCancel(ctx), streamIDs...); err != nil {
		s.logger.Warn("Failed to acknowledge events, trying again later",
			zap.Error(err),
			zap.Strings("stream_ids", streamIDs))
	}
}

// processBatches collects events in its own batch and sends the batch
func (s *Service) processBatches(ctx context.Context, sub <-chan eventbus.Event) {
	batch := make([]EventPayload, 0, s.config.BatchSize)
	streamIDs := make([]string, 0, s.config.BatchSize) // of the events in batch
	flush := func() {
		if len(batch) > 0 && s.sendBatch(ctx, batch) {
			s.acknowledge(ctx, streamIDs...)
		}
		batch, streamIDs = batch[:0], streamIDs[:0]
	}
	ticker := time.NewTicker(s.config.FlushInterval)
	defer ticker.Stop()

	// Channel-based event bus (in-memory or Redis Streams)
	for {
		// The select below picks at random when an event and the stop are both ready.
		if s.stopped(ctx) {
			// Flush remaining batch and exit
			flush()
			return
		}

		select {
		case evt, ok := <-sub:
			if !ok {
				// Channel closed, flush remaining batch and exit
				flush()
				return
			}

			// Transform the event
			payload, err := s.transform(evt)
			if err != nil {
				s.mu.Lock()
				s.eventsDropped++
				s.mu.Unlock()
				s.logger.Error("Failed to transform event",
					zap.Error(err),
					zap.String("request_id", evt.RequestID),
					zap.String("project_id", evt.ProjectID))
				s.acknowledge(ctx, evt.StreamID)
				continue
			}

			if payload == nil {
				// Event was filtered out (e.g., OPTIONS request)
				s.acknowledge(ctx, evt.StreamID)
				continue
			}

			batch = append(batch, *payload)
			streamIDs = append(streamIDs, evt.StreamID)
			s.mu.Lock()
			s.eventsProcessed++
			s.mu.Unlock()

			// Send batch if it's full
			if len(batch) >= s.config.BatchSize {
				flush()
			}

		case <-ticker.C:
			// Flush batch on timer
			flush()

		case <-s.stopCh:
		case <-ctx.Done():
		}
	}
}

// transform converts one event. It returns an error when the transformer panics or when the
// payload cannot be encoded, so that the event cannot stop the other events of its batch.
func (s *Service) transform(evt eventbus.Event) (payload *EventPayload, err error) {
	defer func() {
		if r := recover(); r != nil {
			// The panic value can contain body text, so the error holds only its type.
			payload, err = nil, fmt.Errorf("transformer panicked with %T\n%s", r, debug.Stack())
		}
	}()

	payload, err = s.config.EventTransformer.Transform(evt)
	if err != nil || payload == nil {
		return nil, err
	}
	// Plugins encode a slice, and its level counts toward the nesting limit of encoding/json.
	if _, err := json.Marshal([]*EventPayload{payload}); err != nil {
		return nil, fmt.Errorf("encode payload: %w", err)
	}
	return payload, nil
}

// sendBatch sends a batch until the backend accepts or refuses it, or until the service stops.
// A batch that a stop interrupts counts neither as sent nor as dropped. For such a batch, it returns false.
func (s *Service) sendBatch(ctx context.Context, batch []EventPayload) bool {
	refusals := 0 // answers with Retry, the only ones that count toward RetryAttempts
	for attempt := 0; ; attempt++ {
		err := s.config.Plugin.SendEvents(ctx, batch)
		if err == nil {
			s.mu.Lock()
			s.eventsSent += int64(len(batch))
			s.mu.Unlock()
			s.logger.Debug("Successfully sent batch",
				zap.Int("batch_size", len(batch)),
				zap.Int("attempt", attempt+1))
			return true
		}

		var permanent *PermanentBackendError
		if errors.As(err, &permanent) {
			refusals++
			if !permanent.Retry || refusals > s.config.RetryAttempts {
				s.dropBatch(batch, attempt+1, err)
				return true
			}
		}

		backoff := retryWait(s.config.RetryBackoff, attempt)
		s.logger.Warn("Failed to send batch, retrying with exponential backoff",
			zap.Error(err),
			zap.Int("attempt", attempt+1),
			zap.Duration("backoff", backoff))

		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return false
		case <-s.stopCh:
			return false
		}
	}
}

// dropBatch counts the events of a batch as dropped and logs their request IDs
func (s *Service) dropBatch(batch []EventPayload, attempts int, err error) {
	s.mu.Lock()
	s.eventsDropped += int64(len(batch))
	s.mu.Unlock()

	requestIDs := make([]string, len(batch))
	for i, payload := range batch {
		requestIDs[i], _ = payload.Metadata["request_id"].(string)
	}
	s.logger.Error("Dropping events that the backend does not accept",
		zap.Error(err),
		zap.Int("attempts", attempts),
		zap.Strings("request_ids", requestIDs))
}

// retryWait doubles base for each earlier attempt, up to maxBackoffDuration
func retryWait(base time.Duration, attempt int) time.Duration {
	// Compare before the shift, because the shift overflows after about 34 attempts.
	if base > maxBackoffDuration>>attempt {
		return maxBackoffDuration
	}
	return base << attempt
}

// Stats returns service statistics
func (s *Service) Stats() (processed, dropped, sent int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eventsProcessed, s.eventsDropped, s.eventsSent
}
