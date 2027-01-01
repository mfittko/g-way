package middleware

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mfittko/gway/internal/eventbus"
	"github.com/mfittko/gway/internal/logging"
	"github.com/mfittko/gway/internal/obfuscate"
	"go.uber.org/zap"
)

// Middleware defines a function that wraps an http.Handler.
type Middleware func(http.Handler) http.Handler

// ObservabilityConfig controls the behavior of the observability middleware.
type ObservabilityConfig struct {
	Enabled  bool
	EventBus eventbus.EventBus
	// MaxRequestBodyBytes limits request body capture for observability events. 0 means "use default".
	MaxRequestBodyBytes int64
	// MaxResponseBodyBytes limits response body capture for observability events. 0 means "use default".
	// A longer uncompressed event stream also keeps its last 16 KB.
	MaxResponseBodyBytes int64
}

// ObservabilityMiddleware captures request/response data and forwards it to an event bus.
type ObservabilityMiddleware struct {
	cfg    ObservabilityConfig
	logger *zap.Logger
}

// NewObservabilityMiddleware creates a new ObservabilityMiddleware instance.
func NewObservabilityMiddleware(cfg ObservabilityConfig, logger *zap.Logger) *ObservabilityMiddleware {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &ObservabilityMiddleware{cfg: cfg, logger: logger}
}

type callDetailsKey struct{}

// callDetails carries what the proxy handler learns about a call back to the outer middleware.
type callDetails struct {
	projectID   string
	tokenID     string
	model       string
	imageInputs int
}

// IsObserved reports whether the observability middleware publishes an event for the request of ctx.
func IsObserved(ctx context.Context) bool {
	_, ok := ctx.Value(callDetailsKey{}).(*callDetails)
	return ok
}

// SetCallerIdentity records the project and the obfuscated token of a request for its event.
// It does nothing when the observability middleware did not prepare ctx.
func SetCallerIdentity(ctx context.Context, projectID, rawToken string) {
	if d, ok := ctx.Value(callDetailsKey{}).(*callDetails); ok {
		d.projectID = projectID
		d.tokenID = obfuscate.ObfuscateTokenGeneric(rawToken)
	}
}

// maxModelBytes limits the client's model string in an event.
const maxModelBytes = 256

// SetRequestContent records the requested model and the number of image inputs of a request for its event.
// It cuts a model that is longer than maxModelBytes at a character boundary.
// It does nothing when the observability middleware did not prepare ctx.
func SetRequestContent(ctx context.Context, model string, imageInputs int) {
	if d, ok := ctx.Value(callDetailsKey{}).(*callDetails); ok {
		if len(model) > maxModelBytes {
			end := maxModelBytes
			for end > 0 && !utf8.RuneStart(model[end]) {
				end--
			}
			model = strings.Clone(model[:end]) // the copy releases the full string
		}
		d.model = model
		d.imageInputs = imageInputs
	}
}

// Middleware returns the http middleware function.
func (m *ObservabilityMiddleware) Middleware() Middleware {
	if !m.cfg.Enabled || m.cfg.EventBus == nil {
		return func(next http.Handler) http.Handler { return next }
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			maxReq := m.cfg.MaxRequestBodyBytes
			if maxReq <= 0 {
				maxReq = 64 * 1024 // default 64KB
			}
			maxResp := m.cfg.MaxResponseBodyBytes
			if maxResp <= 0 {
				maxResp = 256 * 1024 // default 256KB
			}

			crw := &captureResponseWriter{ResponseWriter: w, statusCode: http.StatusOK, maxBodyBytes: maxResp}

			var reqBody []byte
			if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
				if r.Body != nil {
					// Capture only up to maxReq bytes without consuming the downstream body.
					// We read maxReq+1 bytes so we can detect truncation.
					originalBody := r.Body
					limitedReader := io.LimitReader(originalBody, maxReq+1)
					bodyBytes, err := io.ReadAll(limitedReader)
					if err == nil && len(bodyBytes) > 0 {
						if int64(len(bodyBytes)) > maxReq {
							reqBody = bodyBytes[:maxReq]
						} else {
							reqBody = bodyBytes
						}
						// Restore the body for downstream handlers (including any unread bytes from originalBody).
						r.Body = &readerWithCloser{
							r: io.MultiReader(bytes.NewReader(bodyBytes), originalBody),
							c: originalBody,
						}
					} else {
						// Restore the body even on read errors.
						r.Body = originalBody
					}
				}
			}

			details := &callDetails{}
			completed := false
			// Deferred, because ReverseProxy panics when an answer ends in the middle.
			defer func() {
				// The handler records the project only for a request that it sends to the provider. Without this check,
				// refused requests could fill the event stream.
				if details.projectID == "" {
					return
				}

				// Resolve request ID from header, then context, then response headers
				reqID := r.Header.Get("X-Request-ID")
				if reqID == "" {
					if v, ok := logging.GetRequestID(r.Context()); ok {
						reqID = v
					}
				}
				if reqID == "" {
					reqID = crw.Header().Get("X-Request-ID")
				}

				evt := eventbus.Event{
					RequestID: reqID,
					Method:    r.Method,
					Path:      r.URL.Path,
					Status:    crw.statusCode,
					Duration:  time.Since(start),
					// Clone once so the event payload is immutable and safe for async consumers.
					ResponseHeaders: cloneHeader(crw.Header()),
					ResponseBody:    crw.eventBody(),
					RequestBody:     reqBody,
					ProjectID:       details.projectID,
					TokenID:         details.tokenID,
					Model:           details.model,
					ImageInputs:     details.imageInputs,
					Incomplete:      !completed,
				}

				// Publish is non-blocking; avoid spawning a goroutine per request.
				// Any heavy transformations (e.g., OpenAI metadata extraction) should happen in downstream consumers.
				m.cfg.EventBus.Publish(context.Background(), evt)
			}()
			next.ServeHTTP(crw, r.WithContext(context.WithValue(r.Context(), callDetailsKey{}, details)))
			completed = true
		})
	}
}

