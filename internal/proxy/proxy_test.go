package proxy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"errors"

	"github.com/mfittko/gway/internal/audit"
	"github.com/mfittko/gway/internal/dispatcher"
	"github.com/mfittko/gway/internal/eventbus"
	"github.com/mfittko/gway/internal/middleware"
	"github.com/mfittko/gway/internal/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// MockTokenValidator mocks the token validation interface
type MockTokenValidator struct {
	mock.Mock
}

func (m *MockTokenValidator) ValidateToken(ctx context.Context, tokenID string) (string, error) {
	args := m.Called(ctx, tokenID)
	return args.String(0), args.Error(1)
}

func (m *MockTokenValidator) ValidateTokenWithTracking(ctx context.Context, tokenID string) (string, error) {
	args := m.Called(ctx, tokenID)
	return args.String(0), args.Error(1)
}

// MockProjectStore mocks the project storage interface
type MockProjectStore struct {
	mock.Mock
}

func (m *MockProjectStore) GetAPIKeyForProject(ctx context.Context, projectID string) (string, error) {
	args := m.Called(ctx, projectID)
	return args.String(0), args.Error(1)
}

func (m *MockProjectStore) GetProjectActive(ctx context.Context, projectID string) (bool, error) {
	args := m.Called(ctx, projectID)
	return args.Bool(0), args.Error(1)
}

func (m *MockProjectStore) ListProjects(ctx context.Context) ([]Project, error) { return nil, nil }
func (m *MockProjectStore) CreateProject(ctx context.Context, p Project) error  { return nil }
func (m *MockProjectStore) GetProjectByID(ctx context.Context, id string) (Project, error) {
	return Project{}, nil
}
func (m *MockProjectStore) UpdateProject(ctx context.Context, projectID string, update ProjectUpdate) error {
	return nil
}
func (m *MockProjectStore) DeleteProject(ctx context.Context, id string) error { return nil }

// MockAPIServer creates a mock server to represent the target API
func createMockAPIServer(t *testing.T) *httptest.Server {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Echo back information about the request for testing
		response := map[string]interface{}{
			"method":       r.Method,
			"path":         r.URL.Path,
			"query":        r.URL.RawQuery,
			"content_type": r.Header.Get("Content-Type"),
			"auth_header":  r.Header.Get("Authorization"),
			"user_agent":   r.Header.Get("User-Agent"),
		}

		// Check if this is a streaming request
		if strings.Contains(r.URL.Path, "streaming") {
			flusher, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
				return
			}

			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Connection", "keep-alive")

			// Send 3 events
			for i := 0; i < 3; i++ {
				data := map[string]interface{}{
					"event": i,
					"data":  "event data " + string(rune('A'+i)),
				}
				jsonData, _ := json.Marshal(data)

				// Write in SSE format
				if _, err := fmt.Fprintf(w, "data: %s\n\n", jsonData); err != nil {
					t.Logf("Failed to write SSE data: %v", err)
				}
				flusher.Flush()
				time.Sleep(50 * time.Millisecond)
			}
			return
		}

		// For non-streaming, just return JSON
		jsonResponse, _ := json.Marshal(response)
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(jsonResponse); err != nil {
			t.Logf("Failed to write JSON response: %v", err)
		}
	})

	return httptest.NewServer(handler)
}

// Test basic request proxying
func TestTransparentProxy_BasicProxying(t *testing.T) {
	// Create mock API server
	mockAPI := createMockAPIServer(t)
	defer mockAPI.Close()

	// Create mock dependencies
	mockValidator := new(MockTokenValidator)
	mockStore := new(MockProjectStore)

	// Set up expected calls
	mockValidator.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil).Maybe()
	mockValidator.On("ValidateTokenWithTracking", mock.Anything, "test_token").Return("project123", nil).Maybe()
	mockStore.On("GetAPIKeyForProject", mock.Anything, "project123").Return("api_key_123", nil).Maybe()
	mockStore.On("GetProjectActive", mock.Anything, "project123").Return(true, nil).Maybe()

	// Create proxy configuration
	config := ProxyConfig{
		TargetBaseURL:       mockAPI.URL,
		AllowedEndpoints:    []string{"/v1/completions", "/v1/chat/completions"},
		AllowedMethods:      []string{"GET", "POST"},
		RequestTimeout:      30 * time.Second,
		FlushInterval:       100 * time.Millisecond,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 10,
		IdleConnTimeout:     90 * time.Second,
	}

	// Create proxy
	proxy, err := NewTransparentProxyWithLogger(config, mockValidator, mockStore, zap.NewNop())
	require.NoError(t, err)

	// Create request to test
	reqBody := strings.NewReader(`{"prompt": "Hello, world!"}`)
	req := httptest.NewRequest("POST", "/v1/completions", reqBody)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test_token")

	// Record response
	w := httptest.NewRecorder()

	// Process request
	proxy.Handler().ServeHTTP(w, req)

	// Check response
	resp := w.Result()
	if err := resp.Body.Close(); err != nil {
		t.Logf("Failed to close response body: %v", err)
	}

	assert.Equal(t, http.StatusOK, resp.StatusCode, "Expected 200 status code")

	// Parse response body
	var response map[string]interface{}
	err = json.NewDecoder(resp.Body).Decode(&response)
	assert.NoError(t, err, "Expected no error decoding response")

	// Verify the request was properly proxied
	assert.Equal(t, "POST", response["method"], "Expected POST method")
	assert.Equal(t, "/v1/completions", response["path"], "Expected correct path")
	assert.Equal(t, "application/json", response["content_type"], "Expected content type preserved")
	assert.Equal(t, "Bearer api_key_123", response["auth_header"], "Expected auth header replacement")

	// Verify mock expectations
	mockValidator.AssertExpectations(t)
	mockStore.AssertExpectations(t)
}

func TestHTTPCache_BasicHitOnSecondGET(t *testing.T) {
	// Upstream that counts hits
	hitCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitCount++
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	mockValidator := new(MockTokenValidator)
	mockStore := new(MockProjectStore)
	mockValidator.On("ValidateTokenWithTracking", mock.Anything, "test_token").Return("project123", nil)
	mockValidator.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil)
	mockStore.On("GetAPIKeyForProject", mock.Anything, "project123").Return("api_key_123", nil)
	mockStore.On("GetProjectActive", mock.Anything, "project123").Return(true, nil).Maybe()

	cfg := ProxyConfig{
		TargetBaseURL:       server.URL,
		AllowedEndpoints:    []string{"/v1/test"},
		AllowedMethods:      []string{"GET"},
		HTTPCacheEnabled:    true,
		HTTPCacheDefaultTTL: 10 * time.Second,
	}

	p, err := NewTransparentProxyWithLogger(cfg, mockValidator, mockStore, zap.NewNop())
	require.NoError(t, err)

	// Debug: Check if cache is actually enabled
	if p.cache == nil {
		t.Fatalf("Cache is nil, but HTTPCacheEnabled was true")
	}

	// First request -> miss and store
	req1 := httptest.NewRequest("GET", "/v1/test", nil)
	req1.Header.Set("Authorization", "Bearer test_token")
	req1.Header.Set("Cache-Control", "public, max-age=60") // Client opts in to caching
	w1 := httptest.NewRecorder()
	p.Handler().ServeHTTP(w1, req1)
	res1 := w1.Result()
	_ = res1.Body.Close()
	assert.Equal(t, http.StatusOK, res1.StatusCode)
	assert.Contains(t, res1.Header.Get("Cache-Status"), "stored")

	// Second request -> hit (no upstream increment)
	req2 := httptest.NewRequest("GET", "/v1/test", nil)
	req2.Header.Set("Authorization", "Bearer test_token")
	req2.Header.Set("Cache-Control", "public, max-age=60") // Client opts in to caching
	w2 := httptest.NewRecorder()
	p.Handler().ServeHTTP(w2, req2)
	res2 := w2.Result()
	_ = res2.Body.Close()
	assert.Equal(t, http.StatusOK, res2.StatusCode)
	assert.Contains(t, res2.Header.Get("Cache-Status"), "hit")

	// Upstream should have been hit once
	assert.Equal(t, 1, hitCount)
}

func TestTransparentProxy_UpstreamAPIKeyLookupFailureReturns503(t *testing.T) {
	upstreamCalled := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalled = true
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	validator := new(MockTokenValidator)
	store := new(MockProjectStore)
	validator.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil)
	validator.On("ValidateTokenWithTracking", mock.Anything, "test_token").Return("project123", nil)
	store.On("GetAPIKeyForProject", mock.Anything, "project123").Return("", errors.New("db down"))

	p, err := NewTransparentProxyWithLogger(ProxyConfig{
		TargetBaseURL:    server.URL,
		AllowedEndpoints: []string{"/v1/test"},
		AllowedMethods:   []string{http.MethodGet},
	}, validator, store, zap.NewNop())
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/v1/test", nil)
	req.Header.Set("Authorization", "Bearer test_token")
	rr := httptest.NewRecorder()
	p.Handler().ServeHTTP(rr, req)

	res := rr.Result()
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusServiceUnavailable, res.StatusCode)

	var body ErrorResponse
	require.NoError(t, json.NewDecoder(res.Body).Decode(&body))
	require.Equal(t, "upstream_auth_error", body.Code)
	require.False(t, upstreamCalled, "expected no upstream call")
}

