package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/gway/internal/config"
	"github.com/mfittko/gway/internal/database"
	"github.com/mfittko/gway/internal/proxy"
	"github.com/mfittko/gway/internal/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestInitializeAPIRoutes_IncompleteProviders(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "api_providers.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
default_api: complete
apis:
  no_methods:
    base_url: https://no-methods.example.com
    allowed_endpoints: [/v1/test]
    allowed_methods: []
  complete:
    base_url: http://127.0.0.1:1
    allowed_endpoints: [/v1/test]
    allowed_methods: [GET]
  empty:
    base_url: https://empty.example.com
`), 0o600))

	srv, err := New(&config.Config{
		APIConfigPath:      configPath,
		DefaultAPIProvider: "complete",
		EventBusBackend:    "in-memory",
	}, activeTokenStore{}, &mockProjectStore{})
	require.NoError(t, err)
	core, logs := observer.New(zapcore.WarnLevel)
	srv.logger = zap.New(core)
	require.NoError(t, srv.initializeAPIRoutes())

	// One warning per incomplete provider, and no warning about the built-in config.
	got := []map[string]any{}
	for _, entry := range logs.All() {
		got = append(got, entry.ContextMap())
	}
	assert.Equal(t, []map[string]any{
		{"provider": "empty", "empty_lists": []any{"allowed_endpoints", "allowed_methods"}},
		{"provider": "no_methods", "empty_lists": []any{"allowed_methods"}},
	}, got)

	status := func(path string) int {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer sk-AAAAAAAAAAAAAAAAAAAAAA")
		srv.server.Handler.ServeHTTP(rr, req)
		return rr.Code
	}
	assert.Equal(t, http.StatusBadGateway, status("/v1/test"), "the selected provider serves its own path")
	assert.Equal(t, http.StatusNotFound, status("/v1/models"), "the built-in config is not used")
}

type activeTokenStore struct{ *mockTokenStore }

func (activeTokenStore) GetTokenByToken(context.Context, string) (token.TokenData, error) {
	return token.TokenData{ProjectID: "p", IsActive: true}, nil
}

func (activeTokenStore) IncrementTokenUsage(context.Context, string) error { return nil }

func getWithToken(target string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer sk-AAAAAAAAAAAAAAAAAAAAAA")
	return http.DefaultClient.Do(req)
}

// configuredProxy is a server from config.New with one project, one token and a counting upstream.
type configuredProxy struct {
	t        *testing.T
	srv      *Server
	server   *http.Server
	handler  http.Handler
	project  string
	token    string
	upstream atomic.Int32
}

func newConfiguredProxy(t *testing.T, env map[string]string) *configuredProxy {
	t.Helper()
	p := &configuredProxy{t: t}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		p.upstream.Add(1)
		_, _ = io.WriteString(w, `{"usage":{"prompt_tokens":1000000}}`)
	}))
	t.Cleanup(upstream.Close)
	configPath := filepath.Join(t.TempDir(), "api_providers.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
default_api: local
apis:
  local:
    base_url: `+upstream.URL+`
    allowed_endpoints: [/v1/test, /v1/completions, /v1/messages]
    allowed_methods: [POST]
`), 0o600))

	for key, value := range map[string]string{
		"MANAGEMENT_TOKEN":     "invented-management-token",
		"API_CONFIG_PATH":      configPath,
		"DEFAULT_API_PROVIDER": "local",
		"LLM_PROXY_EVENT_BUS":  "in-memory",
		"AUDIT_ENABLED":        "false",
		"HTTP_CACHE_ENABLED":   "false",
		"ENROLLMENT_KEY":       "",
		"LOG_FILE":             "",
		// config.New uses the default for a value that it cannot parse.
		"LLM_PROXY_ENFORCE_PROJECT_ACTIVE": "",
		"LLM_PROXY_ACTIVE_CACHE_TTL":       "",
		"MAX_REQUEST_SIZE":                 "",
	} {
		t.Setenv(key, value)
	}
	for key, value := range env {
		t.Setenv(key, value)
	}
	cfg, err := config.New()
	require.NoError(t, err)
	db, err := database.New(database.Config{Path: ":memory:"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	srv, err := NewWithDatabase(cfg, database.NewDBTokenStoreAdapter(db), db, db)
	require.NoError(t, err)
	require.NoError(t, srv.initializeAPIRoutes())
	p.srv = srv
	p.server = srv.server
	p.handler = srv.server.Handler

	var created struct{ ID, Token string }
	require.NoError(t, json.Unmarshal(p.manage(http.MethodPost, "/manage/projects", `{"name":"p","api_key":"key"}`), &created))
	p.project = created.ID
	require.NoError(t, json.Unmarshal(p.manage(http.MethodPost, "/manage/tokens", `{"project_id":"`+p.project+`","duration_minutes":60}`), &created))
	p.token = created.Token
	return p
}

func (p *configuredProxy) send(method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	p.handler.ServeHTTP(rr, req)
	return rr
}

func (p *configuredProxy) manage(method, path, body string) []byte {
	p.t.Helper()
	rr := p.send(method, path, "invented-management-token", body)
	require.Less(p.t, rr.Code, 300, rr.Body.String())
	return rr.Body.Bytes()
}

func (p *configuredProxy) setActive(active bool) {
	p.t.Helper()
	p.manage(http.MethodPatch, "/manage/projects/"+p.project, fmt.Sprintf(`{"is_active":%t}`, active))
}

func (p *configuredProxy) call(body string) *httptest.ResponseRecorder {
	return p.send(http.MethodPost, "/v1/test", p.token, body)
}

func TestProxyRoute_InactiveProject(t *testing.T) {
	t.Run("denied by default", func(t *testing.T) {
		p := newConfiguredProxy(t, nil)
		p.setActive(false)
		rr := p.call(`{}`)
		assert.Equal(t, http.StatusForbidden, rr.Code)
		assert.Contains(t, rr.Body.String(), `"code":"project_inactive"`)
		assert.Zero(t, p.upstream.Load())
	})
	t.Run("forwarded when the check is off", func(t *testing.T) {
		p := newConfiguredProxy(t, map[string]string{"LLM_PROXY_ENFORCE_PROJECT_ACTIVE": "false"})
		p.setActive(false)
		assert.Equal(t, http.StatusOK, p.call(`{}`).Code)
		assert.Equal(t, int32(1), p.upstream.Load())
	})
	t.Run("forwarded after a new activation", func(t *testing.T) {
		p := newConfiguredProxy(t, map[string]string{"LLM_PROXY_ACTIVE_CACHE_TTL": "50ms"})
		p.setActive(false)
		require.Equal(t, http.StatusForbidden, p.call(`{}`).Code) // caches the inactive status
		p.setActive(true)
		time.Sleep(60 * time.Millisecond) // the TTL has passed
		assert.Equal(t, http.StatusOK, p.call(`{}`).Code)
	})
}

func TestProxyRoute_RefusedRequestIsNoUsageInTheDatabase(t *testing.T) {
	p := newConfiguredProxy(t, map[string]string{"HTTP_CACHE_ENABLED": "true"})
	var created struct{ ID, Token string }
	require.NoError(t, json.Unmarshal(p.manage(http.MethodPost, "/manage/tokens", `{"project_id":"`+p.project+`","duration_minutes":60,"max_requests":1}`), &created))
	usage := func() int {
		var stored struct {
			RequestCount int `json:"request_count"`
		}
		require.NoError(t, json.Unmarshal(p.manage(http.MethodGet, "/manage/tokens/"+created.ID, ""), &stored))
		return stored.RequestCount
	}

	assert.Equal(t, http.StatusNotFound, p.send(http.MethodPost, "/v1/denied", created.Token, `{}`).Code)
	assert.Equal(t, http.StatusMethodNotAllowed, p.send(http.MethodGet, "/v1/test", created.Token, "").Code)
	p.setActive(false)
	assert.Equal(t, http.StatusForbidden, p.send(http.MethodPost, "/v1/test", created.Token, `{}`).Code)
	p.setActive(true)
	assert.Zero(t, usage())

	assert.Equal(t, http.StatusOK, p.send(http.MethodPost, "/v1/test", created.Token, `{}`).Code)
	assert.Equal(t, http.StatusTooManyRequests, p.send(http.MethodPost, "/v1/test", created.Token, `{}`).Code)
	assert.Equal(t, 1, usage())
	assert.Equal(t, int32(1), p.upstream.Load())
}

func TestProxyRoute_MaxRequestSize(t *testing.T) {
	const defaultLimit = 10485760
	for _, tt := range []struct {
		name, setting string
		size          int
		wantStatus    int
	}{
		{"configured limit", "16", 16, http.StatusOK},
		{"above the configured limit", "16", 17, http.StatusRequestEntityTooLarge},
		{"default limit", "", defaultLimit, http.StatusOK},
		{"above the default limit", "", defaultLimit + 1, http.StatusRequestEntityTooLarge},
		{"no limit", "0", defaultLimit + 1, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newConfiguredProxy(t, map[string]string{"MAX_REQUEST_SIZE": tt.setting})
			assert.Equal(t, tt.wantStatus, p.call(strings.Repeat("a", tt.size)).Code)
		})
	}
}