const (
	// maxTailBytes is the capacity of a TailBuffer.
	maxTailBytes = 16 * 1024
	// truncationMarker is an SSE comment that replaces the dropped middle of a long stream.
	truncationMarker = ": response truncated by llm-proxy\n\n"
)

// TailBuffer keeps the last 16 KB of the appended bytes.
type TailBuffer struct {
	buf     []byte
	dropped bool
}

// Append adds b and drops the oldest bytes beyond the capacity.
func (t *TailBuffer) Append(b []byte) {
	if over := len(t.buf) + len(b) - maxTailBytes; over > 0 {
		t.dropped = true
		fromTail := min(over, len(t.buf))
		t.buf = t.buf[:copy(t.buf, t.buf[fromTail:])]
		b = b[over-fromTail:]
	}
	t.buf = append(t.buf, b...)
}

// Bytes returns the kept bytes. They are valid until the next Append.
func (t *TailBuffer) Bytes() []byte { return t.buf }

// captureResponseWriter wraps http.ResponseWriter to capture status and body while supporting streaming.
type captureResponseWriter struct {
	http.ResponseWriter
	statusCode    int
	body          bytes.Buffer
	maxBodyBytes  int64
	capturedBytes int64
	tail          TailBuffer // last bytes after the capture limit, for uncompressed event streams only
}

func (w *captureResponseWriter) WriteHeader(code int) {
	w.statusCode = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *captureResponseWriter) Write(b []byte) (int, error) {
	uncaptured := b
	if w.maxBodyBytes <= 0 || w.capturedBytes < w.maxBodyBytes {
		remaining := int64(len(b))
		if w.maxBodyBytes > 0 {
			remaining = w.maxBodyBytes - w.capturedBytes
		}
		if remaining > 0 {
			toWrite := b
			if int64(len(b)) > remaining {
				toWrite = b[:remaining]
			}
			_, _ = w.body.Write(toWrite)
			w.capturedBytes += int64(len(toWrite))
			uncaptured = b[len(toWrite):]
		}
	}
	if len(uncaptured) > 0 && w.isPlainEventStream() {
		w.tail.Append(uncaptured)
	}
	return w.ResponseWriter.Write(b)
}

func (w *captureResponseWriter) isPlainEventStream() bool {
	return w.Header().Get("Content-Encoding") == "" &&
		strings.HasPrefix(strings.ToLower(w.Header().Get("Content-Type")), "text/event-stream")
}

// eventBody returns the captured body with the tail of a long stream, so that the final usage chunk survives.
func (w *captureResponseWriter) eventBody() []byte {
	head, tail := w.body.Bytes(), w.tail.Bytes()
	if !w.tail.dropped {
		return append(head, tail...)
	}
	// Keep whole lines only: a cut character would make the whole body invalid UTF-8.
	head = head[:bytes.LastIndexByte(head, '\n')+1]
	_, tail, _ = bytes.Cut(tail, []byte("\n"))
	return slices.Concat(head, []byte(truncationMarker), tail)
}

func (w *captureResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *captureResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("hijack not supported")
}

func (w *captureResponseWriter) Push(target string, opts *http.PushOptions) error {
	if p, ok := w.ResponseWriter.(http.Pusher); ok {
		return p.Push(target, opts)
	}
	return http.ErrNotSupported
}

func cloneHeader(h http.Header) http.Header {
	cloned := make(http.Header, len(h))
	for k, v := range h {
		vv := make([]string, len(v))
		copy(vv, v)
		cloned[k] = vv
	}
	return cloned
}

type readerWithCloser struct {
	r io.Reader
	c io.Closer
}

func (rc *readerWithCloser) Read(p []byte) (int, error) { return rc.r.Read(p) }
func (rc *readerWithCloser) Close() error               { return rc.c.Close() }
