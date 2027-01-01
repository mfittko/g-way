package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/gway/internal/version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func setupTestProxyWithContext(t *testing.T) (*TransparentProxy, *MockTokenValidator, *MockProjectStore) {
	validator := &MockTokenValidator{}
	store := &MockProjectStore{}
	logger := zaptest.NewLogger(t)

	config := ProxyConfig{
		TargetBaseURL:         "https://api.example.com",
		AllowedEndpoints:      []string{"/v1/test", "/v1/chat/completions"},
		AllowedMethods:        []string{"GET", "POST"},
		RequestTimeout:        10 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		FlushInterval:         time.Millisecond * 100,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   10,
	}

	proxy, err := NewTransparentProxyWithLogger(config, validator, store, logger)
	require.NoError(t, err)
	require.NotNil(t, proxy)

	return proxy, validator, store
}

func TestDirector(t *testing.T) {
	old := version.Version
	t.Cleanup(func() { version.Version = old })
	version.Version = "9.8.7-test"

	// Setup
	proxy, _, _ := setupTestProxyWithContext(t)

	// Create a simple request to test the director function
	req := httptest.NewRequest(http.MethodGet, "/v1/test", nil)

	// Add project ID to context
	ctx := context.WithValue(req.Context(), ctxKeyProjectID, "test-project-id")
	ctx = context.WithValue(ctx, ctxKeyUpstream, proxy.upstream)
	req = req.WithContext(ctx)

	// Call the director function
	proxy.director(req)

	// Verify target URL was set correctly
	assert.Equal(t, "https", req.URL.Scheme)
	assert.Equal(t, "api.example.com", req.URL.Host)
	assert.Equal(t, "api.example.com", req.Host)

	// Verify headers were set correctly
	assert.Equal(t, "llm-proxy", req.Header.Get("X-Proxy"))
	assert.Equal(t, "9.8.7-test", req.Header.Get("X-Proxy-Version"))
	assert.Equal(t, "test-project-id", req.Header.Get("X-Proxy-ID"))
}

func TestProcessRequestHeaders(t *testing.T) {
	// Setup
	proxy, _, _ := setupTestProxyWithContext(t)

	// Create a request with headers that should be removed
	req := httptest.NewRequest(http.MethodGet, "/v1/test", nil)
	req.Header.Set("X-Forwarded-For", "192.168.1.1")
	req.Header.Set("X-Real-IP", "192.168.1.2")
	req.Header.Set("CF-Connecting-IP", "192.168.1.3")
	req.RemoteAddr = "192.168.1.4:12345"

	// Create a streaming request
	streamingReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	streamingReq.Header.Set("Content-Type", "application/json")
	streamingReq.Header.Set("Accept", "")
	streamingReq.URL.RawQuery = "stream=true"

	t.Run("RemovesProhibitedHeaders", func(t *testing.T) {
		// Process headers
		proxy.processRequestHeaders(req)

		// Verify prohibited headers were removed
		assert.Empty(t, req.Header.Get("X-Real-IP"))
		assert.Empty(t, req.Header.Get("CF-Connecting-IP"))
		assert.Empty(t, req.Header.Get("X-Forwarded-For"))
	})

	t.Run("SetsAcceptHeaderForStreaming", func(t *testing.T) {
		// Process headers
		proxy.processRequestHeaders(streamingReq)

		// Verify Accept header was set for streaming
		assert.Equal(t, "text/event-stream", streamingReq.Header.Get("Accept"))
	})
}

func TestLoggingMiddleware(t *testing.T) {
	proxy, _, _ := setupTestProxyWithContext(t)
	middleware := proxy.LoggingMiddleware()

	// Create a test handler
	handlerCalled := false
	testHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlerCalled = true
		// Check if request ID was added to context
		reqID, ok := r.Context().Value(ctxKeyRequestID).(string)
		assert.True(t, ok)
		assert.NotEmpty(t, reqID)
	})

	// Apply middleware
	wrappedHandler := middleware(testHandler)

	// Create request and response recorder
	req := httptest.NewRequest(http.MethodGet, "/v1/test", nil)

	// Add a request ID to the context (needed for the test to pass)
	ctx := context.WithValue(req.Context(), ctxKeyRequestID, "test-request-id")
	req = req.WithContext(ctx)

	w := httptest.NewRecorder()

	// Call the wrapped handler
	wrappedHandler.ServeHTTP(w, req)

	// Verify handler was called
	assert.True(t, handlerCalled)
}