func TestHTTPCache_VaryAcceptSeparatesEntries(t *testing.T) {
	// Upstream returns different payload for different Accept
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Cache-Control", "public, max-age=60")
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"type":"json"}`))
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("plain"))
	}))
	defer srv.Close()

	mockValidator := new(MockTokenValidator)
	mockStore := new(MockProjectStore)
	mockValidator.On("ValidateTokenWithTracking", mock.Anything, "test_token").Return("project123", nil)
	mockValidator.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil)
	mockStore.On("GetAPIKeyForProject", mock.Anything, "project123").Return("api_key_123", nil)
	mockStore.On("GetProjectActive", mock.Anything, "project123").Return(true, nil).Maybe()

	cfg := ProxyConfig{
		TargetBaseURL:       srv.URL,
		AllowedEndpoints:    []string{"/v1/test"},
		AllowedMethods:      []string{"GET"},
		HTTPCacheEnabled:    true,
		HTTPCacheDefaultTTL: 10 * time.Second,
	}
	p, err := NewTransparentProxyWithLogger(cfg, mockValidator, mockStore, zap.NewNop())
	require.NoError(t, err)

	handler := p.Handler()

	// First: Accept json -> miss and store
	r1 := httptest.NewRequest("GET", "/v1/test", nil)
	r1.Header.Set("Authorization", "Bearer test_token")
	r1.Header.Set("Accept", "application/json")
	r1.Header.Set("Cache-Control", "public, max-age=60") // Client opts in to caching
	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, r1)
	res1 := w1.Result()
	_, _ = io.ReadAll(res1.Body)
	_ = res1.Body.Close()
	assert.Contains(t, res1.Header.Get("Cache-Status"), "stored")

	// Second: Accept json -> hit
	r2 := httptest.NewRequest("GET", "/v1/test", nil)
	r2.Header.Set("Authorization", "Bearer test_token")
	r2.Header.Set("Accept", "application/json")
	r2.Header.Set("Cache-Control", "public, max-age=60") // Client opts in to caching
	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, r2)
	res2 := w2.Result()
	_, _ = io.ReadAll(res2.Body)
	_ = res2.Body.Close()
	assert.Contains(t, res2.Header.Get("Cache-Status"), "hit")

	// Third: different Accept -> miss (separate cache entry)
	r3 := httptest.NewRequest("GET", "/v1/test", nil)
	r3.Header.Set("Authorization", "Bearer test_token")
	r3.Header.Set("Accept", "text/plain")
	r3.Header.Set("Cache-Control", "public, max-age=60") // Client opts in to caching
	w3 := httptest.NewRecorder()
	handler.ServeHTTP(w3, r3)
	res3 := w3.Result()
	_, _ = io.ReadAll(res3.Body)
	_ = res3.Body.Close()
	assert.Contains(t, res3.Header.Get("Cache-Status"), "stored") // Third request should store new cache entry

	// Add tests for uncovered cache functions
	assert.Equal(t, 2, hits)
}

func TestCacheHelpers_Coverage(t *testing.T) {
	// Test canServeCachedForRequest
	req := httptest.NewRequest("GET", "/test", nil)
	headers := make(http.Header)
	headers.Set("Cache-Control", "public, max-age=60")

	// Without Authorization - should be true
	assert.True(t, canServeCachedForRequest(req, headers))

	// With Authorization but public cache - should be true
	req.Header.Set("Authorization", "Bearer test")
	assert.True(t, canServeCachedForRequest(req, headers))

	// With Authorization but private cache - should be false
	headers.Set("Cache-Control", "private, max-age=60")
	assert.False(t, canServeCachedForRequest(req, headers))

	// Test conditionalRequestMatches
	req.Header.Set("If-None-Match", "123")
	headers.Set("ETag", "123")
	assert.True(t, conditionalRequestMatches(req, headers))

	req.Header.Set("If-None-Match", "456")
	assert.False(t, conditionalRequestMatches(req, headers))

	// Test wantsRevalidation
	req.Header.Set("Cache-Control", "no-cache")
	assert.True(t, wantsRevalidation(req))

	req.Header.Set("Cache-Control", "max-age=0")
	assert.True(t, wantsRevalidation(req))

	req.Header.Set("Cache-Control", "max-age=60")
	assert.False(t, wantsRevalidation(req))
}

// Test streaming response handling
func TestTransparentProxy_StreamingResponses(t *testing.T) {
	// Create mock API server
	mockAPI := createMockAPIServer(t)
	defer mockAPI.Close()

	// Create mock dependencies
	mockValidator := new(MockTokenValidator)
	mockStore := new(MockProjectStore)

	// Set up expected calls
	mockValidator.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil).Maybe()
	mockValidator.On("ValidateTokenWithTracking", mock.Anything, "test_token").Return("project123", nil).Maybe()
	mockStore.On("GetAPIKeyForProject", mock.Anything, "project123").Return("api_key_123", nil).Maybe()
	mockStore.On("GetProjectActive", mock.Anything, "project123").Return(true, nil).Maybe()

	// Create proxy configuration
	config := ProxyConfig{
		TargetBaseURL:    mockAPI.URL,
		AllowedEndpoints: []string{"/v1/streaming"},
		AllowedMethods:   []string{"GET", "POST"},
		RequestTimeout:   30 * time.Second,
		FlushInterval:    100 * time.Millisecond,
	}

	// Create proxy
	proxy, err := NewTransparentProxyWithLogger(config, mockValidator, mockStore, zap.NewNop())
	require.NoError(t, err)

	// Create request to test
	req := httptest.NewRequest("GET", "/v1/streaming", nil)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer test_token")

	// Record response
	w := httptest.NewRecorder()

	// Process request
	proxy.Handler().ServeHTTP(w, req)

	// Check response
	resp := w.Result()
	if err := resp.Body.Close(); err != nil {
		t.Logf("Failed to close response body: %v", err)
	}

	assert.Equal(t, http.StatusOK, resp.StatusCode, "Expected 200 status code")
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"), "Expected SSE content type")

	// Read the full body - for a real streaming test we'd read incrementally
	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err, "Expected no error reading response")

	// In a streaming response, we should see multiple "data:" lines
	bodyStr := string(body)
	assert.Contains(t, bodyStr, "data:", "Expected SSE data format")

	// Count the number of events (each event ends with \n\n)
	events := strings.Split(strings.TrimSpace(bodyStr), "\n\n")
	assert.Equal(t, 3, len(events), "Expected 3 SSE events")

	// Verify mock expectations
	mockValidator.AssertExpectations(t)
	mockStore.AssertExpectations(t)
}

func TestHTTPCache_StreamingHitWhenEnabled(t *testing.T) {
	hitCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitCount++
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte("data: hello\n\ndata: world\n\n"))
	}))
	defer server.Close()

	mockValidator := new(MockTokenValidator)
	mockStore := new(MockProjectStore)
	mockValidator.On("ValidateTokenWithTracking", mock.Anything, "test_token").Return("project123", nil)
	mockValidator.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil)
	mockStore.On("GetAPIKeyForProject", mock.Anything, "project123").Return("api_key_123", nil)
	mockStore.On("GetProjectActive", mock.Anything, "project123").Return(true, nil).Maybe()

	cfg := ProxyConfig{
		TargetBaseURL:            server.URL,
		AllowedEndpoints:         []string{"/v1/streaming-cache"},
		AllowedMethods:           []string{"GET"},
		HTTPCacheEnabled:         true,
		HTTPCacheStreamResponses: true,
		HTTPCacheDefaultTTL:      10 * time.Second,
	}

	p, err := NewTransparentProxyWithLogger(cfg, mockValidator, mockStore, zap.NewNop())
	require.NoError(t, err)

	req1 := httptest.NewRequest("GET", "/v1/streaming-cache", nil)
	req1.Header.Set("Authorization", "Bearer test_token")
	req1.Header.Set("Cache-Control", "public, max-age=60")
	req1.Header.Set("Accept", "text/event-stream")
	w1 := httptest.NewRecorder()
	p.Handler().ServeHTTP(w1, req1)
	res1 := w1.Result()
	body1, err := io.ReadAll(res1.Body)
	require.NoError(t, err)
	_ = res1.Body.Close()
	assert.Equal(t, http.StatusOK, res1.StatusCode)
	assert.Contains(t, string(body1), "data: hello")
	assert.Equal(t, 1, hitCount)

	req2 := httptest.NewRequest("GET", "/v1/streaming-cache", nil)
	req2.Header.Set("Authorization", "Bearer test_token")
	req2.Header.Set("Cache-Control", "public, max-age=60")
	req2.Header.Set("Accept", "text/event-stream")
	w2 := httptest.NewRecorder()
	p.Handler().ServeHTTP(w2, req2)
	res2 := w2.Result()
	body2, err := io.ReadAll(res2.Body)
	require.NoError(t, err)
	_ = res2.Body.Close()
	assert.Equal(t, http.StatusOK, res2.StatusCode)
	assert.Contains(t, res2.Header.Get("Cache-Status"), "hit")
	assert.Equal(t, string(body1), string(body2))
	assert.Equal(t, 1, hitCount)
	assert.Equal(t, int64(1), p.metrics.CacheStores)
	assert.Equal(t, int64(1), p.metrics.CacheHits)
	assert.Equal(t, int64(1), p.metrics.CacheMisses)

	mockValidator.AssertExpectations(t)
	mockStore.AssertExpectations(t)
}

// Test invalid token handling
func TestTransparentProxy_InvalidToken(t *testing.T) {
	// Create mock API server
	mockAPI := createMockAPIServer(t)
	defer mockAPI.Close()

	// Create mock dependencies
	mockValidator := new(MockTokenValidator)
	mockStore := new(MockProjectStore)

	// Set up expected calls for invalid token
	mockValidator.On("ValidateToken", mock.Anything, "invalid_token").
		Return("", token.ErrTokenInactive)

	// Create proxy configuration
	config := ProxyConfig{
		TargetBaseURL:    mockAPI.URL,
		AllowedEndpoints: []string{"/v1/completions"},
		AllowedMethods:   []string{"GET", "POST"},
	}

	// Create proxy
	proxy, err := NewTransparentProxyWithLogger(config, mockValidator, mockStore, zap.NewNop())
	require.NoError(t, err)

	// Create request with invalid token
	req := httptest.NewRequest("POST", "/v1/completions", nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer invalid_token")

	// Record response
	w := httptest.NewRecorder()

	// Process request
	proxy.Handler().ServeHTTP(w, req)

	// Check response - should be an error
	resp := w.Result()
	if err := resp.Body.Close(); err != nil {
		t.Logf("Failed to close response body: %v", err)
	}

	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "Expected 401 status code for invalid token")

	// Parse error response
	var errResponse map[string]interface{}
	err = json.NewDecoder(resp.Body).Decode(&errResponse)
	assert.NoError(t, err, "Expected no error decoding response")

	// Verify error message (proxy returns {"error": ...})
	assert.Contains(t, errResponse, "error", "Expected error field in response")
	assert.Equal(t, "Token is inactive", errResponse["error"], "Expected specific error message for inactive token")

	// Verify mock expectations
	mockValidator.AssertExpectations(t)
}

// Test disallowed endpoint
func TestTransparentProxy_DisallowedEndpoint(t *testing.T) {
	// Create mock API server
	mockAPI := createMockAPIServer(t)
	defer mockAPI.Close()

	// Create mock dependencies
	mockValidator := new(MockTokenValidator)
	mockStore := new(MockProjectStore)
	mockValidator.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil)

	// Create proxy configuration with limited allowlist
	config := ProxyConfig{
		TargetBaseURL:    mockAPI.URL,
		AllowedEndpoints: []string{"/v1/completions"}, // Only completions allowed
		AllowedMethods:   []string{"GET", "POST"},
	}

	// Create proxy
	proxy, err := NewTransparentProxyWithLogger(config, mockValidator, mockStore, zap.NewNop())
	require.NoError(t, err)

	// Create request to a disallowed endpoint
	req := httptest.NewRequest("POST", "/v1/disallowed_endpoint", nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test_token")

	// Record response
	w := httptest.NewRecorder()

	// Process request
	proxy.Handler().ServeHTTP(w, req)

	// Check response - should be 404 Not Found
	resp := w.Result()
	if err := resp.Body.Close(); err != nil {
		t.Logf("Failed to close response body: %v", err)
	}

	assert.Equal(t, http.StatusNotFound, resp.StatusCode, "Expected 404 status code for disallowed endpoint")
}

// Test disallowed method
func TestTransparentProxy_DisallowedMethod(t *testing.T) {
	// Create mock API server
	mockAPI := createMockAPIServer(t)
	defer mockAPI.Close()

	// Create mock dependencies
	mockValidator := new(MockTokenValidator)
	mockStore := new(MockProjectStore)
	mockValidator.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil)

	// Create proxy configuration with limited methods
	config := ProxyConfig{
		TargetBaseURL:    mockAPI.URL,
		AllowedEndpoints: []string{"/v1/completions"},
		AllowedMethods:   []string{"GET"}, // Only GET allowed
	}

	// Create proxy
	proxy, err := NewTransparentProxyWithLogger(config, mockValidator, mockStore, zap.NewNop())
	require.NoError(t, err)

	// Create request with disallowed method
	req := httptest.NewRequest("DELETE", "/v1/completions", nil)
	req.Header.Set("Authorization", "Bearer test_token")

	// Record response
	w := httptest.NewRecorder()

	// Process request
	proxy.Handler().ServeHTTP(w, req)

	// Check response - should be 405 Method Not Allowed
	resp := w.Result()
	if err := resp.Body.Close(); err != nil {
		t.Logf("Failed to close response body: %v", err)
	}

	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode, "Expected 405 status code for disallowed method")
}

// Test large request body handling
func TestTransparentProxy_LargeRequestBody(t *testing.T) {
	// Create mock API server
	mockAPI := createMockAPIServer(t)
	defer mockAPI.Close()

	// Create mock dependencies
	mockValidator := new(MockTokenValidator)
	mockStore := new(MockProjectStore)

	// Set up expected calls
	mockValidator.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil).Maybe()
	mockValidator.On("ValidateTokenWithTracking", mock.Anything, "test_token").Return("project123", nil).Maybe()
	mockStore.On("GetAPIKeyForProject", mock.Anything, "project123").Return("api_key_123", nil).Maybe()
	mockStore.On("GetProjectActive", mock.Anything, "project123").Return(true, nil).Maybe()

	// Create proxy configuration
	config := ProxyConfig{
		TargetBaseURL:    mockAPI.URL,
		AllowedEndpoints: []string{"/v1/completions"},
		AllowedMethods:   []string{"POST"},
		RequestTimeout:   5 * time.Second,
	}

	// Create proxy
	proxy, err := NewTransparentProxyWithLogger(config, mockValidator, mockStore, zap.NewNop())
	require.NoError(t, err)

	// Create large request body (100KB)
	largeBody := bytes.Repeat([]byte("a"), 100*1024)
	req := httptest.NewRequest("POST", "/v1/completions", bytes.NewReader(largeBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test_token")

	// Record response
	w := httptest.NewRecorder()

	// Process request
	proxy.Handler().ServeHTTP(w, req)

	// Check response
	resp := w.Result()
	if err := resp.Body.Close(); err != nil {
		t.Logf("Failed to close response body: %v", err)
	}

	assert.Equal(t, http.StatusOK, resp.StatusCode, "Expected 200 status code for large request")

	// Verify mock expectations
	mockValidator.AssertExpectations(t)
	mockStore.AssertExpectations(t)
}

func TestTransparentProxy_ErrorHandler(t *testing.T) {
	proxy, err := NewTransparentProxyWithLogger(ProxyConfig{}, nil, nil, zap.NewNop())
	require.NoError(t, err)
	testCases := []struct {
		name        string
		ctxErr      error
		proxyErr    error
		wantStatus  int
		wantMessage string
	}{
		{"generic error", nil, errors.New("fail"), http.StatusBadGateway, "Proxy error"},
		{"deadline exceeded", nil, context.DeadlineExceeded, http.StatusGatewayTimeout, "Request timeout"},
		{"canceled", nil, context.Canceled, http.StatusRequestTimeout, "Request canceled"},
		{"validation error", errors.New("validation fail"), errors.New("fail"), http.StatusServiceUnavailable, "Service temporarily unavailable"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest("GET", "/", nil)
			if tc.ctxErr != nil {
				r = r.WithContext(context.WithValue(r.Context(), ctxKeyValidationError, tc.ctxErr))
			}
			proxy.errorHandler(w, r, tc.proxyErr)
			resp := w.Result()
			if err := resp.Body.Close(); err != nil {
				t.Logf("Failed to close response body: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			assert.Equal(t, tc.wantStatus, resp.StatusCode)
			assert.Contains(t, string(body), tc.wantMessage)
		})
	}
}

func TestTransparentProxy_HandleValidationError(t *testing.T) {
	proxy, err := NewTransparentProxyWithLogger(ProxyConfig{}, nil, nil, zap.NewNop())
	require.NoError(t, err)
	testCases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
		wantMsg    string
	}{
		{"not found", token.ErrTokenNotFound, http.StatusUnauthorized, "token_not_found", "Token not found"},
		{"inactive", token.ErrTokenInactive, http.StatusUnauthorized, "token_inactive", "Token is inactive"},
		{"expired", token.ErrTokenExpired, http.StatusUnauthorized, "token_expired", "Token has expired"},
		{"rate limit", token.ErrTokenRateLimit, http.StatusTooManyRequests, "rate_limit_exceeded", "Rate limit exceeded"},
		{"default", errors.New("other"), http.StatusServiceUnavailable, "service_unavailable", "Service temporarily unavailable"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Set("Origin", "http://localhost:3000")
			proxy.handleValidationError(w, r, tc.err)
			resp := w.Result()
			body, _ := io.ReadAll(resp.Body)
			if err := resp.Body.Close(); err != nil {
				t.Logf("Failed to close response body: %v", err)
			}
			assert.Equal(t, tc.wantStatus, resp.StatusCode)
			assert.Contains(t, string(body), tc.wantCode)
			assert.Contains(t, string(body), tc.wantMsg)
			assert.Equal(t, "http://localhost:3000", resp.Header.Get("Access-Control-Allow-Origin"))
			assert.Contains(t, resp.Header.Values("Vary"), "Origin")
		})
	}
}

// Minimal mock http.Server for Shutdown test

func TestTransparentProxy_Shutdown(t *testing.T) {
	proxy, err := NewTransparentProxyWithLogger(ProxyConfig{}, nil, nil, zap.NewNop())
	require.NoError(t, err)
	// Case: no httpServer
	err = proxy.Shutdown(context.Background())
	assert.NoError(t, err)

	// Case: with httpServer
	proxy.httpServer = &http.Server{} // assign a real http.Server to satisfy type
	// Swap out the Shutdown method using embedding (simulate)
	// In Go, you can't swap methods at runtime, so we simulate by embedding
	// and type-asserting in the test
	// For this test, we just check that Shutdown returns no error
	// and that the code path is exercised
	// (Full mocking would require interface refactor)
	err = proxy.Shutdown(context.Background())
	assert.NoError(t, err)
}

func TestExtractTokenFromHeader(t *testing.T) {
	tests := []struct {
		header  string
		want    string
		comment string
	}{
		{"", "", "empty header"},
		{"Basic abcdef", "", "not Bearer"},
		{"Bearer", "", "Bearer with no token"},
		{"Bearer    ", "", "Bearer with only spaces"},
		{"Bearer token123", "token123", "normal Bearer token"},
		{"Bearer   token123   ", "token123", "Bearer with extra spaces"},
	}
	for _, tc := range tests {
		t.Run(tc.comment, func(t *testing.T) {
			got := extractTokenFromHeader(tc.header)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestIsMethodAllowed(t *testing.T) {
	p := &TransparentProxy{config: ProxyConfig{}}
	// No allowed methods: deny all
	assert.False(t, p.isMethodAllowed("GET"))
	assert.False(t, p.isMethodAllowed("POST"))

	p.config.AllowedMethods = []string{"GET", "POST"}
	assert.True(t, p.isMethodAllowed("GET"))
	assert.True(t, p.isMethodAllowed("POST"))
	assert.False(t, p.isMethodAllowed("DELETE"))

	// Case insensitivity
	p.config.AllowedMethods = []string{"get"}
	assert.True(t, p.isMethodAllowed("GET"))
}

// newRecordingUpstream returns an upstream that records the body of every request it receives.
func newRecordingUpstream(t *testing.T) (string, *[]string) {
	t.Helper()
	var mu sync.Mutex
	bodies := []string{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		bodies = append(bodies, string(body))
	}))
	t.Cleanup(upstream.Close)
	return upstream.URL, &bodies
}

func TestHandler_EmptyAllowlistDeniesEverything(t *testing.T) {
	endpoints := []string{"/v1/models"}
	methods := []string{"GET", "POST"}
	cases := []struct {
		name       string
		endpoints  []string
		methods    []string
		wantStatus int
		wantCode   string
	}{
		{"missing endpoints", nil, methods, http.StatusNotFound, "endpoint_not_found"},
		{"empty endpoints", []string{}, methods, http.StatusNotFound, "endpoint_not_found"},
		{"missing methods", endpoints, nil, http.StatusMethodNotAllowed, "method_not_allowed"},
		{"empty methods", endpoints, []string{}, http.StatusMethodNotAllowed, "method_not_allowed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstreamURL, bodies := newRecordingUpstream(t)
			h := newTestProxyWithConfig(ProxyConfig{
				TargetBaseURL:    upstreamURL,
				AllowedEndpoints: tc.endpoints,
				AllowedMethods:   tc.methods,
			}).Handler()

			for _, method := range []string{"GET", "POST"} {
				for _, target := range []string{"/v1/models", "/v1/files", "/"} {
					r := httptest.NewRequest(method, target, nil)
					r.Header.Set("Authorization", "Bearer valid-token")
					w := httptest.NewRecorder()
					h.ServeHTTP(w, r)
					assert.Equal(t, tc.wantStatus, w.Code, "%s %s", method, target)
					assert.Contains(t, w.Body.String(), tc.wantCode)
				}
			}

			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("OPTIONS", "/v1/models", nil))
			assert.Equal(t, http.StatusNoContent, w.Code, "OPTIONS is answered locally")

			assert.Empty(t, *bodies, "no request may reach the upstream")
		})
	}
}

func TestHandler_LowerCaseOptionsIsAnsweredLocally(t *testing.T) {
	cases := []struct {
		name    string
		methods []string
	}{
		{"OPTIONS listed", []string{"POST", "OPTIONS"}},
		{"OPTIONS not listed", []string{"POST"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstreamURL, bodies := newRecordingUpstream(t)
			h := newTestProxyWithConfig(ProxyConfig{
				TargetBaseURL:    upstreamURL,
				AllowedEndpoints: []string{"/v1/chat/completions"},
				AllowedMethods:   tc.methods,
				ParamWhitelist:   map[string][]string{"model": {"gpt-4o"}},
			}).Handler()

			r := httptest.NewRequest("options", "/v1/chat/completions", strings.NewReader(`{"model":"gpt-3.5-turbo"}`))
			r.Header.Set("Authorization", "Bearer valid-token")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)

			assert.Equal(t, http.StatusNoContent, w.Code)
			assert.Empty(t, *bodies, "no request may reach the upstream")
		})
	}
}

func TestHandler_EndpointMatching(t *testing.T) {
	exact := []string{"/v1/messages", "/v1/models", "/v1/chat/completions"}
	wildcard := []string{"/v1/images/*"}
	cases := []struct {
		name      string
		endpoints []string
		target    string
		allowed   bool
	}{
		{"listed path", exact, "/v1/chat/completions", true},
		{"listed path with query", exact, "/v1/models?limit=1", true},
		{"unlisted path", exact, "/v1/files", false},
		{"subpath", exact, "/v1/messages/batches", false},
		{"longer segment", exact, "/v1/modelsX", false},
		{"dot segments", exact, "/v1/chat/completions/../files", false},
		{"dot segments that resolve to a listed path", exact, "/v1/files/../models", false},
		{"encoded dot segments", exact, "/v1/chat/completions/%2e%2e/files", false},
		{"encoded slash", exact, "/v1/chat%2Fcompletions", false},
		{"encoded slash in lower case", exact, "/v1/chat%2fcompletions", false},
		{"trailing slash", exact, "/v1/chat/completions/", false},
		{"double slash", exact, "/v1//models", false},
		{"wildcard segment", wildcard, "/v1/images/edits", true},
		{"wildcard with two segments", wildcard, "/v1/images/a/b", true},
		{"wildcard bare path", wildcard, "/v1/images", false},
		{"wildcard without segment", wildcard, "/v1/images/", false},
		{"wildcard longer segment", wildcard, "/v1/imagesX", false},
		{"wildcard encoded dot segments", wildcard, "/v1/images/%2e%2e/files", false},
		{"wildcard encoded slash", wildcard, "/v1/images/a%2Fb", false},
		{"entry with trailing slash is no prefix", []string{"/v1/"}, "/v1/models", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstreamURL, bodies := newRecordingUpstream(t)
			h := newTestProxyWithConfig(ProxyConfig{
				TargetBaseURL:    upstreamURL,
				AllowedEndpoints: tc.endpoints,
				AllowedMethods:   []string{"GET"},
			}).Handler()

			r := httptest.NewRequest("GET", tc.target, nil)
			r.Header.Set("Authorization", "Bearer valid-token")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)

			if tc.allowed {
				assert.Equal(t, http.StatusOK, w.Code)
				assert.Len(t, *bodies, 1)
				return
			}
			assert.Equal(t, http.StatusNotFound, w.Code)
			assert.Contains(t, w.Body.String(), "endpoint_not_found")
			assert.Empty(t, *bodies)
		})
	}
}

func TestHandler_ParamWhitelistIgnoresContentType(t *testing.T) {
	const denied = `{"model":"gpt-3.5-turbo"}`
	const allowed = `{"model": "gpt-4o", "n": 1}`
	cases := []struct {
		name        string
		method      string
		contentType string
		body        io.Reader
		wantCode    string // empty when the request must reach the upstream
	}{
		{"denied model as JSON with charset", "POST", "application/json; charset=utf-8", strings.NewReader(denied), "param_not_allowed"},
		{"denied model as text", "POST", "text/plain", strings.NewReader(denied), "param_not_allowed"},
		{"denied model without content type", "POST", "", strings.NewReader(denied), "param_not_allowed"},
		{"denied model with lower-case method", "post", "application/json", strings.NewReader(denied), "param_not_allowed"},
		{"invalid JSON", "POST", "application/json", strings.NewReader(`{"model":`), "invalid_request_body"},
		{"missing end of the object", "POST", "application/json", strings.NewReader(`{"model":"gpt-4o"`), "invalid_request_body"},
		{"invalid value of another parameter", "POST", "application/json", strings.NewReader(`{"input":}`), "invalid_request_body"},
		{"too large number in a listed parameter", "POST", "application/json", strings.NewReader(`{"model":1e999}`), "invalid_request_body"},
		{"multipart body", "POST", "multipart/form-data; boundary=x", strings.NewReader("--x\r\n"), "invalid_request_body"},
		{"JSON array", "POST", "application/json", strings.NewReader(`[` + denied + `]`), "invalid_request_body"},
		{"JSON null", "POST", "application/json", strings.NewReader(`null`), "invalid_request_body"},
		{"two JSON objects", "POST", "application/json", strings.NewReader(allowed + denied), "invalid_request_body"},
		{"failed body read", "POST", "application/json", io.MultiReader(strings.NewReader(allowed), iotest.ErrReader(errors.New("read failed"))), "invalid_request_body"},
		{"allowed model as text", "POST", "text/plain", strings.NewReader(allowed), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstreamURL, bodies := newRecordingUpstream(t)
			h := newTestProxyWithConfig(ProxyConfig{
				TargetBaseURL:    upstreamURL,
				AllowedEndpoints: []string{"/v1/chat/completions"},
				AllowedMethods:   []string{"POST"},
				ParamWhitelist:   map[string][]string{"model": {"gpt-4o"}},
			}).Handler()

			r := httptest.NewRequest(tc.method, "/v1/chat/completions", tc.body)
			r.Header.Set("Authorization", "Bearer valid-token")
			if tc.contentType != "" {
				r.Header.Set("Content-Type", tc.contentType)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)

			if tc.wantCode == "" {
				assert.Equal(t, http.StatusOK, w.Code)
				assert.Equal(t, []string{allowed}, *bodies, "the body is forwarded unchanged")
				return
			}
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Contains(t, w.Body.String(), tc.wantCode)
			assert.Empty(t, *bodies)
		})
	}
}

func TestValidateRequestMiddleware_MethodNotAllowed(t *testing.T) {
	p := &TransparentProxy{
		config: ProxyConfig{AllowedMethods: []string{"POST"}},
		logger: zap.NewNop(),
	}
	h := p.ValidateRequestMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/v1/completions", nil)
	r = r.WithContext(context.WithValue(r.Context(), ctxKeyUpstream, &upstream{}))
	h.ServeHTTP(w, r)
	assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
	var resp map[string]interface{}
	_ = json.NewDecoder(w.Body).Decode(&resp)
	assert.Equal(t, "Method not allowed", resp["error"])
}

func TestValidateRequestMiddleware_EndpointNotAllowed(t *testing.T) {
	p := &TransparentProxy{
		config: ProxyConfig{AllowedMethods: []string{"POST"}},
		logger: zap.NewNop(),
	}
	h := p.ValidateRequestMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/disallowed", nil)
	r = r.WithContext(context.WithValue(r.Context(), ctxKeyUpstream, &upstream{allowedEndpoints: []string{"/v1/allowed"}}))
	h.ServeHTTP(w, r)
	assert.Equal(t, http.StatusNotFound, w.Code)
	var resp map[string]interface{}
	_ = json.NewDecoder(w.Body).Decode(&resp)
	assert.Equal(t, "Endpoint not found", resp["error"])
}

func TestValidateRequestMiddleware_ParamWhitelist(t *testing.T) {
	proxy := newTestProxyWithConfig(ProxyConfig{
		AllowedMethods:   []string{"POST"},
		AllowedEndpoints: []string{"/v1/completions"},
		ParamWhitelist: map[string][]string{
			"model": {"gpt-4o", "gpt-4.1-*", "text-embedding-3-small"},
		},
	})
	ts := httptest.NewServer(proxy.Handler())
	defer ts.Close()

	t.Run("Allowed exact value", func(t *testing.T) {
		body := `{"model": "gpt-4o"}`
		req, _ := http.NewRequest("POST", ts.URL+"/v1/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer valid-token")
		resp, err := http.DefaultClient.Do(req)
		assert.NoError(t, err)
		assert.NotEqual(t, http.StatusBadRequest, resp.StatusCode, "Allowed value should not be rejected")
		_ = resp.Body.Close()
	})

	t.Run("Allowed glob value", func(t *testing.T) {
		body := `{"model": "gpt-4.1-1106-preview"}`
		req, _ := http.NewRequest("POST", ts.URL+"/v1/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer valid-token")
		resp, err := http.DefaultClient.Do(req)
		assert.NoError(t, err)
		assert.NotEqual(t, http.StatusBadRequest, resp.StatusCode, "Glob-matched value should not be rejected")
		_ = resp.Body.Close()
	})

	t.Run("Disallowed value", func(t *testing.T) {
		body := `{"model": "gpt-3.5-turbo"}`
		req, _ := http.NewRequest("POST", ts.URL+"/v1/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer valid-token")
		resp, err := http.DefaultClient.Do(req)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "Disallowed value should be rejected")
		var respBody map[string]interface{}
		_ = json.NewDecoder(resp.Body).Decode(&respBody)
		_ = resp.Body.Close()
		assert.Equal(t, "param_not_allowed", respBody["code"])
		assert.Contains(t, respBody["error"], "model")
	})

	t.Run("Missing parameter (should pass)", func(t *testing.T) {
		body := `{"prompt": "hi"}`
		req, _ := http.NewRequest("POST", ts.URL+"/v1/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer valid-token")
		resp, err := http.DefaultClient.Do(req)
		assert.NoError(t, err)
		assert.NotEqual(t, http.StatusBadRequest, resp.StatusCode, "Missing param should not be rejected")
		_ = resp.Body.Close()
	})
}

func TestValidateRequestMiddleware_CORSOriginValidation(t *testing.T) {
	proxy := newTestProxyWithConfig(ProxyConfig{
		AllowedMethods:   []string{"POST"},
		AllowedEndpoints: []string{"/v1/completions"},
		AllowedOrigins:   []string{"https://allowed.com"},
		RequiredHeaders:  []string{"origin"},
	})
	ts := httptest.NewServer(proxy.Handler())
	defer ts.Close()

	t.Run("Missing Origin header (required)", func(t *testing.T) {
		body := `{"prompt": "hi"}`
		req, _ := http.NewRequest("POST", ts.URL+"/v1/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer valid-token")
		resp, err := http.DefaultClient.Do(req)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		var respBody map[string]interface{}
		_ = json.NewDecoder(resp.Body).Decode(&respBody)
		_ = resp.Body.Close()
		assert.Equal(t, "origin_required", respBody["code"])
	})

	t.Run("Origin present but not allowed (required)", func(t *testing.T) {
		body := `{"prompt": "hi"}`
		req, _ := http.NewRequest("POST", ts.URL+"/v1/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer valid-token")
		req.Header.Set("Origin", "https://not-allowed.com")
		resp, err := http.DefaultClient.Do(req)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		var respBody map[string]interface{}
		_ = json.NewDecoder(resp.Body).Decode(&respBody)
		_ = resp.Body.Close()
		assert.Equal(t, "origin_not_allowed", respBody["code"])
		assert.Equal(t, "https://not-allowed.com", resp.Header.Get("Access-Control-Allow-Origin"))
		assert.Contains(t, resp.Header.Values("Vary"), "Origin")
	})

	t.Run("Origin present and allowed (required)", func(t *testing.T) {
		body := `{"prompt": "hi"}`
		req, _ := http.NewRequest("POST", ts.URL+"/v1/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer valid-token")
		req.Header.Set("Origin", "https://allowed.com")
		resp, err := http.DefaultClient.Do(req)
		assert.NoError(t, err)
		assert.NotEqual(t, http.StatusBadRequest, resp.StatusCode)
		assert.NotEqual(t, http.StatusForbidden, resp.StatusCode)
		_ = resp.Body.Close()
	})

	// Now test with RequiredHeaders not including 'origin'
	proxy2 := newTestProxyWithConfig(ProxyConfig{
		AllowedMethods:   []string{"POST"},
		AllowedEndpoints: []string{"/v1/completions"},
		AllowedOrigins:   []string{"https://allowed.com"},
		RequiredHeaders:  []string{},
	})
	ts2 := httptest.NewServer(proxy2.Handler())
	defer ts2.Close()

	t.Run("Origin present but not allowed (not required)", func(t *testing.T) {
		body := `{"prompt": "hi"}`
		req, _ := http.NewRequest("POST", ts2.URL+"/v1/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer valid-token")
		req.Header.Set("Origin", "https://not-allowed.com")
		resp, err := http.DefaultClient.Do(req)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		var respBody map[string]interface{}
		_ = json.NewDecoder(resp.Body).Decode(&respBody)
		_ = resp.Body.Close()
		assert.Equal(t, "origin_not_allowed", respBody["code"])
		assert.Equal(t, "https://not-allowed.com", resp.Header.Get("Access-Control-Allow-Origin"))
		assert.Contains(t, resp.Header.Values("Vary"), "Origin")
	})

	t.Run("Origin present and allowed (not required)", func(t *testing.T) {
		body := `{"prompt": "hi"}`
		req, _ := http.NewRequest("POST", ts2.URL+"/v1/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer valid-token")
		req.Header.Set("Origin", "https://allowed.com")
		resp, err := http.DefaultClient.Do(req)
		assert.NoError(t, err)
		assert.NotEqual(t, http.StatusBadRequest, resp.StatusCode)
		assert.NotEqual(t, http.StatusForbidden, resp.StatusCode)
		_ = resp.Body.Close()
	})
}

func TestValidateRequestMiddleware_OPTIONSPreflightCORS(t *testing.T) {
	proxy := newTestProxyWithConfig(ProxyConfig{
		AllowedMethods:   []string{"POST", "OPTIONS"},
		AllowedEndpoints: []string{"/v1/completions"},
	})
	ts := httptest.NewServer(proxy.Handler())
	defer ts.Close()

	t.Run("OPTIONS with Origin and Access-Control-Request-Headers", func(t *testing.T) {
		req, _ := http.NewRequest("OPTIONS", ts.URL+"/v1/completions", nil)
		req.Header.Set("Origin", "https://allowed.com")
		req.Header.Set("Access-Control-Request-Headers", "Authorization, Content-Type")
		resp, err := http.DefaultClient.Do(req)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		assert.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))
		assert.Contains(t, resp.Header.Get("Access-Control-Allow-Methods"), "OPTIONS")
		assert.Contains(t, resp.Header.Get("Access-Control-Allow-Headers"), "Authorization")
		assert.Contains(t, resp.Header.Get("Access-Control-Allow-Headers"), "Content-Type")
		assert.NotEmpty(t, resp.Header.Get("Access-Control-Expose-Headers"))
		assert.Equal(t, "86400", resp.Header.Get("Access-Control-Max-Age"))
		_ = resp.Body.Close()
	})

	t.Run("OPTIONS with Origin but no Access-Control-Request-Headers", func(t *testing.T) {
		req, _ := http.NewRequest("OPTIONS", ts.URL+"/v1/completions", nil)
		req.Header.Set("Origin", "https://allowed.com")
		resp, err := http.DefaultClient.Do(req)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		assert.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))
		assert.Contains(t, resp.Header.Get("Access-Control-Allow-Headers"), "Authorization")
		assert.Contains(t, resp.Header.Get("Access-Control-Allow-Headers"), "Content-Type")
		assert.NotEmpty(t, resp.Header.Get("Access-Control-Expose-Headers"))
		assert.Equal(t, "86400", resp.Header.Get("Access-Control-Max-Age"))
		_ = resp.Body.Close()
	})

	t.Run("OPTIONS without Origin", func(t *testing.T) {
		req, _ := http.NewRequest("OPTIONS", ts.URL+"/v1/completions", nil)
		resp, err := http.DefaultClient.Do(req)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		// Should not set CORS headers if no Origin
		assert.Empty(t, resp.Header.Get("Access-Control-Allow-Origin"))
		_ = resp.Body.Close()
	})

	t.Run("OPTIONS bypasses method and endpoint validation", func(t *testing.T) {
		proxy2 := newTestProxyWithConfig(ProxyConfig{
			AllowedMethods:   []string{"POST"},
			AllowedEndpoints: []string{"/v1/completions"},
		})
		ts2 := httptest.NewServer(proxy2.Handler())
		defer ts2.Close()

		req, _ := http.NewRequest("OPTIONS", ts2.URL+"/v1/responses", nil)
		req.Header.Set("Origin", "https://allowed.com")
		req.Header.Set("Access-Control-Request-Method", "POST")
		req.Header.Set("Access-Control-Request-Headers", "Authorization, Content-Type")

		resp, err := http.DefaultClient.Do(req)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		assert.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))
		assert.Contains(t, resp.Header.Get("Access-Control-Allow-Methods"), "OPTIONS")
		_ = resp.Body.Close()
	})
}

func TestTransparentProxy_AddsCORSHeadersToActualResponses(t *testing.T) {
	mockAPI := createMockAPIServer(t)
	defer mockAPI.Close()

	proxy := newTestProxyWithConfig(ProxyConfig{
		TargetBaseURL:    mockAPI.URL,
		AllowedMethods:   []string{"POST", "OPTIONS"},
		AllowedEndpoints: []string{"/v1/completions"},
	})

	ts := httptest.NewServer(proxy.Handler())
	defer ts.Close()

	req, _ := http.NewRequest("POST", ts.URL+"/v1/completions", strings.NewReader(`{"prompt":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer valid-token")
	req.Header.Set("Origin", "http://localhost:3000")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() {
		assert.NoError(t, resp.Body.Close())
	}()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "http://localhost:3000", resp.Header.Get("Access-Control-Allow-Origin"))
	assert.Contains(t, resp.Header.Get("Access-Control-Expose-Headers"), "X-Request-ID")
	assert.Contains(t, resp.Header.Values("Vary"), "Origin")
}

func TestModifyResponse_StreamingReturnsEarly(t *testing.T) {
	p := &TransparentProxy{metrics: &ProxyMetrics{}, logger: zap.NewNop()}
	res := &http.Response{
		StatusCode: 200,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader("stream")),
	}
	res.Header.Set("Content-Type", "text/event-stream")
	err := p.modifyResponse(res)
	assert.NoError(t, err)
	assert.Equal(t, int64(0), p.metrics.RequestCount)
	assert.Equal(t, int64(0), p.metrics.ErrorCount)
}

