package proxy

import (
	"cmp"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/mfittko/gway/internal/eventbus"
	"github.com/mfittko/gway/internal/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// newRefusalFixture returns a proxy with each check, the response cache and the events on.
func newRefusalFixture(t *testing.T) (*cacheFixture, *eventbus.InMemoryEventBus) {
	t.Helper()
	f := newCacheFixture(t, upstreamHeader("Cache-Control", optIn), func(cfg *ProxyConfig) {
		cfg.ParamWhitelist = map[string][]string{"model": {"gpt-*"}}
		cfg.AllowedOrigins = []string{"https://app.test"}
		cfg.ProjectMetrics = true
	})
	bus := eventbus.NewInMemoryEventBus(10)
	t.Cleanup(bus.Stop)
	f.proxy.obsMiddleware = middleware.NewObservabilityMiddleware(middleware.ObservabilityConfig{Enabled: true, EventBus: bus}, nil)
	return f, bus
}

// The path, the method, the origin and the body of each request are refused too, so the answer shows the first check.
func TestHandler_AuthenticatesBeforeAllOtherChecks(t *testing.T) {
	for _, tt := range []struct {
		name, method, token string // method default PUT
		inactive            bool
		wantStatus          int
		wantBody            string
		wantProject         string
	}{
		{name: "preflight", method: http.MethodOptions, wantStatus: http.StatusNoContent, wantProject: "none"},
		{name: "no token", wantStatus: http.StatusUnauthorized, wantBody: `"code":"invalid_token"`, wantProject: "none"},
		{name: "POST without a token", method: http.MethodPost, wantStatus: http.StatusUnauthorized, wantBody: `"code":"invalid_token"`, wantProject: "none"},
		{name: "unknown token", token: "sk-AAAAAAAAAAAAAAAAAAAAAA", wantStatus: http.StatusUnauthorized, wantBody: `"code":"token_not_found"`, wantProject: "none"},
		{name: "inactive project", token: "valid", inactive: true, wantStatus: http.StatusForbidden, wantBody: `"code":"project_inactive"`, wantProject: "a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, bus := newRefusalFixture(t)
			tokenString := tt.token
			if tokenString == "valid" {
				tokenString = f.newToken("a", 5)
			}
			f.projects.inactive["a"] = tt.inactive

			body := &countingReader{Reader: strings.NewReader(`{"model":"other"}`)}
			req := httptest.NewRequest(cmp.Or(tt.method, http.MethodPut), "/v1/denied", body)
			req.ContentLength = 17
			req.Header.Set("Origin", "https://other.test")
			if tokenString != "" {
				req.Header.Set("Authorization", "Bearer "+tokenString)
			}
			w := httptest.NewRecorder()
			f.proxy.Handler().ServeHTTP(w, req)

			assert.Equal(t, tt.wantStatus, w.Code)
			assert.Contains(t, w.Body.String(), tt.wantBody)
			if tt.wantBody != "" {
				assert.Equal(t, "https://other.test", w.Header().Get("Access-Control-Allow-Origin"), "a browser must be able to read the refusal")
			}
			assert.Zero(t, body.reads)
			assert.Zero(t, f.cache.reads)
			assert.Zero(t, f.upstream.Load())
			if tt.token == "valid" {
				assert.Zero(t, f.tokens.tokens[tokenString].RequestCount)
			}
			published, dropped := bus.Stats()
			assert.Zero(t, published+dropped)
			series := added(nil, scrape(t, f.proxy), "llm_proxy_api_requests_total")
			require.Len(t, series, 1)
			for name := range series {
				assert.Contains(t, name, `project="`+tt.wantProject+`"`)
				assert.Contains(t, name, `route="other"`)
				assert.Contains(t, name, `source="proxy"`)
			}
		})
	}
}

type countingReader struct {
	io.Reader
	reads int
}

func (r *countingReader) Read(b []byte) (int, error) {
	r.reads++
	return r.Reader.Read(b)
}

