package middleware

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sofatutor/llm-proxy/internal/dispatcher"
	"github.com/sofatutor/llm-proxy/internal/eventbus"
	"github.com/sofatutor/llm-proxy/internal/logging"
	"github.com/stretchr/testify/require"
)

const usageEvents = `data: {"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":2,"total_tokens":13}}` + "\n\ndata: [DONE]\n\n"

// sseStream returns a chat completion stream of exactly size bytes that ends with the usage chunk.
// Its text consists of three-byte characters.
func sseStream(t *testing.T, size int) string {
	t.Helper()
	chunk := `data: {"choices":[{"delta":{"content":"` + strings.Repeat("€", 100) + `"}}]}` + "\n\n"
	fill := size - len(usageEvents)
	body := strings.Repeat(chunk, fill/len(chunk))
	pad := fill - len(body)
	if pad == 1 {
		t.Fatalf("size %d leaves no room for a comment line", size)
	}
	if pad > 0 {
		body = ":" + strings.Repeat("x", pad-2) + "\n" + body
	}
	return body + usageEvents
}

// captureEvent sends body through the middleware in writes of the given size and returns the event.
func captureEvent(t *testing.T, headers map[string]string, body string, writeSize int, limit int64) eventbus.Event {
	t.Helper()
	bus := eventbus.NewInMemoryEventBus(1)
	defer bus.Stop()
	events := bus.Subscribe()
	mw := NewObservabilityMiddleware(ObservabilityConfig{Enabled: true, EventBus: bus, MaxResponseBodyBytes: limit}, nil)
	rr := httptest.NewRecorder()
	mw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetCallerIdentity(r.Context(), "p1", "token")
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		for rest := body; rest != ""; {
			n := min(writeSize, len(rest))
			_, _ = w.Write([]byte(rest[:n]))
			rest = rest[n:]
		}
	})).ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	require.Equal(t, body, rr.Body.String(), "the client receives the full body")
	select {
	case evt := <-events:
		return evt
	case <-time.After(5 * time.Second):
		t.Fatal("event not received")
		return eventbus.Event{}
	}
}

func requireProviderUsage(t *testing.T, evt eventbus.Event) {
	t.Helper()
	payload, err := dispatcher.NewDefaultEventTransformer(false).Transform(evt)
	require.NoError(t, err)
	require.Equal(t, &dispatcher.TokensUsage{Prompt: 11, Completion: 2}, payload.TokensUsage)
	require.Contains(t, string(payload.Output), `"object"`, "the output is the merged completion")
}

func TestObservabilityMiddleware_LongStreamKeepsUsage(t *testing.T) {
	headers := map[string]string{"Content-Type": "Text/Event-Stream; charset=utf-8"}
	// Three consecutive sizes move the start of the tail through every byte of a character, and
	// three consecutive limits do the same for the end of the head.
	for _, size := range []int{400 * 1024, 400*1024 + 1, 400*1024 + 2} {
		for _, limit := range []int64{0, 256*1024 + 1, 256*1024 + 2} {
			for _, writeSize := range []int{700, 32 * 1024, size} {
				evt := captureEvent(t, headers, sseStream(t, size), writeSize, limit)
				require.True(t, utf8.Valid(evt.ResponseBody))
				require.Equal(t, 1, strings.Count(string(evt.ResponseBody), "\n"+truncationMarker))
				require.LessOrEqual(t, len(evt.ResponseBody), 256*1024+2+len(truncationMarker)+maxTailBytes)
				requireProviderUsage(t, evt)
			}
		}
	}
}

func TestObservabilityMiddleware_TailJoinsCaptureWhenNothingWasDropped(t *testing.T) {
	headers := map[string]string{"Content-Type": "text/event-stream"}
	const limit = 32 * 1024
	for name, past := range map[string]int{
		"limit splits the usage line": len(usageEvents) / 2,
		"limit splits the text":       1000,
		"tail is full":                maxTailBytes,
	} {
		for _, writeSize := range []int{700, limit + past} {
			t.Run(name, func(t *testing.T) {
				stream := sseStream(t, limit+past)
				evt := captureEvent(t, headers, stream, writeSize, limit)
				require.Equal(t, stream, string(evt.ResponseBody))
				requireProviderUsage(t, evt)
			})
		}
	}
	t.Run("one byte more is dropped", func(t *testing.T) {
		evt := captureEvent(t, headers, sseStream(t, limit+maxTailBytes+1), 700, limit)
		require.Contains(t, string(evt.ResponseBody), truncationMarker)
		requireProviderUsage(t, evt)
	})
}