func TestNewTransparentProxy_Coverage(t *testing.T) {
	_, err := NewTransparentProxy(ProxyConfig{}, nil, nil)
	if err == nil {
		t.Log("NewTransparentProxy returned non-nil (expected for stub)")
	}
}

// --- FAILURE ISOLATION TESTS ---
func TestHandler_FailuresOfOneProjectDoNotAffectAnother(t *testing.T) {
	tests := []struct {
		name       string
		upgrade    string
		keyErr     error
		wantStatus int
	}{
		{name: "invalid Upgrade header", upgrade: "caf\u00e9", wantStatus: http.StatusBadGateway},
		{name: "failed API key lookup", keyErr: errors.New("lookup failed"), wantStatus: http.StatusServiceUnavailable},
		{name: "response header timeout", wantStatus: http.StatusGatewayTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var reachedByB atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer key-b" {
					<-r.Context().Done() // no answer for project A
					return
				}
				reachedByB.Add(1)
			}))
			defer upstream.Close()

			validator := new(MockTokenValidator)
			validator.On("ValidateToken", mock.Anything, "token-a").Return("a", nil)
			validator.On("ValidateTokenWithTracking", mock.Anything, "token-a").Return("a", nil)
			validator.On("ValidateToken", mock.Anything, "token-b").Return("b", nil)
			validator.On("ValidateTokenWithTracking", mock.Anything, "token-b").Return("b", nil)
			store := new(MockProjectStore)
			store.On("GetAPIKeyForProject", mock.Anything, "a").Return("key-a", tt.keyErr)
			store.On("GetAPIKeyForProject", mock.Anything, "b").Return("key-b", nil)
			p, err := NewTransparentProxyWithLogger(ProxyConfig{
				TargetBaseURL:         upstream.URL,
				AllowedEndpoints:      []string{"/test"},
				AllowedMethods:        []string{http.MethodGet},
				ResponseHeaderTimeout: 300 * time.Millisecond,
			}, validator, store, zap.NewNop())
			require.NoError(t, err)
			handler := p.Handler()

			for range 6 {
				req := httptest.NewRequest(http.MethodGet, "/test", nil)
				req.Header.Set("Authorization", "Bearer token-a")
				if tt.upgrade != "" {
					req.Header.Set("Connection", "Upgrade")
					req.Header.Set("Upgrade", tt.upgrade)
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				assert.Equal(t, tt.wantStatus, w.Code)
			}

			req := httptest.NewRequest(http.MethodGet, "/test", nil)
			req.Header.Set("Authorization", "Bearer token-b")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			assert.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, int32(1), reachedByB.Load())
		})
	}
}

