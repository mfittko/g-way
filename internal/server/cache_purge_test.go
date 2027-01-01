package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/mfittko/gway/internal/audit"
	"github.com/mfittko/gway/internal/config"
	"github.com/mfittko/gway/internal/proxy"
	"github.com/mfittko/gway/internal/token"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestHandleCachePurge_Success(t *testing.T) {
	tests := []struct {
		name           string
		requestBody    CachePurgeRequest
		expectedStatus int
		expectedType   string // "exact" or "prefix"
		checkResult    func(t *testing.T, response CachePurgeResponse)
	}{
		{
			name: "exact_purge_nonexistent_key",
			requestBody: CachePurgeRequest{
				Method: "GET",
				URL:    "/v1/models",
			},
			expectedStatus: http.StatusOK,
			expectedType:   "exact",
			checkResult: func(t *testing.T, response CachePurgeResponse) {
				if response.Deleted != false {
					t.Errorf("expected deleted false, got %v", response.Deleted)
				}
			},
		},
		{
			name: "prefix_purge_no_matches",
			requestBody: CachePurgeRequest{
				Method: "GET",
				URL:    "/v1/models",
				Prefix: "nonexistent:",
			},
			expectedStatus: http.StatusOK,
			expectedType:   "prefix",
			checkResult: func(t *testing.T, response CachePurgeResponse) {
				// Should be 0 for no matches
				if response.Deleted != 0.0 { // JSON numbers are float64
					t.Errorf("expected deleted 0, got %v", response.Deleted)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Setup
			server := createTestServerWithRealProxy(t)

			// Create request
			reqBody, _ := json.Marshal(tt.requestBody)
			req := httptest.NewRequest("POST", "/manage/cache/purge", bytes.NewBuffer(reqBody))
			req.Header.Set("Authorization", "Bearer test-token")
			req.Header.Set("Content-Type", "application/json")

			// Execute
			rr := httptest.NewRecorder()
			server.handleCachePurge(rr, req)

			// Verify response status
			if rr.Code != tt.expectedStatus {
				t.Errorf("expected status %d, got %d", tt.expectedStatus, rr.Code)
			}

			// Verify response body
			var response CachePurgeResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
				t.Fatalf("failed to unmarshal response: %v", err)
			}

			tt.checkResult(t, response)
		})
	}
}

func TestHandleCachePurge_ExactDeletesAllVariants(t *testing.T) {
	p := newConfiguredProxy(t, map[string]string{"HTTP_CACHE_ENABLED": "true", "HTTP_CACHE_BACKEND": "in-memory"})
	tokens := []string{p.token}
	var created struct{ ID, Token string }
	require.NoError(t, json.Unmarshal(p.manage(http.MethodPost, "/manage/projects", `{"name":"q","api_key":"key2"}`), &created))
	require.NoError(t, json.Unmarshal(p.manage(http.MethodPost, "/manage/tokens", `{"project_id":"`+created.ID+`","duration_minutes":60}`), &created))
	tokens = append(tokens, created.Token)

	// sendAll requests both URLs for each project with two Accept values and returns the hits per URL.
	sendAll := func() map[string]int {
		hits := map[string]int{}
		for _, tokenString := range tokens {
			for _, accept := range []string{"application/json", "text/plain"} {
				for _, target := range []string{"/v1/test?a=1", "/v1/test?a=2"} {
					req := httptest.NewRequest(http.MethodPost, target, strings.NewReader("{}"))
					req.Header.Set("Authorization", "Bearer "+tokenString)
					req.Header.Set("Accept", accept)
					req.Header.Set("Cache-Control", "public, max-age=60")
					rr := httptest.NewRecorder()
					p.handler.ServeHTTP(rr, req)
					require.Equal(t, http.StatusOK, rr.Code)
					if rr.Header().Get("X-PROXY-CACHE") == "hit" {
						hits[target]++
					}
				}
			}
		}
		return hits
	}
	require.Empty(t, sendAll())
	require.Equal(t, map[string]int{"/v1/test?a=1": 4, "/v1/test?a=2": 4}, sendAll())

	const purge = `{"method":"POST","url":"/v1/test?a=1"}`
	require.JSONEq(t, `{"deleted":true}`, string(p.manage(http.MethodPost, "/manage/cache/purge", purge)))
	require.JSONEq(t, `{"deleted":false}`, string(p.manage(http.MethodPost, "/manage/cache/purge", purge)))
	require.Equal(t, map[string]int{"/v1/test?a=2": 4}, sendAll())
}