func TestObservabilityMiddleware_TruncatedStreamWithoutLineBreaks(t *testing.T) {
	evt := captureEvent(t, map[string]string{"Content-Type": "text/event-stream"}, strings.Repeat("€", 20*1024), 700, 1024)
	require.Equal(t, truncationMarker, string(evt.ResponseBody))
}

func TestObservabilityMiddleware_NoTailForOtherResponses(t *testing.T) {
	for name, headers := range map[string]map[string]string{
		"json":              {"Content-Type": "application/json"},
		"compressed stream": {"Content-Type": "text/event-stream", "Content-Encoding": "gzip"},
	} {
		t.Run(name, func(t *testing.T) {
			evt := captureEvent(t, headers, strings.Repeat("a", 3000), 700, 1000)
			require.Equal(t, strings.Repeat("a", 1000), string(evt.ResponseBody))
		})
	}
}

func TestSetRequestContent_LimitsModelLength(t *testing.T) {
	for name, tc := range map[string]struct{ model, want string }{
		"normal name":                    {"gpt-4o-mini", "gpt-4o-mini"},
		"name at the limit":              {strings.Repeat("a", 256), strings.Repeat("a", 256)},
		"longer name":                    {strings.Repeat("a", 257), strings.Repeat("a", 256)},
		"character that ends at limit":   {strings.Repeat("a", 253) + "€€", strings.Repeat("a", 253) + "€"},
		"character that crosses a limit": {strings.Repeat("a", 254) + "€", strings.Repeat("a", 254)},
	} {
		t.Run(name, func(t *testing.T) {
			details := &callDetails{}
			SetRequestContent(context.WithValue(t.Context(), callDetailsKey{}, details), tc.model, 2)
			require.Equal(t, tc.want, details.model)
			require.True(t, utf8.ValidString(details.model))
			require.Equal(t, 2, details.imageInputs)
		})
	}
}

func TestObservabilityMiddleware_NonStreaming(t *testing.T) {
	bus := eventbus.NewInMemoryEventBus(10)
	mw := NewObservabilityMiddleware(ObservabilityConfig{Enabled: true, EventBus: bus}, nil)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetCallerIdentity(r.Context(), "p1", "token")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	wrapped := mw.Middleware()(handler)

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Header.Set("X-Request-ID", "req1")
	rr := httptest.NewRecorder()

	// Subscribe before invoking handler to avoid racing with async publish
	ch := bus.Subscribe()
	wrapped.ServeHTTP(rr, req)

	select {
	case evt := <-ch:
		require.Equal(t, "req1", evt.RequestID)
		require.Equal(t, http.StatusOK, evt.Status)
		require.Equal(t, "ok", string(evt.ResponseBody))
	case <-time.After(time.Second):
		t.Fatal("event not received")
	}
}

func TestObservabilityMiddleware_NoEventWithoutCallerIdentity(t *testing.T) {
	bus := eventbus.NewInMemoryEventBus(1)
	defer bus.Stop()
	mw := NewObservabilityMiddleware(ObservabilityConfig{Enabled: true, EventBus: bus}, nil)
	rr := httptest.NewRecorder()
	mw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})).ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/test", strings.NewReader("prompt")))

	require.Equal(t, http.StatusUnauthorized, rr.Code)
	// The middleware publishes before it returns, so the counters need no waiting.
	published, dropped := bus.Stats()
	require.Zero(t, published+dropped)
}