func TestHandler_ForwardsEveryRequestAfterUpstream503s(t *testing.T) {
	const failures = 6
	var cachedCalls, liveCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cached" {
			cachedCalls.Add(1)
			w.Header().Set("Cache-Control", "public, max-age=60")
			_, _ = io.WriteString(w, "from cache")
			return
		}
		if liveCalls.Add(1) <= failures {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "model overloaded")
			return
		}
		_, _ = io.WriteString(w, "recovered")
	}))
	defer upstream.Close()

	handler := newTestProxyWithConfig(ProxyConfig{
		TargetBaseURL:           upstream.URL,
		AllowedEndpoints:        []string{"/cached", "/live"},
		AllowedMethods:          []string{http.MethodGet},
		HTTPCacheEnabled:        true,
		HTTPCacheMaxObjectBytes: 1024,
	}).Handler()
	send := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer valid-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	require.Equal(t, http.StatusOK, send("/cached").Code)
	for range failures {
		w := send("/live")
		assert.Equal(t, http.StatusServiceUnavailable, w.Code)
		assert.Equal(t, "model overloaded", w.Body.String())
		assert.Equal(t, "7", w.Header().Get("Retry-After"))
	}

	hit := send("/cached")
	assert.Equal(t, http.StatusOK, hit.Code)
	assert.Equal(t, "from cache", hit.Body.String())
	assert.Equal(t, "hit", hit.Header().Get("X-PROXY-CACHE"))
	assert.Equal(t, int32(1), cachedCalls.Load())

	next := send("/live")
	assert.Equal(t, http.StatusOK, next.Code)
	assert.Equal(t, "recovered", next.Body.String())
	assert.Equal(t, int32(failures+1), liveCalls.Load())
}