func TestShippedOpenAIConfigMatchesFallback(t *testing.T) {
	shipped, err := proxy.LoadAPIConfigFromFile("../../config/api_providers.yaml")
	require.NoError(t, err)
	want := shipped.APIs["openai"]
	require.NotNil(t, want)
	assert.ElementsMatch(t, []string{
		"/v1/chat/completions", "/v1/models", "/v1/embeddings", "/v1/moderations",
	}, want.AllowedEndpoints)

	srv, err := New(&config.Config{EventBusBackend: "in-memory"}, &mockTokenStore{}, &mockProjectStore{})
	require.NoError(t, err)
	got := srv.fallbackAPIConfig().APIs["openai"]
	assert.Equal(t, want.AllowedEndpoints, got.AllowedEndpoints)
	assert.Equal(t, want.AllowedMethods, got.AllowedMethods)
	assert.NotEmpty(t, got.ParamWhitelist)
	assert.Equal(t, want.ParamWhitelist, got.ParamWhitelist)

	for name, timeouts := range map[string]proxy.TimeoutConfig{
		"shipped openai":    want.Timeouts,
		"built-in fallback": got.Timeouts,
		"shipped anthropic": shipped.APIs["anthropic"].Timeouts,
	} {
		assert.Equal(t, 10*time.Minute, timeouts.Request, name)
		assert.Zero(t, timeouts.ResponseHeader, name)
	}
}