func TestObservabilityMiddleware_Streaming(t *testing.T) {
	bus := eventbus.NewInMemoryEventBus(10)
	mw := NewObservabilityMiddleware(ObservabilityConfig{Enabled: true, EventBus: bus}, nil)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetCallerIdentity(r.Context(), "p1", "token")
		w.Header().Set("Content-Type", "text/event-stream")
		f, ok := w.(http.Flusher)
		require.True(t, ok)
		for i := 0; i < 3; i++ {
			_, _ = io.WriteString(w, "data: foo\n\n")
			f.Flush()
		}
	})

	wrapped := mw.Middleware()(handler)

	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	req.Header.Set("X-Request-ID", "req2")
	rr := httptest.NewRecorder()

	// Subscribe before invoking handler to avoid racing with async publish
	ch := bus.Subscribe()
	wrapped.ServeHTTP(rr, req)

	select {
	case evt := <-ch:
		require.Equal(t, 3*len("data: foo\n\n"), len(evt.ResponseBody))
		require.Equal(t, "req2", evt.RequestID)
	case <-time.After(time.Second):
		t.Fatal("event not received")
	}
}

func TestObservabilityMiddleware_Disabled(t *testing.T) {
	bus := eventbus.NewInMemoryEventBus(10)
	mw := NewObservabilityMiddleware(ObservabilityConfig{Enabled: false, EventBus: bus}, nil)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetCallerIdentity(r.Context(), "p1", "token")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	wrapped := mw.Middleware()(handler)

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	rr := httptest.NewRecorder()

	wrapped.ServeHTTP(rr, req)

	select {
	case <-bus.Subscribe():
		t.Fatal("event should not be emitted when disabled")
	case <-time.After(100 * time.Millisecond):
		// pass
	}
}

func TestObservabilityMiddleware_NilEventBus(t *testing.T) {
	mw := NewObservabilityMiddleware(ObservabilityConfig{Enabled: true, EventBus: nil}, nil)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetCallerIdentity(r.Context(), "p1", "token")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	wrapped := mw.Middleware()(handler)

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	rr := httptest.NewRecorder()

	wrapped.ServeHTTP(rr, req)
	// Should not panic or emit events
}

// mockResponseWriter for error simulation

type mockResponseWriter struct {
	http.ResponseWriter
	writeErr error
	wrote    []byte
}

func (m *mockResponseWriter) Write(b []byte) (int, error) {
	m.wrote = append(m.wrote, b...)
	if m.writeErr != nil {
		return 0, m.writeErr
	}
	return len(b), nil
}

func (m *mockResponseWriter) Header() http.Header {
	return http.Header{}
}

func (m *mockResponseWriter) WriteHeader(statusCode int) {}

func TestCaptureResponseWriter_Write_Error(t *testing.T) {
	mrw := &mockResponseWriter{writeErr: io.ErrClosedPipe}
	crw := &captureResponseWriter{ResponseWriter: mrw}
	n, err := crw.Write([]byte("fail"))
	if err != io.ErrClosedPipe {
		t.Errorf("expected error from underlying Write, got %v", err)
	}
	if n != 0 {
		t.Errorf("expected 0 bytes written, got %d", n)
	}
	if crw.body.String() != "fail" {
		t.Errorf("expected body to be captured even on error")
	}
}

// --- Helpers for interface delegation tests ---
var flushedFlag *bool

type testFlusher struct{ http.ResponseWriter }

func (f *testFlusher) Flush() {
	if flushedFlag != nil {
		*flushedFlag = true
	}
}

type hijacker struct {
	http.ResponseWriter
	called *bool
}

func (h *hijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h.called != nil {
		*h.called = true
	}
	return nil, nil, nil
}

type pusher struct {
	http.ResponseWriter
	called *bool
}

func (p *pusher) Push(target string, opts *http.PushOptions) error {
	if p.called != nil {
		*p.called = true
	}
	return nil
}

func TestCaptureResponseWriter_Flush_Delegation(t *testing.T) {
	flushed := false
	flushedFlag = &flushed
	crw := &captureResponseWriter{ResponseWriter: &testFlusher{}}
	crw.Flush()
	if !flushed {
		t.Error("Flush was not delegated")
	}
	flushedFlag = nil
}