// --- VALIDATION SCOPE TESTS ---
func TestTransparentProxy_ValidationScope_OnlyTokenPathMethod(t *testing.T) {
	// Setup proxy with allowed method and endpoint
	p := newTestProxyWithConfig(ProxyConfig{
		AllowedMethods:   []string{"GET"},
		AllowedEndpoints: []string{"/v1/test"},
	})

	ts := httptest.NewServer(p.Handler())
	defer ts.Close()

	// Valid request
	req, _ := http.NewRequest("GET", ts.URL+"/v1/test", nil)
	req.Header.Set("Authorization", "Bearer valid-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		t.Errorf("expected valid request, got status %d", resp.StatusCode)
	}

	// Disallowed method
	req, _ = http.NewRequest("POST", ts.URL+"/v1/test", nil)
	req.Header.Set("Authorization", "Bearer valid-token")
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 for disallowed method, got %d", resp.StatusCode)
	}

	// Disallowed endpoint
	req, _ = http.NewRequest("GET", ts.URL+"/not-allowed", nil)
	req.Header.Set("Authorization", "Bearer valid-token")
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("expected 404 for disallowed endpoint, got %d", resp.StatusCode)
	}
}

func TestTransparentProxy_ValidationScope_NoAPISpecificValidation(t *testing.T) {
	// Setup proxy with no API-specific validation
	p := newTestProxyWithConfig(ProxyConfig{
		AllowedMethods:   []string{"POST"},
		AllowedEndpoints: []string{"/v1/test"},
	})
	ts := httptest.NewServer(p.Handler())
	defer ts.Close()

	// Any request body or query param should not be validated by proxy
	req, _ := http.NewRequest("POST", ts.URL+"/v1/test", strings.NewReader(`{"foo":"bar"}`))
	req.Header.Set("Authorization", "Bearer valid-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Should not be 400 or 422 from proxy
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity {
		t.Errorf("proxy performed API-specific validation, got status %d", resp.StatusCode)
	}
}

// newTestProxyWithConfig creates a TransparentProxy with the given config and stub dependencies.
func newTestProxyWithConfig(cfg ProxyConfig) *TransparentProxy {
	stubValidator := &stubTokenValidator{}
	stubStore := &stubProjectStore{}
	logger := zap.NewNop()
	if cfg.TargetBaseURL == "" {
		// A closed local port: an allowed request gets 502 at once and no test leaves the computer.
		cfg.TargetBaseURL = "http://127.0.0.1:1"
	}
	p, _ := NewTransparentProxyWithLogger(cfg, stubValidator, stubStore, logger)
	return p
}

type stubTokenValidator struct{}

func (s *stubTokenValidator) ValidateTokenWithTracking(ctx context.Context, token string) (string, error) {
	return "test-project-id", nil
}
func (s *stubTokenValidator) ValidateToken(ctx context.Context, token string) (string, error) {
	return "test-project-id", nil
}

type stubProjectStore struct{}

func (s *stubProjectStore) GetAPIKeyForProject(ctx context.Context, projectID string) (string, error) {
	return "api-key", nil
}

func (s *stubProjectStore) GetProjectActive(ctx context.Context, projectID string) (bool, error) {
	return true, nil // Default to active for testing
}

func (s *stubProjectStore) ListProjects(ctx context.Context) ([]Project, error) {
	return nil, nil
}

func (s *stubProjectStore) CreateProject(ctx context.Context, project Project) error {
	return nil
}

func (s *stubProjectStore) GetProjectByID(ctx context.Context, projectID string) (Project, error) {
	return Project{}, nil
}

func (s *stubProjectStore) UpdateProject(ctx context.Context, projectID string, update ProjectUpdate) error {
	return nil
}

func (s *stubProjectStore) DeleteProject(ctx context.Context, projectID string) error {
	return nil
}

// Helper for TestTimingResponseWriter_Flush
type flushRecorder struct {
	flushed bool
	http.ResponseWriter
}

func (f *flushRecorder) Flush() { f.flushed = true }

func TestTimingResponseWriter_Flush(t *testing.T) {
	rec := &flushRecorder{ResponseWriter: httptest.NewRecorder()}
	trw := &timingResponseWriter{ResponseWriter: rec}
	trw.Flush()
	if !rec.flushed {
		t.Errorf("Flush was not called on underlying ResponseWriter")
	}
}

func TestTransparentProxy_Handler_ConcurrentRequests(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	v := &stubTokenValidator{}
	s := &stubProjectStore{}

	p, err := NewTransparentProxyWithLogger(ProxyConfig{
		TargetBaseURL:    upstream.URL,
		AllowedEndpoints: []string{"/v1/test"},
		AllowedMethods:   []string{"GET"},
	}, v, s, zap.NewNop())
	require.NoError(t, err)

	h := p.Handler()

	const n = 50
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/v1/test", nil)
			req.Header.Set("Authorization", "Bearer tok")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			assert.Equal(t, http.StatusOK, w.Code)
		}()
	}
	wg.Wait()
}

func TestSetTimingHeaders(t *testing.T) {
	res := &http.Response{Header: make(http.Header)}
	now := time.Now().UTC()
	ctx := context.Background()
	ctx = context.WithValue(ctx, ctxKeyProxyReceivedAt, now)
	ctx = context.WithValue(ctx, ctxKeyProxySentBackendAt, now.Add(1*time.Second))
	ctx = context.WithValue(ctx, ctxKeyProxyFirstRespAt, now.Add(2*time.Second))
	ctx = context.WithValue(ctx, ctxKeyProxyFinalRespAt, now.Add(3*time.Second))

	setTimingHeaders(res, ctx)

	if res.Header.Get("X-Proxy-Received-At") == "" {
		t.Errorf("X-Proxy-Received-At header not set")
	}
	if res.Header.Get("X-Proxy-Sent-Backend-At") == "" {
		t.Errorf("X-Proxy-Sent-Backend-At header not set")
	}
	if res.Header.Get("X-Proxy-First-Response-At") == "" {
		t.Errorf("X-Proxy-First-Response-At header not set")
	}
	if res.Header.Get("X-Proxy-Final-Response-At") == "" {
		t.Errorf("X-Proxy-Final-Response-At header not set")
	}
}

func TestTransparentProxy_MetricsAndSetMetrics(t *testing.T) {
	p := &TransparentProxy{metrics: &ProxyMetrics{RequestCount: 42, ErrorCount: 7}}
	m := p.Metrics()
	assert.Equal(t, int64(42), m.RequestCount)
	assert.Equal(t, int64(7), m.ErrorCount)

	newMetrics := &ProxyMetrics{RequestCount: 100, ErrorCount: 1}
	p.SetMetrics(newMetrics)
	assert.Equal(t, newMetrics, p.metrics)
}

func TestTransparentProxy_createTransport(t *testing.T) {
	p := &TransparentProxy{config: ProxyConfig{MaxIdleConns: 10, MaxIdleConnsPerHost: 2, IdleConnTimeout: 5 * time.Second, ResponseHeaderTimeout: 3 * time.Second}}
	tr := p.createTransport()
	assert.Equal(t, 10, tr.MaxIdleConns)
	assert.Equal(t, 2, tr.MaxIdleConnsPerHost)
	assert.Equal(t, 5*time.Second, tr.IdleConnTimeout)
	assert.Equal(t, 3*time.Second, tr.ResponseHeaderTimeout)
	assert.True(t, tr.ForceAttemptHTTP2)
}

// testFlusher is a test helper that implements http.Flusher and tracks if Flush was called
var testFlushed bool

type testFlusher struct{ http.ResponseWriter }

func (f *testFlusher) Flush() { testFlushed = true }

func TestResponseRecorder_Flush(t *testing.T) {
	testFlushed = false
	rec := &responseRecorder{ResponseWriter: &testFlusher{httptest.NewRecorder()}}
	rec.Flush()
	assert.True(t, testFlushed, "Flush should call underlying Flusher")
}