func TestHandler_RefusedRequestIsNoUsage(t *testing.T) {
	const valid = `{"model":"gpt-4o"}`
	for _, tt := range []struct {
		name, method, path, origin string // default POST /v1/test without an origin
		body                       io.Reader
		statusFails, keyFails      bool
		wantStatus                 int
		wantCode                   string
	}{
		{name: "method", method: http.MethodPut, wantStatus: http.StatusMethodNotAllowed, wantCode: "method_not_allowed"},
		{name: "path", path: "/v1/denied", wantStatus: http.StatusNotFound, wantCode: "endpoint_not_found"},
		{name: "model", body: strings.NewReader(`{"model":"other"}`), wantStatus: http.StatusBadRequest, wantCode: "param_not_allowed"},
		{name: "body is not JSON", body: strings.NewReader(`prompt`), wantStatus: http.StatusBadRequest, wantCode: "invalid_request_body"},
		{name: "body cannot be read", body: iotest.ErrReader(io.ErrUnexpectedEOF), wantStatus: http.StatusBadRequest, wantCode: "invalid_request_body"},
		{name: "origin", origin: "https://other.test", wantStatus: http.StatusForbidden, wantCode: "origin_not_allowed"},
		{name: "project status", statusFails: true, wantStatus: http.StatusServiceUnavailable, wantCode: "service_unavailable"},
		{name: "provider key", keyFails: true, wantStatus: http.StatusServiceUnavailable, wantCode: "upstream_auth_error"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, bus := newRefusalFixture(t)
			f.proxy.projectStore = failingProjectStore{f.projects, tt.statusFails, tt.keyFails}
			limited := f.newToken("a", 1)
			body := tt.body
			if body == nil {
				body = strings.NewReader(valid)
			}
			headers := []string{"Cache-Control", optIn}
			if tt.origin != "" {
				headers = append(headers, "Origin", tt.origin)
			}
			w := f.send(cmp.Or(tt.method, http.MethodPost), cmp.Or(tt.path, "/v1/test"), limited, body, headers...)

			assert.Equal(t, tt.wantStatus, w.Code)
			assert.Contains(t, w.Body.String(), `"code":"`+tt.wantCode+`"`)
			assert.Zero(t, f.tokens.tokens[limited].RequestCount)
			assert.Zero(t, f.upstream.Load())
			if !tt.keyFails {
				assert.Zero(t, f.cache.reads, "a denied request must not get a cached answer")
			}
			published, dropped := bus.Stats()
			assert.Zero(t, published+dropped)
			series := added(nil, scrape(t, f.proxy), "llm_proxy_api_requests_total")
			require.Len(t, series, 1)
			for name := range series {
				assert.Contains(t, name, `project="a"`)
			}

			f.proxy.projectStore = f.projects
			w = f.send(http.MethodPost, "/v1/test", limited, strings.NewReader(valid))
			assert.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, 1, f.tokens.tokens[limited].RequestCount)
			published, _ = bus.Stats()
			assert.Equal(t, 1, published)
		})
	}
}

// The provider can be a second gateway with the same header for its own cache.
func TestHandler_EventForEachProviderRequest(t *testing.T) {
	for _, tt := range []struct {
		name, cacheControl string
		wantHeaders        []string // X-PROXY-CACHE of each answer
		wantEvents         int
	}{
		// Only an answer that the proxy does not store keeps the header of the provider.
		{"not stored", "no-store", []string{"hit", "hit"}, 2},
		{"second answer from the own cache", optIn, []string{"stored", "hit"}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newCacheFixture(t, upstreamHeader("Cache-Control", tt.cacheControl, "X-PROXY-CACHE", "hit"))
			bus := eventbus.NewInMemoryEventBus(10)
			t.Cleanup(bus.Stop)
			f.proxy.obsMiddleware = middleware.NewObservabilityMiddleware(middleware.ObservabilityConfig{Enabled: true, EventBus: bus}, nil)
			tokenString := f.newToken("a", 0)
			for _, want := range tt.wantHeaders {
				w := f.send(http.MethodGet, "/v1/test", tokenString, nil)
				require.Equal(t, http.StatusOK, w.Code)
				require.Equal(t, want, w.Header().Get("X-PROXY-CACHE"))
			}
			published, _ := bus.Stats()
			assert.Equal(t, tt.wantEvents, published)
			assert.Equal(t, int32(tt.wantEvents), f.upstream.Load())
		})
	}
}