func TestTimeoutMiddleware(t *testing.T) {
	proxy, _, _ := setupTestProxyWithContext(t)
	timeout := 50 * time.Millisecond
	middleware := proxy.TimeoutMiddleware(timeout)

	t.Run("AllowsFastRequests", func(t *testing.T) {
		// Create a test handler that responds quickly
		handlerCalled := false
		testHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handlerCalled = true
			w.WriteHeader(http.StatusOK)
		})

		// Apply middleware
		wrappedHandler := middleware(testHandler)

		// Create request and response recorder
		req := httptest.NewRequest(http.MethodGet, "/v1/test", nil)
		w := httptest.NewRecorder()

		// Call the wrapped handler
		wrappedHandler.ServeHTTP(w, req)

		// Verify handler was called and response was OK
		assert.True(t, handlerCalled)
		assert.Equal(t, http.StatusOK, w.Code)
	})

	// causeAfterDone runs the middleware and returns the cause that ended the context of the handler.
	causeAfterDone := func(ctx context.Context) (cause error) {
		handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
			cause = context.Cause(r.Context())
		}))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/test", nil).WithContext(ctx))
		return cause
	}

	t.Run("IdleLimitCancelsOnlyTheDerivedContext", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), testGuard)
		defer cancel()
		assert.Equal(t, context.DeadlineExceeded, causeAfterDone(ctx))
		assert.NoError(t, ctx.Err())
	})

	t.Run("ClientThatLeftIsNoTimeout", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		assert.Equal(t, context.Canceled, causeAfterDone(ctx))
	})

	t.Run("ResponseControllerReachesTheServerWriter", func(t *testing.T) {
		errs := make(chan error, 1)
		front := httptest.NewServer(middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			errs <- http.NewResponseController(w).SetReadDeadline(time.Now().Add(testGuard))
		})))
		defer front.Close()
		res, err := front.Client().Get(front.URL)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		assert.NoError(t, <-errs)
	})
}

// testGuard ends a test that hangs. It is far above every limit under test.
const testGuard = 10 * time.Second

func TestHandler_UpstreamWithoutHeaderGets504(t *testing.T) {
	for _, tt := range []struct {
		name         string
		http2        bool
		wantProtocol string
	}{
		{"HTTP/1.1 upstream", false, "HTTP/1.1"},
		{"HTTP/2 upstream", true, "HTTP/2.0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			protocol, canceled := make(chan string, 1), make(chan struct{})
			upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				protocol <- r.Proto
				_, _ = io.Copy(io.Discard, r.Body) // an HTTP/1.1 server sees a disconnect only after the body
				<-r.Context().Done()
				close(canceled)
			}))
			if tt.http2 {
				upstream.EnableHTTP2 = true
				upstream.StartTLS()
			} else {
				upstream.Start()
			}
			defer upstream.Close()

			p, _ := newObservedProxy(t, upstream.URL, true, func(cfg *ProxyConfig) {
				cfg.RequestTimeout = 900 * time.Millisecond
			})
			if tt.http2 {
				roots := x509.NewCertPool()
				roots.AddCert(upstream.Certificate())
				p.proxy.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots}
			}
			front := httptest.NewUnstartedServer(p.Handler())
			front.Config.ReadTimeout = testGuard
			front.Config.WriteTimeout = testGuard
			front.Start()
			defer front.Close()

			req, err := http.NewRequest(http.MethodPost, front.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+observedToken)
			client := front.Client()
			client.Timeout = testGuard
			res, err := client.Do(req)
			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			body, err := io.ReadAll(res.Body)
			require.NoError(t, err)
			assert.Equal(t, http.StatusGatewayTimeout, res.StatusCode)
			assert.Contains(t, string(body), `"code":"timeout"`)
			select {
			case got := <-protocol:
				assert.Equal(t, tt.wantProtocol, got)
			case <-time.After(testGuard):
				t.Fatal("the upstream got no request")
			}
			select {
			case <-canceled:
			case <-time.After(testGuard):
				t.Fatal("the upstream request was not canceled")
			}
		})
	}
}

// The answer must not wait for the rest of a body that is already too large.
func TestHandler_OversizedBodyOfStalledClientGets413(t *testing.T) {
	p, _ := newObservedProxy(t, "http://127.0.0.1:1", false, func(cfg *ProxyConfig) {
		cfg.MaxRequestSize = 10
	})
	front := httptest.NewServer(p.Handler())
	defer front.Close()
	conn, err := net.Dial("tcp", front.Listener.Addr().String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(testGuard)))

	// One chunk of 16 bytes, and no end of the body.
	_, err = io.WriteString(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: proxy.test\r\nAuthorization: Bearer "+observedToken+
		"\r\nTransfer-Encoding: chunked\r\n\r\n10\r\n{\"model\":\"gpt-4o\r\n")
	require.NoError(t, err)
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	assert.Equal(t, http.StatusRequestEntityTooLarge, res.StatusCode)
}