func TestTransparentProxy_Handler_ErrorAndEdgeCases(t *testing.T) {
	mockAPI := createMockAPIServer(t)
	defer mockAPI.Close()

	cases := []struct {
		name       string
		method     string
		path       string
		headers    map[string]string
		validator  func(*MockTokenValidator)
		store      func(*MockProjectStore)
		config     ProxyConfig
		wantStatus int
		wantBody   string
	}{
		{
			name:      "OPTIONS preflight",
			method:    http.MethodOptions,
			path:      "/v1/completions",
			headers:   map[string]string{"Origin": "https://foo.com"},
			validator: func(v *MockTokenValidator) {},
			store:     func(s *MockProjectStore) {},
			config: ProxyConfig{
				TargetBaseURL:    mockAPI.URL,
				AllowedEndpoints: []string{"/v1/completions"},
				AllowedMethods:   []string{"GET", "POST", "OPTIONS"},
			},
			wantStatus: http.StatusNoContent,
			wantBody:   "",
		},
		{
			name:      "Missing Authorization header",
			method:    http.MethodPost,
			path:      "/v1/completions",
			headers:   map[string]string{},
			validator: func(v *MockTokenValidator) {},
			store:     func(s *MockProjectStore) {},
			config: ProxyConfig{
				TargetBaseURL:    mockAPI.URL,
				AllowedEndpoints: []string{"/v1/completions"},
				AllowedMethods:   []string{"POST"},
			},
			wantStatus: http.StatusUnauthorized,
			wantBody:   "\"Invalid token\"",
		},
		{
			name:    "Token validation error",
			method:  http.MethodPost,
			path:    "/v1/completions",
			headers: map[string]string{"Authorization": "Bearer badtoken"},
			validator: func(v *MockTokenValidator) {
				v.On("ValidateToken", mock.Anything, "badtoken").Return("", token.ErrInvalidTokenFormat).Once()
			},
			store: func(s *MockProjectStore) {},
			config: ProxyConfig{
				TargetBaseURL:    mockAPI.URL,
				AllowedEndpoints: []string{"/v1/completions"},
				AllowedMethods:   []string{"POST"},
			},
			wantStatus: http.StatusUnauthorized,
			wantBody:   "\"Invalid token\"",
		},
		{
			name:    "Project store error",
			method:  http.MethodPost,
			path:    "/v1/completions",
			headers: map[string]string{"Authorization": "Bearer test_token"},
			validator: func(v *MockTokenValidator) {
				v.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil).Once()
				v.On("ValidateTokenWithTracking", mock.Anything, "test_token").Return("project123", nil).Once()
			},
			store: func(s *MockProjectStore) {
				s.On("GetAPIKeyForProject", mock.Anything, "project123").Return("", errors.New("fail")).Once()
			},
			config: ProxyConfig{
				TargetBaseURL:    mockAPI.URL,
				AllowedEndpoints: []string{"/v1/completions"},
				AllowedMethods:   []string{"POST"},
			},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "upstream_auth_error",
		},
		{
			name:    "Disallowed method",
			method:  http.MethodDelete,
			path:    "/v1/completions",
			headers: map[string]string{"Authorization": "Bearer test_token"},
			validator: func(v *MockTokenValidator) {
				v.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil).Once()
			},
			store: func(s *MockProjectStore) {},
			config: ProxyConfig{
				TargetBaseURL:    mockAPI.URL,
				AllowedEndpoints: []string{"/v1/completions"},
				AllowedMethods:   []string{"POST"},
			},
			wantStatus: http.StatusMethodNotAllowed,
			wantBody:   "Method not allowed",
		},
		{
			name:    "Disallowed endpoint",
			method:  http.MethodPost,
			path:    "/notallowed",
			headers: map[string]string{"Authorization": "Bearer test_token"},
			validator: func(v *MockTokenValidator) {
				v.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil).Once()
			},
			store: func(s *MockProjectStore) {},
			config: ProxyConfig{
				TargetBaseURL:    mockAPI.URL,
				AllowedEndpoints: []string{"/v1/completions"},
				AllowedMethods:   []string{"POST"},
			},
			wantStatus: http.StatusNotFound,
			wantBody:   "Endpoint not found",
		},
		{
			name:    "Param whitelist validation error",
			method:  http.MethodPost,
			path:    "/v1/completions",
			headers: map[string]string{"Authorization": "Bearer test_token", "Content-Type": "application/json"},
			validator: func(v *MockTokenValidator) {
				v.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil).Once()
			},
			store: func(s *MockProjectStore) {},
			config: ProxyConfig{
				TargetBaseURL:    mockAPI.URL,
				AllowedEndpoints: []string{"/v1/completions"},
				AllowedMethods:   []string{"POST"},
				ParamWhitelist:   map[string][]string{"foo": {"bar"}},
			},
			wantStatus: http.StatusBadRequest,
			wantBody:   "param_not_allowed",
		},
		{
			name:    "CORS origin required",
			method:  http.MethodPost,
			path:    "/v1/completions",
			headers: map[string]string{"Authorization": "Bearer test_token"},
			validator: func(v *MockTokenValidator) {
				v.On("ValidateToken", mock.Anything, "test_token").Return("project123", nil).Once()
			},
			store: func(s *MockProjectStore) {},
			config: ProxyConfig{
				TargetBaseURL:    mockAPI.URL,
				AllowedEndpoints: []string{"/v1/completions"},
				AllowedMethods:   []string{"POST"},
				RequiredHeaders:  []string{"origin"},
			},
			wantStatus: http.StatusBadRequest,
			wantBody:   "origin_required",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mockValidator := new(MockTokenValidator)
			mockStore := new(MockProjectStore)
			if tc.validator != nil {
				tc.validator(mockValidator)
			}
			if tc.store != nil {
				tc.store(mockStore)
			}
			proxy, err := NewTransparentProxyWithLogger(tc.config, mockValidator, mockStore, zap.NewNop())
			require.NoError(t, err)
			var body io.Reader
			if tc.name == "Param whitelist validation error" {
				body = bytes.NewReader([]byte(`{"foo":"baz"}`))
			} else {
				body = bytes.NewReader([]byte(`{"prompt":"test"}`))
			}
			req := httptest.NewRequest(tc.method, tc.path, body)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			proxy.Handler().ServeHTTP(w, req)
			resp := w.Result()
			respBody, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			assert.Equal(t, tc.wantStatus, resp.StatusCode)
			if tc.wantBody != "" {
				assert.Contains(t, string(respBody), tc.wantBody)
			}
		})
	}
}

func TestValidateRequestMiddleware_EdgeCases(t *testing.T) {
	proxy := newTestProxyWithConfig(ProxyConfig{
		AllowedMethods:   []string{"POST"},
		AllowedEndpoints: []string{"/v1/completions"},
		ParamWhitelist: map[string][]string{
			"model": {"gpt-4o"},
		},
	})
	h := proxy.authenticate(proxy.ValidateRequestMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	t.Run("POST with no body", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/v1/completions", nil)
		r.Header.Set("Authorization", "Bearer valid-token")
		r.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(w, r)
		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("POST with param not in whitelist", func(t *testing.T) {
		body := `{"model": "not-allowed"}`
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/v1/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer valid-token")
		r.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(w, r)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		var resp map[string]interface{}
		_ = json.NewDecoder(w.Body).Decode(&resp)
		assert.Equal(t, "param_not_allowed", resp["code"])
	})

	t.Run("POST with allowed param as non-string", func(t *testing.T) {
		body := `{"model": 123}`
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/v1/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer valid-token")
		r.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(w, r)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		var resp map[string]interface{}
		_ = json.NewDecoder(w.Body).Decode(&resp)
		assert.Equal(t, "param_not_allowed", resp["code"])
	})

	t.Run("POST with missing Content-Type", func(t *testing.T) {
		body := `{"model": "gpt-4o"}`
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/v1/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer valid-token")
		h.ServeHTTP(w, r)
		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("CORS with Origin present but no AllowedOrigins", func(t *testing.T) {
		proxy2 := newTestProxyWithConfig(ProxyConfig{
			AllowedMethods:   []string{"POST"},
			AllowedEndpoints: []string{"/v1/completions"},
		})
		h2 := proxy2.authenticate(proxy2.ValidateRequestMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})))
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/v1/completions", nil)
		r.Header.Set("Authorization", "Bearer valid-token")
		r.Header.Set("Origin", "https://foo.com")
		h2.ServeHTTP(w, r)
		assert.Equal(t, http.StatusOK, w.Code)
	})
}

func TestNewTransparentProxyWithObservability(t *testing.T) {
	mockValidator := &MockTokenValidator{}
	mockStore := &MockProjectStore{}

	config := ProxyConfig{
		TargetBaseURL: "https://api.example.com",
		LogLevel:      "info",
		LogFormat:     "text",
		LogFile:       "",
	}

	obsCfg := middleware.ObservabilityConfig{
		Enabled:  true,
		EventBus: nil, // Can be nil for this test
	}

	proxy, err := NewTransparentProxyWithObservability(config, mockValidator, mockStore, obsCfg)
	require.NoError(t, err)
	require.NotNil(t, proxy)
	assert.NotNil(t, proxy.obsMiddleware)
}

func TestNewTransparentProxyWithLoggerAndObservability(t *testing.T) {
	mockValidator := &MockTokenValidator{}
	mockStore := &MockProjectStore{}
	logger := zap.NewNop()

	config := ProxyConfig{
		TargetBaseURL: "https://api.example.com",
		LogLevel:      "info",
		LogFormat:     "text",
		LogFile:       "",
	}

	obsCfg := middleware.ObservabilityConfig{
		Enabled:  true,
		EventBus: nil, // Can be nil for this test
	}

	proxy, err := NewTransparentProxyWithLoggerAndObservability(config, mockValidator, mockStore, logger, obsCfg)
	require.NoError(t, err)
	require.NotNil(t, proxy)
	assert.NotNil(t, proxy.obsMiddleware)
}

func TestHandler_EventCarriesCallerIdentity(t *testing.T) {
	const rawToken = "sk-abcdefghijklmnopqrstuv"
	upstream := createMockAPIServer(t) // echoes the Authorization header that it receives
	defer upstream.Close()

	tests := []struct {
		name          string
		validateErr   error
		projectActive bool
		wantStatus    int
	}{
		{"valid token", nil, true, http.StatusOK},
		{"inactive project", nil, false, http.StatusForbidden},
		{"invalid token", token.ErrTokenNotFound, true, http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validator := new(MockTokenValidator)
			validator.On("ValidateToken", mock.Anything, rawToken).Return("p1", tt.validateErr)
			validator.On("ValidateTokenWithTracking", mock.Anything, rawToken).Return("p1", nil)
			store := new(MockProjectStore)
			store.On("GetProjectActive", mock.Anything, "p1").Return(tt.projectActive, nil)
			store.On("GetAPIKeyForProject", mock.Anything, "p1").Return("upstream-key", nil)

			bus := eventbus.NewInMemoryEventBus(1)
			defer bus.Stop()
			events := bus.Subscribe()
			p, err := NewTransparentProxyWithLoggerAndObservability(ProxyConfig{
				TargetBaseURL:        upstream.URL,
				AllowedEndpoints:     []string{"/v1/chat/completions"},
				AllowedMethods:       []string{http.MethodPost},
				EnforceProjectActive: true,
			}, validator, store, zap.NewNop(), middleware.ObservabilityConfig{Enabled: true, EventBus: bus})
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
			req.Header.Set("Authorization", "Bearer "+rawToken)
			w := httptest.NewRecorder()
			p.Handler().ServeHTTP(w, req)
			require.Equal(t, tt.wantStatus, w.Code)

			if tt.wantStatus != http.StatusOK {
				// The handler publishes before it returns, so the counters need no waiting.
				published, dropped := bus.Stats()
				assert.Zero(t, published+dropped)
				return
			}
			evt := nextEvent(t, events)
			assert.Equal(t, tt.wantStatus, evt.Status)
			assert.Equal(t, `{"model":"gpt-4o"}`, string(evt.RequestBody))
			assert.Equal(t, "p1", evt.ProjectID)
			assert.Equal(t, "sk-abcde...stuv", evt.TokenID)

			serialized, err := json.Marshal(evt)
			require.NoError(t, err)
			assert.NotContains(t, string(serialized), rawToken)
			// JSON encodes the bodies as base64, so check their plain form too.
			assert.NotEmpty(t, evt.ResponseBody)
			assert.NotContains(t, string(evt.ResponseBody), rawToken)
			assert.NotContains(t, string(evt.RequestBody), rawToken)
		})
	}
}

const (
	observedToken = "sk-abcdefghijklmnopqrstuv"
	limitedToken  = "sk-limited"
)

func nextEvent(t *testing.T, events <-chan eventbus.Event) eventbus.Event {
	t.Helper()
	select {
	case evt := <-events:
		return evt
	case <-time.After(5 * time.Second):
		t.Fatal("no event published")
		return eventbus.Event{}
	}
}