func TestCaptureResponseWriter_Hijack_Supported(t *testing.T) {
	called := false
	crw := &captureResponseWriter{ResponseWriter: &hijacker{called: &called}}
	_, _, err := crw.Hijack()
	if err != nil {
		t.Errorf("expected nil error, got %v", err)
	}
	if !called {
		t.Error("Hijack was not delegated")
	}
}

func TestCaptureResponseWriter_Push_Supported(t *testing.T) {
	called := false
	crw := &captureResponseWriter{ResponseWriter: &pusher{called: &called}}
	err := crw.Push("/foo", nil)
	if err != nil {
		t.Errorf("expected nil error, got %v", err)
	}
	if !called {
		t.Error("Push was not delegated")
	}
}

func TestCaptureResponseWriter_Hijack_Unsupported(t *testing.T) {
	rw := httptest.NewRecorder()
	crw := &captureResponseWriter{ResponseWriter: rw}
	conn, buf, err := crw.Hijack()
	if err == nil || conn != nil || buf != nil {
		t.Errorf("expected error and nils, got: %v, %v, %v", conn, buf, err)
	}
}

func TestCaptureResponseWriter_Push_Unsupported(t *testing.T) {
	rw := httptest.NewRecorder()
	crw := &captureResponseWriter{ResponseWriter: rw}
	err := crw.Push("/foo", nil)
	if !errors.Is(err, http.ErrNotSupported) {
		t.Errorf("expected http.ErrNotSupported, got: %v", err)
	}
}

func TestCloneHeader(t *testing.T) {
	h := http.Header{"Foo": {"bar", "baz"}}
	cloned := cloneHeader(h)
	if len(cloned) != 1 || len(cloned["Foo"]) != 2 || cloned["Foo"][0] != "bar" || cloned["Foo"][1] != "baz" {
		t.Errorf("cloneHeader did not clone correctly: %v", cloned)
	}
	cloned["Foo"][0] = "changed"
	if h["Foo"][0] == "changed" {
		t.Error("cloneHeader did not deep copy slice")
	}
}

func TestCaptureResponseWriter_Flush(t *testing.T) {
	rw := httptest.NewRecorder()
	crw := &captureResponseWriter{ResponseWriter: rw}
	// Should not panic
	crw.Flush()
}

func TestObservabilityMiddleware_RequestBodyHandling(t *testing.T) {
	bus := eventbus.NewInMemoryEventBus(10)
	mw := NewObservabilityMiddleware(ObservabilityConfig{Enabled: true, EventBus: bus}, nil)

	tests := []struct {
		name       string
		method     string
		body       string
		expectBody bool
	}{
		{"POST with body", http.MethodPost, `{"test": "data"}`, true},
		{"PUT with body", http.MethodPut, `{"test": "data"}`, true},
		{"PATCH with body", http.MethodPatch, `{"test": "data"}`, true},
		{"GET no body capture", http.MethodGet, `{"test": "data"}`, false},
		{"DELETE no body capture", http.MethodDelete, `{"test": "data"}`, false},
		{"POST with empty body", http.MethodPost, "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				SetCallerIdentity(r.Context(), "p1", "token")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("ok"))
			})

			wrapped := mw.Middleware()(handler)

			var req *http.Request
			if tt.body != "" {
				req = httptest.NewRequest(tt.method, "/test", bytes.NewBufferString(tt.body))
			} else {
				req = httptest.NewRequest(tt.method, "/test", nil)
			}
			req.Header.Set("X-Request-ID", "req1")
			rr := httptest.NewRecorder()

			ch := bus.Subscribe()
			wrapped.ServeHTTP(rr, req)

			select {
			case evt := <-ch:
				if tt.expectBody && tt.body != "" {
					require.Equal(t, tt.body, string(evt.RequestBody))
				} else if !tt.expectBody {
					require.Empty(t, evt.RequestBody)
				}
			case <-time.After(time.Second):
				t.Fatal("event not received")
			}
		})
	}
}

