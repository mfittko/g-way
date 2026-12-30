package plugins

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sofatutor/llm-proxy/internal/dispatcher"
	"github.com/sofatutor/llm-proxy/internal/eventbus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func TestHelicone_sendHeliconeEvent_StatusHandling(t *testing.T) {
	t.Parallel()

	// Success 200
	t.Run("status 200 ok", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer test-key" && r.Header.Get("Content-Type") == "application/json" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`ok`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
		}))
		defer srv.Close()

		p := NewHeliconePlugin()
		if err := p.Init(map[string]string{"api-key": "test-key", "endpoint": srv.URL}); err != nil {
			t.Fatalf("init: %v", err)
		}
		// Use server transport to avoid proxies
		p.client = srv.Client()

		err := p.sendHeliconeEvent(context.Background(), map[string]any{"a": 1})
		if err != nil {
			t.Fatalf("expected success, got %v", err)
		}
	})

	// 500 -> PermanentBackendError
	t.Run("status 500 permanent error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`boom`))
		}))
		defer srv.Close()

		p := NewHeliconePlugin()
		if err := p.Init(map[string]string{"api-key": "test-key", "endpoint": srv.URL}); err != nil {
			t.Fatalf("init: %v", err)
		}
		p.client = srv.Client()

		err := p.sendHeliconeEvent(context.Background(), map[string]any{"a": 1})
		if err == nil {
			t.Fatalf("expected error")
		}
		if _, ok := err.(*dispatcher.PermanentBackendError); !ok {
			t.Fatalf("expected PermanentBackendError, got %T: %v", err, err)
		}
	})

	// Non-2xx (not 500) -> generic error
	t.Run("status 418 generic error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTeapot)
			_, _ = w.Write([]byte(`try again later`))
		}))
		defer srv.Close()

		p := NewHeliconePlugin()
		if err := p.Init(map[string]string{"api-key": "test-key", "endpoint": srv.URL}); err != nil {
			t.Fatalf("init: %v", err)
		}
		p.client = srv.Client()

		err := p.sendHeliconeEvent(context.Background(), map[string]any{"a": 1})
		if err == nil {
			t.Fatalf("expected generic error for non-2xx status")
		}
		if _, ok := err.(*dispatcher.PermanentBackendError); ok {
			t.Fatalf("did not expect PermanentBackendError for non-500: %v", err)
		}
	})

	// 400 -> PermanentBackendError
	t.Run("status 400 bad request permanent", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"bad payload"}`))
		}))
		defer srv.Close()

		p := NewHeliconePlugin()
		if err := p.Init(map[string]string{"api-key": "test-key", "endpoint": srv.URL}); err != nil {
			t.Fatalf("init: %v", err)
		}
		p.client = srv.Client()

		err := p.sendHeliconeEvent(context.Background(), map[string]any{"a": 1})
		if err == nil {
			t.Fatalf("expected PermanentBackendError for 400")
		}
		if _, ok := err.(*dispatcher.PermanentBackendError); !ok {
			t.Fatalf("expected PermanentBackendError, got %T: %v", err, err)
		}
	})
}

// lockedBuffer collects the lines of the standard logger and of the service.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

const failedRunID = "invented-run-id"

// fixedRunIDTransformer is the default transformer with a known run ID.
type fixedRunIDTransformer struct {
	*dispatcher.DefaultEventTransformer
}

func (f fixedRunIDTransformer) Transform(evt eventbus.Event) (*dispatcher.EventPayload, error) {
	payload, err := f.DefaultEventTransformer.Transform(evt)
	if payload != nil {
		payload.RunID = failedRunID
	}
	return payload, err
}

// Not parallel, because it replaces the output of the standard logger.
func TestHelicone_FailedDeliveryIsLoggedWithoutContent(t *testing.T) {
	// Invented values. The second letter makes every piece of four characters belong to one marker only.
	const promptMarker = "QPA1QPB2QPC3QPD4QPE5QP"
	const answerMarker = "QNA1QNB2QNC3QND4QNE5QN"
	const keyMarker = "QKA1QKB2QKC3QKD4QKE5QK"
	const errorMarker = "QEA1QEB2QEC3QED4QEE5QE"

	tests := []struct {
		name         string
		status       int // 0: the server closes the connection
		wantRequests int32
		wantEntry    string
	}{
		{"status 400", http.StatusBadRequest, 1, "Permanent backend error, skipping batch"},
		{"status 429", http.StatusTooManyRequests, 2, "Failed to send batch after all retries"},
		{"status 500", http.StatusInternalServerError, 1, "Permanent backend error, skipping batch"},
		{"closed connection", 0, 2, "Failed to send batch after all retries"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int32
			var sawPrompt atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				body, _ := io.ReadAll(r.Body)
				sawPrompt.Store(bytes.Contains(body, []byte(promptMarker)))
				if tt.status == 0 {
					panic(http.ErrAbortHandler) // closes the connection without an answer
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(errorMarker + r.Header.Get("Authorization")))
				_, _ = w.Write(body)
			}))
			defer srv.Close()

			logs := &lockedBuffer{}
			oldOutput := log.Writer()
			log.SetOutput(logs)
			defer log.SetOutput(oldOutput)

			plugin := NewHeliconePlugin()
			require.NoError(t, plugin.Init(map[string]string{"api-key": keyMarker, "endpoint": srv.URL}))
			bus := eventbus.NewInMemoryEventBus(10)
			service, err := dispatcher.NewServiceWithBus(dispatcher.Config{
				BatchSize:        1,
				RetryAttempts:    1,
				RetryBackoff:     time.Millisecond,
				Plugin:           plugin,
				EventTransformer: fixedRunIDTransformer{dispatcher.NewDefaultEventTransformer(true)},
			}, zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(logs), zapcore.DebugLevel)), bus)
			require.NoError(t, err)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- service.Run(ctx, false) }()
			// The bus drops events without a subscriber, so publish until the plugin sent one.
			require.Eventually(t, func() bool {
				if requests.Load() == 0 {
					bus.Publish(ctx, eventbus.Event{
						Method:       http.MethodPost,
						Path:         "/v1/chat/completions",
						Status:       http.StatusOK,
						RequestBody:  []byte(`{"prompt":"` + promptMarker + `"}`),
						ResponseBody: []byte(`{"answer":"` + answerMarker + `"}`),
					})
				}
				return strings.Contains(logs.String(), tt.wantEntry)
			}, 10*time.Second, 50*time.Millisecond)
			cancel()
			require.NoError(t, <-done)

			text := logs.String()
			assert.True(t, sawPrompt.Load(), "the request to Helicone still has the prompt")
			assert.GreaterOrEqual(t, requests.Load(), tt.wantRequests)
			assert.Contains(t, text, failedRunID)
			if tt.status != 0 {
				assert.Contains(t, text, fmt.Sprintf("status %d", tt.status))
			}
			if tt.wantRequests == 1 {
				assert.NotContains(t, text, "retrying")
			}
			for _, secret := range []string{promptMarker, answerMarker, keyMarker, errorMarker} {
				for i := 0; i+4 <= len(secret); i++ {
					if part := secret[i : i+4]; strings.Contains(text, part) {
						t.Errorf("the log shows the part %q of %q:\n%s", part, secret, text)
						break
					}
				}
			}
		})
	}
}

func TestHelicone_SendEvents_EdgeCases(t *testing.T) {
	t.Parallel()

	// Test empty events slice
	t.Run("empty events", func(t *testing.T) {
		p := NewHeliconePlugin()
		if err := p.Init(map[string]string{"api-key": "test-key", "endpoint": "http://test.example"}); err != nil {
			t.Fatalf("init: %v", err)
		}

		err := p.SendEvents(context.Background(), []dispatcher.EventPayload{})
		if err != nil {
			t.Fatalf("SendEvents with empty slice should not error, got %v", err)
		}
	})

	// Test events with empty output
	t.Run("events with empty output", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Fatalf("Should not receive any requests for events with empty output")
		}))
		defer srv.Close()

		p := NewHeliconePlugin()
		if err := p.Init(map[string]string{"api-key": "test-key", "endpoint": srv.URL}); err != nil {
			t.Fatalf("init: %v", err)
		}
		p.client = srv.Client()

		// Event with empty output and empty OutputBase64
		events := []dispatcher.EventPayload{
			{
				RunID:        "test-run-1",
				Output:       []byte{},
				OutputBase64: "",
				Metadata:     map[string]any{"path": "/v1/chat/completions"},
			},
		}

		err := p.SendEvents(context.Background(), events)
		if err != nil {
			t.Fatalf("SendEvents should succeed even when skipping events, got %v", err)
		}
	})

	// Test mixed events (some with output, some without)
	t.Run("mixed events", func(t *testing.T) {
		requestCount := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestCount++
			if r.Header.Get("Authorization") == "Bearer test-key" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`ok`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
		}))
		defer srv.Close()

		p := NewHeliconePlugin()
		if err := p.Init(map[string]string{"api-key": "test-key", "endpoint": srv.URL}); err != nil {
			t.Fatalf("init: %v", err)
		}
		p.client = srv.Client()

		events := []dispatcher.EventPayload{
			{
				RunID:        "test-run-1",
				Output:       []byte{}, // Empty output - should be skipped
				OutputBase64: "",
				Metadata:     map[string]any{"path": "/v1/chat/completions"},
			},
			{
				RunID:        "test-run-2",
				Output:       []byte(`{"choices":[{"message":{"content":"Hello"}}]}`),
				OutputBase64: "",
				Metadata:     map[string]any{"path": "/v1/chat/completions"},
			},
		}

		err := p.SendEvents(context.Background(), events)
		if err != nil {
			t.Fatalf("SendEvents should succeed, got %v", err)
		}

		// Should only receive 1 request (for the event with output)
		if requestCount != 1 {
			t.Fatalf("Expected 1 request, got %d", requestCount)
		}
	})

	// Test error in payload creation
	t.Run("payload creation error", func(t *testing.T) {
		p := NewHeliconePlugin()
		if err := p.Init(map[string]string{"api-key": "test-key", "endpoint": "http://test.example"}); err != nil {
			t.Fatalf("init: %v", err)
		}

		// Create an event that will cause payload creation to fail
		events := []dispatcher.EventPayload{
			{
				RunID:        "test-run-1",
				Output:       []byte(`invalid json`),
				OutputBase64: "",
				Metadata:     map[string]any{"path": "/v1/chat/completions"},
			},
		}

		err := p.SendEvents(context.Background(), events)
		if err == nil {
			t.Fatal("Expected error from payload creation")
		}
	})
}