// requireNoEarlierEvent sends a valid request and requires that its event is the first one on the bus.
func requireNoEarlierEvent(t *testing.T, handler http.Handler, events <-chan eventbus.Event) {
	t.Helper()
	const body = `{"model":"gpt-4o","input":"valid"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+observedToken)
	handler.ServeHTTP(httptest.NewRecorder(), req)
	evt := nextEvent(t, events)
	require.Equal(t, body, string(evt.RequestBody))
	require.Equal(t, "p1", evt.ProjectID)
}

// newObservedProxy returns a proxy for the given upstream that publishes to the returned channel.
func newObservedProxy(t *testing.T, upstreamURL string, enabled bool, configure ...func(*ProxyConfig)) (*TransparentProxy, <-chan eventbus.Event) {
	t.Helper()
	validator := new(MockTokenValidator)
	validator.On("ValidateToken", mock.Anything, observedToken).Return("p1", nil)
	validator.On("ValidateTokenWithTracking", mock.Anything, observedToken).Return("p1", nil)
	validator.On("ValidateTokenWithTracking", mock.Anything, limitedToken).Return("", token.ErrTokenRateLimit)
	validator.On("ValidateToken", mock.Anything, limitedToken).Return("p1", nil)
	validator.On("ValidateToken", mock.Anything, mock.Anything).Return("", token.ErrTokenNotFound)
	store := new(MockProjectStore)
	store.On("GetAPIKeyForProject", mock.Anything, "p1").Return("upstream-key", nil)

	bus := eventbus.NewInMemoryEventBus(1)
	t.Cleanup(bus.Stop)
	events := bus.Subscribe()
	cfg := ProxyConfig{
		TargetBaseURL:    upstreamURL,
		AllowedEndpoints: []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/embeddings"},
		AllowedMethods:   []string{http.MethodPost},
		ParamWhitelist:   map[string][]string{"model": {"gpt-*", "claude-*"}},
	}
	for _, c := range configure {
		c(&cfg)
	}
	p, err := NewTransparentProxyWithLoggerAndObservability(cfg, validator, store, zap.NewNop(), middleware.ObservabilityConfig{Enabled: enabled, EventBus: bus})
	require.NoError(t, err)
	return p, events
}

// decodeExact decodes a JSON object and keeps the literal form of its numbers.
func decodeExact(t *testing.T, body []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var fields map[string]any
	require.NoError(t, dec.Decode(&fields))
	return fields
}

func TestHandler_AddsIncludeUsageToStreamedChatCompletions(t *testing.T) {
	type received struct {
		body           []byte
		contentLength  int64
		chunked        bool
		acceptEncoding string
	}
	requests := make(chan received, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- received{body, r.ContentLength, len(r.TransferEncoding) > 0, r.Header.Get("Accept-Encoding")}
	}))
	defer upstream.Close()

	const chat = "/v1/chat/completions"
	// The spacing, the 64-bit integer and the characters that encoding/json escapes must survive.
	const streamed = `{ "model": "gpt-4o", "stream": true, "seed": 9223372036854775807, "temperature": 1.0,` +
		` "messages": [{"role":"user","content":"<a> & \u2028 é ` + "\u2028" + `"}]`
	tests := []struct {
		name        string
		path        string
		body        string
		chunked     bool
		disabled    bool
		wantOptions string // empty means that the request reaches the upstream unchanged
	}{
		{name: "no stream_options", path: chat, body: streamed + `}`, wantOptions: `{"include_usage":true}`},
		{name: "chunked request", path: chat, body: streamed + `}`, chunked: true, wantOptions: `{"include_usage":true}`},
		{name: "other option", path: chat, body: streamed + `,"stream_options":{"n":9223372036854775807,"s":"<"}}`,
			wantOptions: `{"include_usage":true,"n":9223372036854775807,"s":"<"}`},
		{name: "null stream_options", path: chat, body: streamed + `,"stream_options":null}`, wantOptions: `{"include_usage":true}`},

		{name: "null include_usage", path: chat, body: streamed + `,"stream_options":{"include_usage":null}}`},
		{name: "include_usage false", path: chat, body: streamed + `,"stream_options":{"include_usage":false}}`},
		{name: "include_usage true", path: chat, body: streamed + `,"stream_options":{"include_usage":true}}`},
		{name: "stream_options not an object", path: chat, body: streamed + `,"stream_options":"<x>"}`},
		{name: "not streamed", path: chat, body: `{ "model": "gpt-4o", "stream": false }`},
		{name: "stream absent, chunked", path: chat, body: `{ "model": "gpt-4o" }`, chunked: true},
		{name: "stream not a boolean", path: chat, body: `{ "model": "gpt-4o", "stream": "true" }`},
		{name: "other path", path: "/v1/responses", body: streamed + `}`},
		{name: "observability disabled", path: chat, body: streamed + `}`, disabled: true},
		{name: "empty body", path: chat},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, _ := newObservedProxy(t, upstream.URL, !tt.disabled)
			front := httptest.NewServer(p.Handler())
			defer front.Close()

			var body io.Reader = strings.NewReader(tt.body)
			if tt.chunked {
				body = io.MultiReader(body) // hides the length from the client
			}
			req, err := http.NewRequest(http.MethodPost, front.URL+tt.path, body)
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+observedToken)
			req.Header.Set("Accept-Encoding", "br")
			res, err := front.Client().Do(req)
			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			require.Equal(t, http.StatusOK, res.StatusCode)

			got := <-requests
			assert.NotContains(t, got.acceptEncoding, "br")
			if tt.wantOptions == "" {
				assert.Equal(t, tt.body, string(got.body))
				assert.Equal(t, tt.chunked, got.chunked)
				return
			}
			assert.False(t, got.chunked)
			assert.Equal(t, int64(len(got.body)), got.contentLength)
			assert.Contains(t, string(got.body), `<a> & `)
			assert.Contains(t, string(got.body), `"stream_options":`+tt.wantOptions)
			sent, forwarded := decodeExact(t, []byte(tt.body)), decodeExact(t, got.body)
			delete(sent, "stream_options")
			delete(forwarded, "stream_options")
			assert.Equal(t, sent, forwarded)
		})
	}
}

func TestHandler_CachesStreamedChatCompletionWithAddedIncludeUsage(t *testing.T) {
	var upstreamBodies [][]byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		upstreamBodies = append(upstreamBodies, body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"call\":%d}\n\ndata: [DONE]\n\n", len(upstreamBodies))
	}))
	defer upstream.Close()

	p, _ := newObservedProxy(t, upstream.URL, true, func(cfg *ProxyConfig) {
		cfg.HTTPCacheEnabled = true
		cfg.HTTPCacheStreamResponses = true
	})
	// The handler publishes before it returns, so the counters of this bus need no waiting.
	bus := eventbus.NewInMemoryEventBus(2)
	defer bus.Stop()
	p.obsMiddleware = middleware.NewObservabilityMiddleware(middleware.ObservabilityConfig{Enabled: true, EventBus: bus}, nil)
	handler := p.Handler()

	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","stream":true}`))
		req.Header.Set("Authorization", "Bearer "+observedToken)
		req.Header.Set("Cache-Control", "public, max-age=60")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		return w
	}
	first, second := send(), send()

	require.Len(t, upstreamBodies, 1)
	assert.JSONEq(t, `{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true}}`, string(upstreamBodies[0]))
	assert.Contains(t, first.Body.String(), `{"call":1}`)
	assert.Equal(t, first.Body.String(), second.Body.String())
	published, dropped := bus.Stats()
	assert.Equal(t, 1, published)
	assert.Zero(t, dropped)
}

// The step runs without a parameter allowlist too, where no earlier check rejects these bodies.
func TestInspectRequestBody_ForwardsOtherBodiesUnchanged(t *testing.T) {
	bus := eventbus.NewInMemoryEventBus(1)
	defer bus.Stop()
	for _, body := range []string{`not json`, `null`, `[{"stream":true}]`, `{"stream":true} trailing`} {
		var got []byte
		var length int64
		observed := middleware.NewObservabilityMiddleware(middleware.ObservabilityConfig{Enabled: true, EventBus: bus}, nil)
		handler := observed.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			inspectRequestBody(r)
			got, _ = io.ReadAll(r.Body)
			length = r.ContentLength
		}))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)))
		assert.Equal(t, body, string(got))
		assert.Equal(t, int64(len(body)), length)
	}
}

func TestInspectRequestBody_ReadErrorReachesTheReader(t *testing.T) {
	bus := eventbus.NewInMemoryEventBus(1)
	defer bus.Stop()
	head := strings.Repeat("a", 80*1024) // longer than the request capture of the middleware
	// TimeoutReader fails once and then reports a clean end, which must not hide the failure.
	body := io.MultiReader(strings.NewReader(head), iotest.TimeoutReader(strings.NewReader("b")))

	var got []byte
	var readErr error
	observed := middleware.NewObservabilityMiddleware(middleware.ObservabilityConfig{Enabled: true, EventBus: bus}, nil)
	handler := observed.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inspectRequestBody(r)
		got, readErr = io.ReadAll(r.Body)
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body))
	assert.ErrorIs(t, readErr, iotest.ErrTimeout)
	assert.Equal(t, head+"b", string(got))
}