func TestHandleCachePurge_RedisErrorIsAFailure(t *testing.T) {
	mr := miniredis.RunT(t)
	auditLog := filepath.Join(t.TempDir(), "audit.log")
	p := newConfiguredProxy(t, map[string]string{
		"HTTP_CACHE_ENABLED": "true",
		"HTTP_CACHE_BACKEND": "redis",
		"REDIS_CACHE_URL":    "redis://" + mr.Addr(),
		"AUDIT_ENABLED":      "true",
		"AUDIT_LOG_FILE":     auditLog,
	})
	mr.SetError("ERR redis failed")

	for purgeType, body := range map[string]string{
		"exact":  `{"method":"GET","url":"/v1/test"}`,
		"prefix": `{"method":"GET","url":"/v1/test","prefix":"a"}`,
	} {
		t.Run(purgeType, func(t *testing.T) {
			rr := p.send(http.MethodPost, "/manage/cache/purge", "invented-management-token", body)
			require.Equal(t, http.StatusInternalServerError, rr.Code)
			require.JSONEq(t, `{"error":"cache purge failed"}`, rr.Body.String())

			content, err := os.ReadFile(auditLog)
			require.NoError(t, err)
			lines := strings.Split(strings.TrimSpace(string(content)), "\n")
			var event audit.Event
			require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &event))
			require.Equal(t, audit.ActionCachePurge, event.Action)
			require.Equal(t, audit.ResultFailure, event.Result)
			require.Equal(t, purgeType, event.Details["purge_type"])
			require.Contains(t, event.Details["error"], "redis failed")
		})
	}
}

func TestHandleCachePurge_Errors(t *testing.T) {
	tests := []struct {
		name           string
		method         string
		requestBody    string
		authHeader     string
		setupServer    func(*Server)
		expectedStatus int
		expectedError  string
	}{
		{
			name:           "method_not_allowed",
			method:         "GET",
			requestBody:    `{"method":"GET","url":"/v1/models"}`,
			authHeader:     "Bearer test-token",
			setupServer:    func(s *Server) {},
			expectedStatus: http.StatusMethodNotAllowed,
			expectedError:  "method not allowed",
		},
		{
			name:           "invalid_json",
			method:         "POST",
			requestBody:    `invalid json`,
			authHeader:     "Bearer test-token",
			setupServer:    func(s *Server) {},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "invalid JSON",
		},
		{
			name:           "missing_method",
			method:         "POST",
			requestBody:    `{"url":"/v1/models"}`,
			authHeader:     "Bearer test-token",
			setupServer:    func(s *Server) {},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "method and url are required",
		},
		{
			name:           "missing_url",
			method:         "POST",
			requestBody:    `{"method":"GET"}`,
			authHeader:     "Bearer test-token",
			setupServer:    func(s *Server) {},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "method and url are required",
		},
		{
			name:           "invalid_url",
			method:         "POST",
			requestBody:    `{"method":"GET","url":"://invalid"}`,
			authHeader:     "Bearer test-token",
			setupServer:    func(s *Server) {},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "invalid URL",
		},
		{
			name:           "proxy_not_available",
			method:         "POST",
			requestBody:    `{"method":"GET","url":"/v1/models"}`,
			authHeader:     "Bearer test-token",
			setupServer:    func(s *Server) { s.proxy = nil },
			expectedStatus: http.StatusInternalServerError,
			expectedError:  "proxy not available",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Setup
			server := createTestServerWithRealProxy(t)
			tt.setupServer(server)

			// Create request
			req := httptest.NewRequest(tt.method, "/manage/cache/purge", strings.NewReader(tt.requestBody))
			if tt.authHeader != "" {
				req.Header.Set("Authorization", tt.authHeader)
			}
			req.Header.Set("Content-Type", "application/json")

			// Execute
			rr := httptest.NewRecorder()
			server.handleCachePurge(rr, req)

			// Verify response status
			if rr.Code != tt.expectedStatus {
				t.Errorf("expected status %d, got %d", tt.expectedStatus, rr.Code)
			}

			// Verify error message
			responseBody := rr.Body.String()
			if !strings.Contains(responseBody, tt.expectedError) {
				t.Errorf("expected error containing %q, got %q", tt.expectedError, responseBody)
			}
		})
	}
}

func TestHandleCachePurge_CacheDisabled(t *testing.T) {
	// Create server with cache disabled
	server := createTestServerWithCacheDisabled(t)

	requestBody := CachePurgeRequest{
		Method: "GET",
		URL:    "/v1/models",
	}

	reqBody, _ := json.Marshal(requestBody)
	req := httptest.NewRequest("POST", "/manage/cache/purge", bytes.NewBuffer(reqBody))
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	server.handleCachePurge(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, rr.Code)
	}

	responseBody := rr.Body.String()
	if !strings.Contains(responseBody, "caching is disabled") {
		t.Errorf("expected error containing 'caching is disabled', got %q", responseBody)
	}
}