// Only a real server makes ReverseProxy panic when an answer ends in the middle.
func TestHandler_EventForAnAnswerThatEndsInTheMiddle(t *testing.T) {
	for _, tt := range []struct {
		name, upstreamCase string
		clientLeaves       bool
	}{
		{"client leaves", "stalled stream", true},
		{"provider ends the connection", "broken stream", false},
		{"idle limit", "stalled stream", false},
		{"complete", "stream", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(metricsUpstream))
			defer upstream.Close()
			p, _ := newObservedProxy(t, upstream.URL, false, func(cfg *ProxyConfig) {
				if tt.name == "idle limit" {
					cfg.RequestTimeout = time.Second
				}
			})
			bus := eventbus.NewInMemoryEventBus(10)
			t.Cleanup(bus.Stop)
			events := bus.Subscribe()
			p.obsMiddleware = middleware.NewObservabilityMiddleware(middleware.ObservabilityConfig{Enabled: true, EventBus: bus}, nil)
			front := httptest.NewServer(p.Handler())
			defer front.Close()

			ctx, cancel := context.WithTimeout(context.Background(), testGuard)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, front.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+observedToken)
			req.Header.Set("X-Case", tt.upstreamCase)
			res, err := front.Client().Do(req)
			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			const sent = "data: 1\n\n"
			got := make([]byte, len(sent))
			_, err = io.ReadFull(res.Body, got)
			require.NoError(t, err)
			require.Equal(t, sent, string(got))
			want := sent
			if tt.clientLeaves {
				cancel()
			} else if tt.name == "complete" {
				rest, err := io.ReadAll(res.Body)
				require.NoError(t, err)
				want += string(rest)
			} else {
				_, err = io.ReadAll(res.Body)
				require.Error(t, err, "the client must see that the answer is not complete")
				require.NoError(t, ctx.Err(), "the proxy must end the answer, not the guard of the test")
			}

			front.Close() // waits for the handler
			published, dropped := bus.Stats()
			require.Equal(t, 1, published)
			assert.Zero(t, dropped)
			evt := <-events
			assert.Equal(t, "p1", evt.ProjectID)
			assert.Equal(t, http.StatusOK, evt.Status)
			assert.Equal(t, want, string(evt.ResponseBody))
			assert.Equal(t, tt.name != "complete", evt.Incomplete)
		})
	}
}

type failingProjectStore struct {
	*cacheProjectStore
	statusFails, keyFails bool
}

func (s failingProjectStore) GetProjectActive(ctx context.Context, projectID string) (bool, error) {
	if s.statusFails {
		return false, io.ErrUnexpectedEOF
	}
	return s.cacheProjectStore.GetProjectActive(ctx, projectID)
}

func (s failingProjectStore) GetAPIKeyForProject(ctx context.Context, projectID string) (string, error) {
	if s.keyFails {
		return "", io.ErrUnexpectedEOF
	}
	return s.cacheProjectStore.GetAPIKeyForProject(ctx, projectID)
}

// Each reader must use the upstream of the request and not the one of the instance config.
func TestUpstream_IsReadFromTheRequest(t *testing.T) {
	p, err := NewTransparentProxyWithLogger(ProxyConfig{
		TargetBaseURL:    "https://instance.test",
		AllowedEndpoints: []string{"/v1/instance"},
		AllowedMethods:   []string{http.MethodPost},
		ParamWhitelist:   map[string][]string{"model": {"instance"}},
	}, nil, nil, zap.NewNop())
	require.NoError(t, err)
	own := &upstream{
		baseURL:          &url.URL{Scheme: "http", Host: "own.test:8443"},
		allowedEndpoints: []string{"/v1/own/*"},
		paramWhitelist:   map[string][]string{"model": {"own"}},
	}
	newRequest := func(path, model string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"`+model+`"}`))
		return r.WithContext(context.WithValue(r.Context(), ctxKeyUpstream, own))
	}

	check := p.ValidateRequestMiddleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, tt := range []struct {
		path, model string
		want        int
	}{
		{"/v1/own/1", "own", http.StatusOK},
		{"/v1/own/1", "instance", http.StatusBadRequest},
		{"/v1/instance", "own", http.StatusNotFound},
	} {
		w := httptest.NewRecorder()
		check.ServeHTTP(w, newRequest(tt.path, tt.model))
		assert.Equal(t, tt.want, w.Code, tt)
	}

	r := newRequest("/v1/own/1", "own")
	p.director(r)
	assert.Equal(t, "http://own.test:8443/v1/own/1", r.URL.String())
	assert.Equal(t, "own.test:8443", r.Host)

	assert.Equal(t, "/v1/own/*", own.route(&url.URL{Path: "/v1/own/1"}))
	assert.Equal(t, "other", own.route(&url.URL{Path: "/v1/instance"}))

	assert.Panics(t, func() { p.director(httptest.NewRequest(http.MethodPost, "/v1/instance", nil)) },
		"a request without an upstream must not reach the address of the instance config")
}
