package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

	"github.com/mfittko/gway/internal/dispatcher"
	"github.com/mfittko/gway/internal/eventbus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const failedRunID = "invented-run-id"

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

// captureLogs returns a logger and a buffer that also gets the lines of the standard logger.
// The test must not run in parallel.
func captureLogs(t *testing.T) (*zap.Logger, *lockedBuffer) {
	t.Helper()
	logs := &lockedBuffer{}
	oldOutput := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(oldOutput) })
	return zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(logs), zapcore.DebugLevel)), logs
}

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

// filledBus delivers its events to one subscriber.
type filledBus []eventbus.Event

func (b filledBus) Publish(context.Context, eventbus.Event) {}

func (b filledBus) Subscribe() <-chan eventbus.Event {
	ch := make(chan eventbus.Event, len(b))
	for _, evt := range b {
		ch <- evt
	}
	return ch
}

func (b filledBus) Stop() {}

// chatEvents returns one event for each request ID.
func chatEvents(requestIDs ...string) filledBus {
	var events filledBus
	for _, id := range requestIDs {
		events = append(events, eventbus.Event{
			RequestID:    id,
			Method:       http.MethodPost,
			Path:         "/v1/chat/completions",
			Status:       http.StatusOK,
			RequestBody:  []byte(`{"model":"invented"}`),
			ResponseBody: []byte(`{"answer":"invented"}`),
		})
	}
	return events
}

// startService sends the events through the plugin. Each request holds one event.
// The returned function stops the service.
func startService(t *testing.T, name, endpoint, key string, workers int, events filledBus, logger *zap.Logger) (*dispatcher.Service, func()) {
	t.Helper()
	plugin, err := NewPlugin(name)
	require.NoError(t, err)
	require.NoError(t, plugin.Init(map[string]string{"api-key": key, "endpoint": endpoint}))
	service, err := dispatcher.NewServiceWithBus(dispatcher.Config{
		BatchSize:        1,
		Workers:          workers,
		RetryAttempts:    3,
		RetryBackoff:     time.Millisecond,
		Plugin:           plugin,
		EventTransformer: fixedRunIDTransformer{dispatcher.NewDefaultEventTransformer(true)},
	}, logger, events)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx, false) }()
	stop := sync.OnceFunc(func() {
		cancel()
		assert.NoError(t, <-done)
	})
	t.Cleanup(stop)
	return service, stop
}

// requireStats waits until the service has sent and dropped the given numbers of events.
func requireStats(t *testing.T, service *dispatcher.Service, wantDropped, wantSent int64) {
	t.Helper()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		_, dropped, sent := service.Stats()
		assert.Equal(c, []int64{wantDropped, wantSent}, []int64{dropped, sent}, "dropped and sent events")
	}, 10*time.Second, 5*time.Millisecond)
}

func TestSendEvents_StatusRule(t *testing.T) {
	const (
		accepted = "accepted"
		wait     = "wait"
		refused  = "refused"
		limited  = "limited retries"
	)
	want := map[int]string{
		200: accepted, 201: accepted, 204: accepted,
		0: wait, 401: wait, 402: wait, 403: wait, 404: wait, 405: wait, 408: wait, 429: wait, 502: wait, 503: wait, 504: wait,
		400: refused, 413: refused, 422: refused,
		500: limited, 501: limited, 418: limited, 409: limited,
		300: wait, 301: wait, 302: wait, 303: wait, 304: wait, 307: wait, 308: wait,
	}
	event := dispatcher.EventPayload{RunID: "r1", Output: json.RawMessage(`{}`)}
	for _, name := range []string{"helicone", "lunary"} {
		for status, wantAction := range want { // 0: the server closes the connection
			t.Run(fmt.Sprintf("%s status %d", name, status), func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "Bearer invented-key", r.Header.Get("Authorization"))
					assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
					if status == 0 {
						panic(http.ErrAbortHandler) // closes the connection without an answer
					}
					if r.URL.Path == "/redirected" {
						t.Errorf("the plugin followed the redirect with a %s", r.Method)
						return
					}
					w.Header().Set("Location", "/redirected") // only a 3xx status uses it
					w.WriteHeader(status)
				}))
				defer srv.Close()
				plugin, err := NewPlugin(name)
				require.NoError(t, err)
				require.NoError(t, plugin.Init(map[string]string{"api-key": "invented-key", "endpoint": srv.URL}))

				err = plugin.SendEvents(context.Background(), []dispatcher.EventPayload{event})

				got := wait
				var permanent *dispatcher.PermanentBackendError
				switch {
				case err == nil:
					got = accepted
				case errors.As(err, &permanent) && permanent.Retry:
					got = limited
				case errors.As(err, &permanent):
					got = refused
				}
				assert.Equal(t, wantAction, got, "error: %v", err)
				if err != nil && status != 0 {
					assert.EqualError(t, err, fmt.Sprintf("%s API returned status %d", name, status))
				}
			})
		}
	}
}

func TestSendEvents_EncodingFailureIsPermanent(t *testing.T) {
	bad := map[string]any{"fn": func() {}}
	event := dispatcher.EventPayload{RunID: "r1", Metadata: bad}
	file := NewFilePlugin()
	require.NoError(t, file.Init(map[string]string{"endpoint": t.TempDir() + "/events.jsonl"}))
	defer func() { _ = file.Close() }()

	for name, err := range map[string]error{
		"file":     file.SendEvents(context.Background(), []dispatcher.EventPayload{event}),
		"lunary":   NewLunaryPlugin().SendEvents(context.Background(), []dispatcher.EventPayload{event}),
		"helicone": NewHeliconePlugin().sendHeliconeEvent(context.Background(), bad),
	} {
		var permanent *dispatcher.PermanentBackendError
		if !errors.As(err, &permanent) || permanent.Retry {
			t.Errorf("%s: expected a PermanentBackendError without Retry, got %T: %v", name, err, err)
		}
	}
}