func TestObservabilityMiddleware_RequestIDResolution(t *testing.T) {
	bus := eventbus.NewInMemoryEventBus(10)
	mw := NewObservabilityMiddleware(ObservabilityConfig{Enabled: true, EventBus: bus}, nil)

	tests := []struct {
		name          string
		headerReqID   string
		contextReqID  string
		responseReqID string
		expectedReqID string
	}{
		{"from request header", "req-header", "", "", "req-header"},
		{"from context when no header", "", "req-context", "", "req-context"},
		{"from response header when no header or context", "", "", "req-response", "req-response"},
		{"header takes precedence", "req-header", "req-context", "req-response", "req-header"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.responseReqID != "" {
					w.Header().Set("X-Request-ID", tt.responseReqID)
				}
				SetCallerIdentity(r.Context(), "p1", "token")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("ok"))
			})

			wrapped := mw.Middleware()(handler)

			req := httptest.NewRequest(http.MethodGet, "/test", nil)
			if tt.headerReqID != "" {
				req.Header.Set("X-Request-ID", tt.headerReqID)
			}
			if tt.contextReqID != "" {
				ctx := logging.WithRequestID(req.Context(), tt.contextReqID)
				req = req.WithContext(ctx)
			}
			rr := httptest.NewRecorder()

			ch := bus.Subscribe()
			wrapped.ServeHTTP(rr, req)

			select {
			case evt := <-ch:
				require.Equal(t, tt.expectedReqID, evt.RequestID)
			case <-time.After(time.Second):
				t.Fatal("event not received")
			}
		})
	}
}

func TestObservabilityMiddleware_RequestBodyReadError(t *testing.T) {
	bus := eventbus.NewInMemoryEventBus(10)
	mw := NewObservabilityMiddleware(ObservabilityConfig{Enabled: true, EventBus: bus}, nil)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetCallerIdentity(r.Context(), "p1", "token")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	wrapped := mw.Middleware()(handler)

	// Create a reader that will error on read
	errorReader := &errorReader{err: io.ErrUnexpectedEOF}
	req := httptest.NewRequest(http.MethodPost, "/test", errorReader)
	req.Header.Set("X-Request-ID", "req1")
	rr := httptest.NewRecorder()

	ch := bus.Subscribe()
	wrapped.ServeHTTP(rr, req)

	select {
	case evt := <-ch:
		// Should still emit event even with body read error
		require.Equal(t, "req1", evt.RequestID)
		require.Empty(t, evt.RequestBody) // Body should be empty due to read error
	case <-time.After(time.Second):
		t.Fatal("event not received")
	}
}

// errorReader simulates a reader that fails
type errorReader struct {
	err error
}

func (e *errorReader) Read(p []byte) (n int, err error) {
	return 0, e.err
}

func (e *errorReader) Close() error {
	return nil
}

func TestObservabilityMiddleware_CacheHitSkipsPublish(t *testing.T) {
	bus := eventbus.NewInMemoryEventBus(10)
	mw := NewObservabilityMiddleware(ObservabilityConfig{Enabled: true, EventBus: bus}, nil)

	tests := []struct {
		name        string
		cacheHeader string
		shouldSkip  bool
	}{
		{"cache hit skips publish", "hit", true},
		{"conditional hit skips publish", "conditional-hit", true},
		{"HIT uppercase skips publish", "HIT", true},
		{"cache miss publishes event", "miss", false},
		{"no cache header publishes event", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.cacheHeader != "" {
					w.Header().Set("X-PROXY-CACHE", tt.cacheHeader)
				}
				SetCallerIdentity(r.Context(), "p1", "token")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("ok"))
			})

			wrapped := mw.Middleware()(handler)

			req := httptest.NewRequest(http.MethodGet, "/test", nil)
			req.Header.Set("X-Request-ID", "req1")
			rr := httptest.NewRecorder()

			ch := bus.Subscribe()
			wrapped.ServeHTTP(rr, req)

			select {
			case <-ch:
				if tt.shouldSkip {
					t.Fatal("event should not be emitted for cache hit")
				}
			case <-time.After(100 * time.Millisecond):
				if !tt.shouldSkip {
					t.Fatal("event should have been emitted")
				}
			}
		})
	}
}