func TestBuiltInConfig_Models(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(upstream.Close)
	p := newConfiguredProxy(t, map[string]string{
		"API_CONFIG_PATH":      filepath.Join(t.TempDir(), "missing.yaml"),
		"DEFAULT_API_PROVIDER": "openai",
		"OPENAI_API_URL":       upstream.URL,
	})
	for status, models := range map[int][]string{
		http.StatusOK: {
			"gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna", "gpt-6-sol", "gpt-6-luna",
			"gpt-6.1-sol", "gpt-6.1-terra", "gpt-6.2-sol",
		},
		// A pattern such as gpt-6* would also allow more expensive models.
		http.StatusBadRequest: {"gpt-5.6-cyber", "gpt-6-astra", "gpt-6.2-cyber", "gpt-6.2-sol-pro"},
	} {
		for _, model := range models {
			rr := p.send(http.MethodPost, "/v1/chat/completions", p.token, `{"model":"`+model+`"}`)
			assert.Equal(t, status, rr.Code, "%s: %s", model, rr.Body)
		}
	}
}

// TestAPIRoutesInitialization tests the initialization of API routes
func TestAPIRoutesInitialization(t *testing.T) {
	// Create a temporary API config file
	tmpFile, err := os.CreateTemp("", "api_config_*.yaml")
	require.NoError(t, err, "Failed to create temp file")
	defer func() {
		if err := os.Remove(tmpFile.Name()); err != nil {
			t.Fatalf("failed to remove temp file: %v", err)
		}
	}()

	// Write test config
	testConfig := `
default_api: test_api
apis:
  test_api:
    base_url: http://127.0.0.1:1
    allowed_endpoints:
      - /v1/test
    allowed_methods:
      - GET
      - POST
    timeouts:
      request: 30s
      response_header: 15s
      idle_connection: 60s
      flush_interval: 100ms
    connection:
      max_idle_conns: 100
      max_idle_conns_per_host: 10
`
	_, err = tmpFile.Write([]byte(testConfig))
	require.NoError(t, err, "Failed to write to temp file")
	err = tmpFile.Close()
	require.NoError(t, err, "Failed to close temp file")

	// Create test configuration
	cfg := &config.Config{
		ListenAddr:         ":8080",
		RequestTimeout:     30 * time.Second,
		APIConfigPath:      tmpFile.Name(),
		DefaultAPIProvider: "test_api",
		EventBusBackend:    "in-memory",
	}
	srv, err := New(cfg, activeTokenStore{}, &mockProjectStore{})
	require.NoError(t, err)

	// Initialize API routes
	err = srv.initializeAPIRoutes()
	require.NoError(t, err, "Failed to initialize API routes")

	// Create test server
	testServer := httptest.NewServer(srv.server.Handler)
	defer testServer.Close()

	// Test allowed endpoint
	respAllowed, err := getWithToken(testServer.URL + "/v1/test")
	require.NoError(t, err, "Failed to make request to allowed endpoint")
	defer func() {
		if err := respAllowed.Body.Close(); err != nil {
			t.Fatalf("failed to close respAllowed body: %v", err)
		}
	}()

	// Nothing listens on the address of the provider.
	assert.Equal(t, http.StatusBadGateway, respAllowed.StatusCode, "Expected endpoint to be found")

	// Test disallowed endpoint
	respDisallowed, err := getWithToken(testServer.URL + "/v1/not_allowed")
	require.NoError(t, err, "Failed to make request to disallowed endpoint")
	defer func() {
		if err := respDisallowed.Body.Close(); err != nil {
			t.Fatalf("failed to close respDisallowed body: %v", err)
		}
	}()

	assert.Equal(t, http.StatusNotFound, respDisallowed.StatusCode, "Expected 404 for disallowed endpoint")

	// Test disallowed method
	req, err := http.NewRequest("DELETE", testServer.URL+"/v1/test", nil)
	require.NoError(t, err, "Failed to create DELETE request")
	req.Header.Set("Authorization", "Bearer sk-AAAAAAAAAAAAAAAAAAAAAA")

	client := &http.Client{}
	respMethod, err := client.Do(req)
	require.NoError(t, err, "Failed to make DELETE request")
	defer func() {
		if err := respMethod.Body.Close(); err != nil {
			t.Fatalf("failed to close respMethod body: %v", err)
		}
	}()

	assert.Equal(t, http.StatusMethodNotAllowed, respMethod.StatusCode, "Expected 405 for disallowed method")
}