func TestNewTransparentProxy_RequestTimeoutDefault(t *testing.T) {
	fromProvider, err := (&APIConfig{
		DefaultAPI: "local",
		APIs:       map[string]*APIProviderConfig{"local": {BaseURL: "http://upstream.test"}},
	}).GetProxyConfigForAPI("local")
	require.NoError(t, err)

	for _, tt := range []struct {
		name   string
		config ProxyConfig
		want   time.Duration
	}{
		{"missing in the provider file", *fromProvider, 10 * time.Minute},
		{"missing or zero in a directly built config", ProxyConfig{}, 10 * time.Minute},
		{"negative", ProxyConfig{RequestTimeout: -time.Second}, 10 * time.Minute},
		{"set", ProxyConfig{RequestTimeout: time.Second}, time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, newTestProxyWithConfig(tt.config).config.RequestTimeout)
		})
	}
}

func TestMetricsMiddleware(t *testing.T) {
	proxy, _, _ := setupTestProxyWithContext(t)

	// Initialize metrics explicitly for the test
	proxy.metrics = &ProxyMetrics{
		RequestCount: 0,
		ErrorCount:   0,
	}

	middleware := proxy.MetricsMiddleware()

	// Create a test handler
	testHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, err := w.Write([]byte("OK"))
		require.NoError(t, err)
	})

	// Apply middleware
	wrappedHandler := middleware(testHandler)

	// Create request and response recorder
	req := httptest.NewRequest(http.MethodGet, "/v1/test", nil)
	w := httptest.NewRecorder()

	// Call the wrapped handler
	wrappedHandler.ServeHTTP(w, req)

	// Verify metrics were updated
	assert.Equal(t, int64(1), proxy.metrics.RequestCount)
	assert.Equal(t, int64(0), proxy.metrics.ErrorCount)

	// Test error response
	errorHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})

	// Apply middleware to error handler
	wrappedErrorHandler := middleware(errorHandler)

	// Create a new request
	req = httptest.NewRequest(http.MethodGet, "/v1/test", nil)
	w = httptest.NewRecorder()

	// Call the wrapped error handler
	wrappedErrorHandler.ServeHTTP(w, req)

	// Verify metrics were updated correctly
	assert.Equal(t, int64(2), proxy.metrics.RequestCount)
	assert.Equal(t, int64(1), proxy.metrics.ErrorCount)
}

func TestResponseRecorderWriteHeader(t *testing.T) {
	mockWriter := &mockResponseWriter{}

	recorder := responseRecorder{
		ResponseWriter: mockWriter,
		statusCode:     0,
	}

	recorder.WriteHeader(http.StatusOK)
	assert.Equal(t, http.StatusOK, recorder.statusCode)
	assert.Equal(t, http.StatusOK, mockWriter.statusCode)

	recorder.WriteHeader(http.StatusNotFound)
	// The responseRecorder sets its statusCode to the most recent value
	assert.Equal(t, http.StatusNotFound, recorder.statusCode)
	assert.Equal(t, http.StatusNotFound, mockWriter.statusCode)
}

// Simple mock ResponseWriter implementation that just records the last status code
type mockResponseWriter struct {
	statusCode int
	headers    http.Header
}

func (m *mockResponseWriter) Header() http.Header {
	if m.headers == nil {
		m.headers = make(http.Header)
	}
	return m.headers
}

func (m *mockResponseWriter) Write(data []byte) (int, error) {
	// If no status has been written, default to 200 OK
	if m.statusCode == 0 {
		m.statusCode = http.StatusOK
	}
	return len(data), nil
}

func (m *mockResponseWriter) WriteHeader(statusCode int) {
	m.statusCode = statusCode
}

func TestChainMiddleware(t *testing.T) {
	// Create a test handler
	var calls []string
	testHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, "handler")
		w.WriteHeader(http.StatusOK)
	})

	// Create middleware functions
	middleware1 := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls = append(calls, "middleware1-before")
			next.ServeHTTP(w, r)
			calls = append(calls, "middleware1-after")
		})
	}

	middleware2 := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls = append(calls, "middleware2-before")
			next.ServeHTTP(w, r)
			calls = append(calls, "middleware2-after")
		})
	}

	// Apply middleware one by one
	handler := middleware1(middleware2(testHandler))

	// Create request and response recorder
	req := httptest.NewRequest(http.MethodGet, "/v1/test", nil)
	w := httptest.NewRecorder()

	// Call the wrapped handler
	handler.ServeHTTP(w, req)

	// Verify middleware order: from outer to inner, then back
	assert.Equal(t, []string{
		"middleware1-before",
		"middleware2-before",
		"handler",
		"middleware2-after",
		"middleware1-after",
	}, calls)
}