// Helper functions

func createTestServerWithRealProxy(t *testing.T) *Server {
	t.Helper()

	cfg := &config.Config{
		ManagementToken: "test-token",
		AuditEnabled:    false,
	}

	// Create a real proxy with caching enabled
	proxyConfig := proxy.ProxyConfig{
		TargetBaseURL:         "https://api.openai.com",
		AllowedEndpoints:      []string{"/v1/models"},
		AllowedMethods:        []string{"GET", "POST"},
		RequestTimeout:        30 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		FlushInterval:         100 * time.Millisecond,
		MaxIdleConns:          10,
		MaxIdleConnsPerHost:   5,
		IdleConnTimeout:       30 * time.Second,
		HTTPCacheEnabled:      true, // Enable caching
		HTTPCacheDefaultTTL:   300 * time.Second,
	}

	tokenStore := &mockTokenStore{}
	projectStore := &mockProjectStore{}

	transparentProxy, err := proxy.NewTransparentProxyWithLogger(proxyConfig,
		token.NewValidator(tokenStore), projectStore, zap.NewNop())
	if err != nil {
		t.Fatalf("failed to create proxy: %v", err)
	}

	server := &Server{
		config:      cfg,
		logger:      zap.NewNop(), // Add logger
		auditLogger: audit.NewNullLogger(),
		proxy:       transparentProxy,
	}

	return server
}

func createTestServerWithCacheDisabled(t *testing.T) *Server {
	t.Helper()

	cfg := &config.Config{
		ManagementToken: "test-token",
		AuditEnabled:    false,
	}

	// Create a proxy with caching disabled
	proxyConfig := proxy.ProxyConfig{
		TargetBaseURL:         "https://api.openai.com",
		AllowedEndpoints:      []string{"/v1/models"},
		AllowedMethods:        []string{"GET", "POST"},
		RequestTimeout:        30 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		FlushInterval:         100 * time.Millisecond,
		MaxIdleConns:          10,
		MaxIdleConnsPerHost:   5,
		IdleConnTimeout:       30 * time.Second,
		HTTPCacheEnabled:      false, // Disable caching
	}

	tokenStore := &mockTokenStore{}
	projectStore := &mockProjectStore{}

	transparentProxy, err := proxy.NewTransparentProxyWithLogger(proxyConfig,
		token.NewValidator(tokenStore), projectStore, zap.NewNop())
	if err != nil {
		t.Fatalf("failed to create proxy: %v", err)
	}

	server := &Server{
		config:      cfg,
		logger:      zap.NewNop(), // Add logger
		auditLogger: audit.NewNullLogger(),
		proxy:       transparentProxy,
	}

	return server
}

// (removed unused mustParseURL helper)

func TestRedisCacheLogin(t *testing.T) {
	const password = "p@s/s:w%o?r#d +"
	protected, open := miniredis.RunT(t), miniredis.RunT(t)
	protected.RequireUserAuth("app", password)
	for name, env := range map[string]map[string]string{
		"from the variables":            {"REDIS_CACHE_URL": "", "REDIS_ADDR": protected.Addr(), "REDIS_USERNAME": "app", "REDIS_PASSWORD": password, "REDIS_TLS": ""},
		"REDIS_CACHE_URL applies alone": {"REDIS_CACHE_URL": "redis://" + open.Addr(), "REDIS_USERNAME": "unknown", "REDIS_PASSWORD": "wrong", "REDIS_TLS": "true"},
	} {
		t.Run(name, func(t *testing.T) {
			env["HTTP_CACHE_ENABLED"], env["HTTP_CACHE_BACKEND"] = "true", "redis"
			p := newConfiguredProxy(t, env)
			require.JSONEq(t, `{"deleted":false}`, string(p.manage(http.MethodPost, "/manage/cache/purge", `{"method":"GET","url":"/v1/test"}`)))
		})
	}
	// The in-memory fallback gives the same answer, so check that both servers got a connection.
	require.NotZero(t, protected.TotalConnectionCount())
	require.NotZero(t, open.TotalConnectionCount())

	t.Run("an invalid REDIS_TLS stops the start", func(t *testing.T) {
		p := newConfiguredProxy(t, map[string]string{"REDIS_CACHE_URL": "", "HTTP_CACHE_BACKEND": "redis", "REDIS_TLS": ""})
		t.Setenv("REDIS_TLS", "yes")
		require.EqualError(t, p.srv.initializeAPIRoutes(), "REDIS_TLS must be true or false")
	})
}