// TestDefaultOpenAIFallback tests fallback to default OpenAI configuration
func TestDefaultOpenAIFallback(t *testing.T) {
	// Create test configuration with non-existent config path
	cfg := &config.Config{
		ListenAddr:         ":8080",
		RequestTimeout:     30 * time.Second,
		APIConfigPath:      "/non/existent/path.yaml",
		DefaultAPIProvider: "openai",
		OpenAIAPIURL:       "http://127.0.0.1:1",
		EventBusBackend:    "in-memory",
	}
	srv, err := New(cfg, activeTokenStore{}, &mockProjectStore{})
	require.NoError(t, err)

	// Initialize API routes - should fall back to default OpenAI config
	err = srv.initializeAPIRoutes()
	require.NoError(t, err, "Failed to initialize API routes with fallback")

	// Create test server
	testServer := httptest.NewServer(srv.server.Handler)
	defer testServer.Close()

	// Test common OpenAI endpoint
	respAllowed, err := getWithToken(testServer.URL + "/v1/models")
	require.NoError(t, err, "Failed to make request to OpenAI endpoint")
	defer func() {
		if err := respAllowed.Body.Close(); err != nil {
			t.Fatalf("failed to close respAllowed body: %v", err)
		}
	}()

	// Nothing listens on the address of the provider.
	assert.Equal(t, http.StatusBadGateway, respAllowed.StatusCode, "Expected OpenAI endpoint to be found")

	// Test disallowed endpoint
	respDisallowed, err := getWithToken(testServer.URL + "/v1/not_an_openai_endpoint")
	require.NoError(t, err, "Failed to make request to disallowed endpoint")
	defer func() {
		if err := respDisallowed.Body.Close(); err != nil {
			t.Fatalf("failed to close respDisallowed body: %v", err)
		}
	}()

	assert.Equal(t, http.StatusNotFound, respDisallowed.StatusCode, "Expected 404 for disallowed endpoint")
}