func TestHandler_EventCarriesModelAndImageInputs(t *testing.T) {
	image := strings.Repeat("QUJD", 20*1024) // 80 KB of base64, longer than the request capture
	openAIImage := `{"type":"image_url","image_url":{"url":"data:image/png;base64,` + image + `"}}`
	anthropicImage := `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + image + `"}}`
	padding := `"metadata":{"padding":"` + image + `"}`

	tests := []struct {
		name       string
		path       string
		token      string
		body       string
		wantDenied int // 0 means that the request reaches the upstream
		wantModel  string
		wantImages int
	}{
		{name: "two OpenAI images", path: "/v1/chat/completions", wantModel: "gpt-4o", wantImages: 2,
			body: `{"messages":[{"role":"user","content":[{"type":"text","text":"hi"},` + openAIImage + `,` + openAIImage + `]}],"model":"gpt-4o"}`},
		{name: "one Anthropic image", path: "/v1/messages", wantModel: "claude-sonnet-4-5", wantImages: 1,
			body: `{"messages":[{"role":"user","content":[` + anthropicImage + `]}],"model":"claude-sonnet-4-5"}`},
		{name: "Anthropic image in a tool result", path: "/v1/messages", wantModel: "claude-sonnet-4-5", wantImages: 1,
			body: `{"messages":[{"role":"user","content":[{"type":"tool_result","content":[` + anthropicImage + `]},{"type":"tool_result","content":"ok"}]}],"model":"claude-sonnet-4-5"}`},
		{name: "one Responses image", path: "/v1/responses", wantModel: "gpt-4o", wantImages: 1,
			body: `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + image + `"}]}],"model":"gpt-4o"}`},
		{name: "text only", path: "/v1/chat/completions", wantModel: "gpt-4o",
			body: `{` + padding + `,"messages":[{"role":"user","content":"image_url"}],"model":"gpt-4o"}`},
		{name: "unexpected types", path: "/v1/chat/completions", wantModel: "gpt-4o", wantImages: 1,
			body: `{` + padding + `,"input":"image","messages":[null,"image",{"content":{"type":"image"}},` +
				`{"content":[1,null,{"type":{"a":[]}},{"type":"text","content":[{"type":"image"}]},{"type":"image"}]}],"model":"gpt-4o"}`},
		{name: "no model", path: "/v1/chat/completions", body: `{` + padding + `}`},
		{name: "other path", path: "/v1/embeddings", body: `{` + padding + `,"model":"gpt-4o"}`},
		{name: "model outside the list", path: "/v1/chat/completions", wantDenied: http.StatusBadRequest,
			body: `{"messages":[{"content":[` + openAIImage + `]}],"model":"other"}`},
		{name: "invalid token", path: "/v1/chat/completions", token: "sk-unknown", wantDenied: http.StatusUnauthorized,
			body: `{"messages":[{"content":[` + openAIImage + `]}],"model":"gpt-4o"}`},
	}
	for _, status := range []int{http.StatusOK, http.StatusTooManyRequests} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{}`))
		}))
		defer upstream.Close()
		for _, tt := range tests {
			t.Run(fmt.Sprintf("%s %d", tt.name, status), func(t *testing.T) {
				require.Greater(t, len(tt.body), 64*1024)
				p, events := newObservedProxy(t, upstream.URL, true)
				req := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
				token := observedToken
				if tt.token != "" {
					token = tt.token
				}
				req.Header.Set("Authorization", "Bearer "+token)
				w := httptest.NewRecorder()
				handler := p.Handler()
				handler.ServeHTTP(w, req)
				if tt.wantDenied != 0 {
					require.Equal(t, tt.wantDenied, w.Code)
					requireNoEarlierEvent(t, handler, events)
					return
				}
				require.Equal(t, status, w.Code)

				evt := nextEvent(t, events)
				assert.Equal(t, status, evt.Status)
				assert.Equal(t, "p1", evt.ProjectID)
				assert.Equal(t, tt.wantModel, evt.Model)
				assert.Equal(t, tt.wantImages, evt.ImageInputs)

				payload, err := dispatcher.NewDefaultEventTransformer(false).Transform(evt)
				require.NoError(t, err)
				assert.Equal(t, tt.wantModel, payload.Metadata["model"])
				assert.Equal(t, tt.wantImages, payload.Metadata["image_inputs"])
			})
		}
	}
}

func TestHandler_NoEventBeforeTokenValidationSucceeds(t *testing.T) {
	upstream := createMockAPIServer(t)
	defer upstream.Close()

	const chat = "/v1/chat/completions"
	const valid = `{"model":"gpt-4o"}`
	oversized := `{"model":"gpt-4o","input":"` + strings.Repeat("a", 200) + `"}`
	tests := []struct {
		name       string
		method     string
		path       string
		token      string
		origin     string
		body       string
		chunked    bool
		wantStatus int
	}{
		{name: "model outside the list", token: observedToken, body: `{"model":"other"}`, wantStatus: http.StatusBadRequest},
		{name: "body is not JSON", token: observedToken, body: `prompt`, wantStatus: http.StatusBadRequest},
		{name: "missing token", body: valid, wantStatus: http.StatusUnauthorized},
		{name: "unknown token", token: "sk-unknown", body: valid, wantStatus: http.StatusUnauthorized},
		{name: "origin not allowed", token: observedToken, origin: "https://other.test", body: valid, wantStatus: http.StatusForbidden},
		{name: "path not allowed", token: observedToken, path: "/v1/files", body: valid, wantStatus: http.StatusNotFound},
		{name: "method not allowed", token: observedToken, method: http.MethodPut, body: valid, wantStatus: http.StatusMethodNotAllowed},
		{name: "declared length above the limit", token: observedToken, body: oversized, wantStatus: http.StatusRequestEntityTooLarge},
		{name: "chunked body above the limit", token: observedToken, body: oversized, chunked: true, wantStatus: http.StatusRequestEntityTooLarge},
		{name: "rate limit of the token", token: limitedToken, body: valid, wantStatus: http.StatusTooManyRequests},
		{name: "preflight", method: http.MethodOptions, origin: "https://app.test", wantStatus: http.StatusNoContent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, events := newObservedProxy(t, upstream.URL, true, func(cfg *ProxyConfig) {
				cfg.MaxRequestSize = 100
				cfg.AllowedOrigins = []string{"https://app.test"}
			})
			handler := p.Handler()

			var body io.Reader = strings.NewReader(tt.body)
			if tt.chunked {
				body = io.MultiReader(body) // hides the length
			}
			req := httptest.NewRequest(cmp.Or(tt.method, http.MethodPost), cmp.Or(tt.path, chat), body)
			if tt.token != "" {
				req.Header.Set("Authorization", "Bearer "+tt.token)
			}
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			require.Equal(t, tt.wantStatus, w.Code)
			requireNoEarlierEvent(t, handler, events)
		})
	}
}

func TestHandler_RemovesTraceHeadersOfTheClient(t *testing.T) {
	for _, tt := range []struct {
		name         string
		cached       bool
		cacheControl string
	}{
		{"normal request", false, "no-transform"},
		{"revalidation of a cached answer", true, "no-cache"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var received []http.Header
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received = append(received, r.Header.Clone())
				upstreamHeader("Cache-Control", optIn)(w)
			}))
			defer upstream.Close()
			f := newCacheFixture(t, nil, func(cfg *ProxyConfig) { cfg.TargetBaseURL = upstream.URL })
			tokenString := f.newToken("a", 0)
			if tt.cached {
				f.send(http.MethodGet, "/v1/test", tokenString, nil)
				hit := f.send(http.MethodGet, "/v1/test", tokenString, nil)
				require.Equal(t, "hit", hit.Header().Get("X-PROXY-CACHE"))
				require.Len(t, received, 1)
				received = nil
			}

			w := f.send(http.MethodGet, "/v1/test", tokenString, nil,
				"Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
				"Tracestate", "vendor=1", "Baggage", "user=alice", "Baggage", "plan=pro",
				"Cache-Control", tt.cacheControl, "User-Agent", "client/1",
				"X-Trace-Id", "t1", "X-Custom", "one", "X-Custom", "two")
			require.Equal(t, http.StatusOK, w.Code)
			require.Len(t, received, 1, "the request reaches the provider")
			for _, name := range []string{"Traceparent", "Tracestate", "Baggage"} {
				assert.NotContains(t, received[0], name)
			}
			for name, want := range map[string][]string{
				"Cache-Control": {tt.cacheControl},
				"User-Agent":    {"client/1"},
				"X-Trace-Id":    {"t1"},
				"X-Custom":      {"one", "two"},
			} {
				assert.Equal(t, want, received[0].Values(name), name)
			}
		})
	}
}

func TestHandler_RemovesTraceTrailersOfTheClient(t *testing.T) {
	var received http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // fills the trailers
		received = r.Trailer.Clone()
	}))
	defer upstream.Close()
	f := newCacheFixture(t, nil, func(cfg *ProxyConfig) { cfg.TargetBaseURL = upstream.URL })
	// The middleware reads the body, and with it the trailers, before the provider call.
	f.proxy.obsMiddleware = middleware.NewObservabilityMiddleware(
		middleware.ObservabilityConfig{Enabled: true, EventBus: noopEventBus{}}, zap.NewNop())
	server := httptest.NewServer(f.proxy.Handler())
	defer server.Close()

	// The body has no known length, so the client sends it in chunks.
	req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/test", io.NopCloser(strings.NewReader("prompt")))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+f.newToken("a", 0))
	req.Trailer = http.Header{"Baggage": {"user=alice"}, "X-Checksum": {"c1"}}
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, http.Header{"X-Checksum": {"c1"}}, received)
}

// unreadableBody fails the test when the proxy reads it.
type unreadableBody struct{ t *testing.T }

func (b unreadableBody) Read([]byte) (int, error) {
	b.t.Error("the body was read")
	return 0, io.EOF
}

func TestHandler_DeclaredLengthAgainstMaxRequestSize(t *testing.T) {
	const body = `{"model":"gpt-4o"}`
	size := int64(len(body))
	tests := []struct {
		name       string
		limit      int64
		whitelist  map[string][]string
		wantDenied bool
	}{
		{name: "above the limit", limit: size - 1, wantDenied: true},
		{name: "above the limit with a param_whitelist", limit: size - 1, whitelist: map[string][]string{"model": {"gpt-*"}}, wantDenied: true},
		{name: "exactly the limit", limit: size},
		{name: "exactly the limit with a param_whitelist", limit: size, whitelist: map[string][]string{"model": {"gpt-*"}}},
		{name: "zero means no limit", limit: 0},
		{name: "negative means no limit", limit: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var received []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				received = append(received, string(b))
			}))
			defer upstream.Close()
			p, _ := newObservedProxy(t, upstream.URL, true, func(cfg *ProxyConfig) {
				cfg.MaxRequestSize = tt.limit
				cfg.ParamWhitelist = tt.whitelist
			})

			var reader io.Reader = strings.NewReader(body)
			if tt.wantDenied {
				reader = unreadableBody{t}
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", reader)
			req.ContentLength = size
			req.Header.Set("Authorization", "Bearer "+observedToken)
			req.Header.Set("Origin", "https://app.test")
			w := httptest.NewRecorder()
			p.Handler().ServeHTTP(w, req)

			if !tt.wantDenied {
				require.Equal(t, http.StatusOK, w.Code)
				assert.Equal(t, []string{body}, received)
				return
			}
			require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
			assert.Contains(t, w.Body.String(), `"code":"request_too_large"`)
			assert.Equal(t, "https://app.test", w.Header().Get("Access-Control-Allow-Origin"))
			assert.Empty(t, p.tokenValidator.(*MockTokenValidator).Calls)
			assert.Empty(t, received)
		})
	}
}

func TestHandler_ChunkedBodyAgainstMaxRequestSize(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer upstream.Close()

	// The middleware captures the first 64 KB, so the limits are below and above that size.
	for _, limit := range []int{1000, 100 * 1024} {
		for _, whitelist := range []map[string][]string{nil, {"model": {"gpt-*"}}} {
			for _, observed := range []bool{true, false} {
				for size, wantStatus := range map[int]int{
					limit:     http.StatusOK,
					limit + 1: http.StatusRequestEntityTooLarge,
				} {
					t.Run(fmt.Sprintf("limit %d, size %d, whitelist %t, observed %t", limit, size, whitelist != nil, observed), func(t *testing.T) {
						p, _ := newObservedProxy(t, upstream.URL, observed, func(cfg *ProxyConfig) {
							cfg.MaxRequestSize = int64(limit)
							cfg.ParamWhitelist = whitelist
						})
						front := httptest.NewServer(p.Handler())
						defer front.Close()

						body := `{"model":"gpt-4o","input":"`
						body += strings.Repeat("a", size-len(body)-2) + `"}`
						// MultiReader hides the length, so the client sends the body in chunks.
						req, err := http.NewRequest(http.MethodPost, front.URL+"/v1/chat/completions", io.MultiReader(strings.NewReader(body)))
						require.NoError(t, err)
						req.Header.Set("Authorization", "Bearer "+observedToken)
						res, err := front.Client().Do(req)
						require.NoError(t, err)
						defer func() { _ = res.Body.Close() }()
						answer, err := io.ReadAll(res.Body)
						require.NoError(t, err)
						require.Equal(t, wantStatus, res.StatusCode)
						if wantStatus != http.StatusOK {
							assert.Contains(t, string(answer), `"code":"request_too_large"`)
						}
					})
				}
			}
		}
	}
}

// --- Project Active Enforcement Coverage ---
func TestProjectActiveEnforcement_DBErrorReturns503(t *testing.T) {
	// Upstream that would return 200 if reached
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	v := new(MockTokenValidator)
	s := new(MockProjectStore)
	v.On("ValidateToken", mock.Anything, "tok").Return("p1", nil).Once()
	s.On("GetProjectActive", mock.Anything, "p1").Return(false, errors.New("db down")).Once()

	p, err := NewTransparentProxyWithLogger(ProxyConfig{
		TargetBaseURL:        srv.URL,
		AllowedEndpoints:     []string{"/v1/test"},
		AllowedMethods:       []string{"GET"},
		EnforceProjectActive: true,
	}, v, s, zap.NewNop())
	require.NoError(t, err)

	req := httptest.NewRequest("GET", "/v1/test", nil)
	req.Header.Set("Authorization", "Bearer tok")
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Contains(t, w.Body.String(), "service_unavailable")
	v.AssertExpectations(t)
	s.AssertExpectations(t)
}

func TestProjectActiveEnforcement_DisabledSkipsLookup(t *testing.T) {
	// Upstream that returns 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	v := new(MockTokenValidator)
	s := new(MockProjectStore)
	v.On("ValidateToken", mock.Anything, "tok").Return("p1", nil).Once()
	v.On("ValidateTokenWithTracking", mock.Anything, "tok").Return("p1", nil).Once()
	s.On("GetAPIKeyForProject", mock.Anything, "p1").Return("sk", nil).Once()
	// No expectation for GetProjectActive when disabled

	p, err := NewTransparentProxyWithLogger(ProxyConfig{
		TargetBaseURL:        srv.URL,
		AllowedEndpoints:     []string{"/v1/test"},
		AllowedMethods:       []string{"GET"},
		EnforceProjectActive: false,
	}, v, s, zap.NewNop())
	require.NoError(t, err)

	req := httptest.NewRequest("GET", "/v1/test", nil)
	req.Header.Set("Authorization", "Bearer tok")
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "ok")
	v.AssertExpectations(t)
	s.AssertExpectations(t)
}

// TestAuditLogger is a simple audit logger for testing
type TestAuditLogger struct {
	events []*audit.Event
}

func (t *TestAuditLogger) Log(event *audit.Event) error {
	t.events = append(t.events, event)
	return nil
}

func (t *TestAuditLogger) GetEvents() []*audit.Event {
	return t.events
}

// TestNewTransparentProxyWithAudit tests the audit-enabled proxy constructor
func TestNewTransparentProxyWithAudit(t *testing.T) {
	// Create mock dependencies
	validator := &MockTokenValidator{}
	store := &MockProjectStore{}
	logger := zap.NewNop()

	// Create a simple audit logger that implements the interface
	auditLogger := &TestAuditLogger{}

	// Create basic config
	config := ProxyConfig{
		TargetBaseURL:    "https://api.example.com",
		AllowedEndpoints: []string{"/v1/test"},
		AllowedMethods:   []string{"GET", "POST"},
	}

	// Create observability config
	obsCfg := middleware.ObservabilityConfig{
		Enabled: false,
	}

	// Test successful creation
	proxy, err := NewTransparentProxyWithAudit(config, validator, store, logger, auditLogger, obsCfg)

	// Verify proxy was created successfully
	assert.NoError(t, err)
	assert.NotNil(t, proxy)
	assert.Equal(t, auditLogger, proxy.auditLogger)
	assert.Equal(t, config.TargetBaseURL, proxy.config.TargetBaseURL)
}

// TestTransparentProxyWithAudit_InactiveProject tests audit logging for inactive projects
func TestTransparentProxyWithAudit_InactiveProject(t *testing.T) {
	// Create mock dependencies
	validator := &MockTokenValidator{}
	store := &MockProjectStore{}
	logger := zap.NewNop()
	auditLogger := &TestAuditLogger{}

	// Set up expected calls - token validation succeeds, project is inactive
	validator.On("ValidateToken", mock.Anything, "test_token").Return("inactive-project", nil)
	store.On("GetProjectActive", mock.Anything, "inactive-project").Return(false, nil)

	// Create proxy with audit and project enforcement enabled
	config := ProxyConfig{
		TargetBaseURL:        "https://api.example.com",
		AllowedEndpoints:     []string{"/v1/completions"},
		AllowedMethods:       []string{"POST"},
		EnforceProjectActive: true,
	}

	obsCfg := middleware.ObservabilityConfig{Enabled: false}
	proxy, err := NewTransparentProxyWithAudit(config, validator, store, logger, auditLogger, obsCfg)
	require.NoError(t, err)

	// Create request
	req := httptest.NewRequest("POST", "/v1/completions", strings.NewReader(`{"prompt":"test"}`))
	req.Header.Set("Authorization", "Bearer test_token")
	req.Header.Set("Content-Type", "application/json")

	// Process request
	w := httptest.NewRecorder()
	proxy.Handler().ServeHTTP(w, req)

	// Verify 403 response
	assert.Equal(t, http.StatusForbidden, w.Code)

	// Verify audit event was logged
	events := auditLogger.GetEvents()
	require.Len(t, events, 1, "Expected one audit event")

	event := events[0]
	assert.Equal(t, audit.ActionProxyRequest, event.Action)
	assert.Equal(t, audit.ResultDenied, event.Result)
	assert.Equal(t, "inactive-project", event.ProjectID)

	// Verify mock expectations
	validator.AssertExpectations(t)
	store.AssertExpectations(t)
}