func TestFailedDeliveryIsLoggedWithoutContent(t *testing.T) {
	// Invented values. The second letter makes every piece of four characters belong to one marker only.
	const promptMarker = "QPA1QPB2QPC3QPD4QPE5QP"
	const answerMarker = "QNA1QNB2QNC3QND4QNE5QN"
	const keyMarker = "QKA1QKB2QKC3QKD4QKE5QK"
	const errorMarker = "QEA1QEB2QEC3QED4QEE5QE"
	const dropEntry = "Dropping events that the backend does not accept"
	const retryEntry = "Failed to send batch, retrying"

	tests := []struct {
		name      string
		plugins   []string
		status    int // 0: the server closes the connection
		wantEntry string
	}{
		{"status 302", []string{"helicone", "lunary"}, http.StatusFound, retryEntry},
		{"status 400", []string{"helicone", "lunary"}, http.StatusBadRequest, dropEntry},
		{"status 429", []string{"helicone", "lunary"}, http.StatusTooManyRequests, retryEntry},
		{"status 500", []string{"helicone", "lunary"}, http.StatusInternalServerError, dropEntry},
		{"closed connection", []string{"helicone", "lunary"}, 0, retryEntry},
		{"refused in the results", []string{"lunary"}, http.StatusOK, dropEntry},
	}
	for _, tt := range tests {
		for _, name := range tt.plugins {
			t.Run(name+" "+tt.name, func(t *testing.T) {
				var sawPrompt atomic.Bool
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					sawPrompt.Store(bytes.Contains(body, []byte(promptMarker)))
					if tt.status == 0 {
						panic(http.ErrAbortHandler) // closes the connection without an answer
					}
					w.Header().Set("Location", "/"+errorMarker) // only a 3xx status uses it
					w.WriteHeader(tt.status)
					_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{map[string]any{
						"success": false,
						"error":   errorMarker + r.Header.Get("Authorization") + string(body),
					}}})
				}))
				defer srv.Close()

				logger, logs := captureLogs(t)
				_, stop := startService(t, name, srv.URL, keyMarker, 1, filledBus{{
					RequestID:    "invented-request-id",
					Method:       http.MethodPost,
					Path:         "/v1/chat/completions",
					Status:       http.StatusOK,
					RequestBody:  []byte(`{"prompt":"` + promptMarker + `"}`),
					ResponseBody: []byte(`{"answer":"` + answerMarker + `"}`),
				}}, logger)
				require.Eventually(t, func() bool { return strings.Contains(logs.String(), tt.wantEntry) }, 10*time.Second, 5*time.Millisecond)
				stop()

				text := logs.String()
				assert.True(t, sawPrompt.Load(), "the request to the backend still has the prompt")
				if tt.wantEntry == dropEntry {
					assert.Contains(t, text, "invented-request-id")
				}
				if name == "helicone" {
					assert.Contains(t, text, failedRunID)
				}
				if tt.status >= 300 {
					assert.Contains(t, text, fmt.Sprintf("status %d", tt.status))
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
}

func TestSendEvents_ParallelRequests(t *testing.T) {
	const workers = 20
	for _, name := range []string{"helicone", "lunary"} {
		t.Run(name, func(t *testing.T) {
			var active, most atomic.Int32
			release := make(chan struct{})
			var mu sync.Mutex
			seen := map[string]int{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				most.Store(max(most.Load(), active.Add(1)))
				ids := requestIDs(body)
				if len(ids) != 1 {
					t.Errorf("expected one event in the request, got %v", ids)
				}
				for _, id := range ids {
					seen[id]++
				}
				mu.Unlock()
				<-release
				active.Add(-1)
			}))
			defer srv.Close()
			releaseAll := sync.OnceFunc(func() { close(release) })
			defer releaseAll()

			var ids []string
			want := map[string]int{}
			for i := range 45 {
				ids = append(ids, fmt.Sprintf("r%d", i))
				want[ids[i]] = 1
			}
			service, _ := startService(t, name, srv.URL, "invented-key", workers, chatEvents(ids...), zap.NewNop())
			require.Eventually(t, func() bool { return active.Load() == workers }, 10*time.Second, 5*time.Millisecond)
			require.Never(t, func() bool { return active.Load() > workers }, 50*time.Millisecond, 5*time.Millisecond)
			releaseAll()
			requireStats(t, service, 0, 45)
			assert.Equal(t, int32(workers), most.Load())
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, want, seen)
		})
	}
}

// requestIDs returns the request IDs of a request to Helicone or Lunary.
func requestIDs(body []byte) []string {
	var helicone struct {
		ProviderRequest struct {
			Meta map[string]string `json:"meta"`
		} `json:"providerRequest"`
	}
	if json.Unmarshal(body, &helicone) == nil {
		return []string{helicone.ProviderRequest.Meta["request_id"]}
	}
	var lunary []struct {
		Metadata struct {
			RequestID string `json:"request_id"`
		} `json:"metadata"`
	}
	_ = json.Unmarshal(body, &lunary)
	var ids []string
	for _, event := range lunary {
		ids = append(ids, event.Metadata.RequestID)
	}
	return ids
}
