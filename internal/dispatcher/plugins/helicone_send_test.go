package plugins

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sofatutor/llm-proxy/internal/dispatcher"
	"github.com/stretchr/testify/assert"
)

func TestHelicone_RefusedEventDoesNotAffectOthers(t *testing.T) {
	for _, workers := range []int{1, 20} {
		var mu sync.Mutex
		requests := map[string]int{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			id := strings.Join(requestIDs(body), ",")
			mu.Lock()
			defer mu.Unlock()
			requests[id]++
			switch {
			case id == "refused":
				w.WriteHeader(http.StatusBadRequest)
			case id == "broken", id == "flaky" && requests[id] < 3:
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))
		defer srv.Close()

		logger, logs := captureLogs(t)
		service, stop := startService(t, "helicone", srv.URL, "invented-key", workers,
			chatEvents("r0", "refused", "r1", "broken", "r2", "flaky", "r3"), logger)
		requireStats(t, service, 2, 5)
		stop()

		mu.Lock()
		assert.Equal(t, map[string]int{"r0": 1, "r1": 1, "r2": 1, "r3": 1, "refused": 1, "broken": 4, "flaky": 3}, requests)
		mu.Unlock()
		for id, want := range map[string]int{"refused": 1, "broken": 1, "flaky": 0, "r0": 0} {
			assert.Equal(t, want, strings.Count(logs.String(), `"request_ids":["`+id+`"]`), "drop entries of %s", id)
		}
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
