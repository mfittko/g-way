package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mfittko/gway/internal/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestProviderRequest_NoBillingHeaders(t *testing.T) {
	received := make(chan *http.Request, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // fills the trailers
		received <- r
	}))
	defer upstream.Close()
	p := newTestProxyWithConfig(ProxyConfig{
		TargetBaseURL: upstream.URL, AllowedEndpoints: []string{"/v1/test"}, AllowedMethods: []string{"POST"},
	})
	// The middleware reads the body, and with it the trailers, before the provider call.
	p.obsMiddleware = middleware.NewObservabilityMiddleware(
		middleware.ObservabilityConfig{Enabled: true, EventBus: noopEventBus{}}, zap.NewNop())
	server := httptest.NewServer(p.Handler())
	defer server.Close()

	// The body has no known length, so the client sends it in chunks.
	req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/test", io.NopCloser(strings.NewReader("prompt")))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer valid-token")
	req.Header.Set("OpenAI-Organization", "org-1")
	req.Header.Set("OpenAI-Project", "proj-1")
	req.Header.Set("OpenAI-Beta", "assistants=v2")
	req.Header.Set("Anthropic-Beta", "b1")
	req.Trailer = http.Header{"Openai-Organization": {"org-1"}, "Openai-Project": {"proj-1"}, "X-Checksum": {"c1"}}
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	got := <-received
	assert.Equal(t, http.Header{"X-Checksum": {"c1"}}, got.Trailer)
	assert.NotContains(t, got.Header, "Openai-Organization")
	assert.NotContains(t, got.Header, "Openai-Project")
	assert.Equal(t, "assistants=v2", got.Header.Get("OpenAI-Beta"))
	assert.Equal(t, "b1", got.Header.Get("Anthropic-Beta"))
}

func TestProviderRequest_NoClientAddress(t *testing.T) {
	for _, connection := range []string{"close", "close, X-Forwarded-For"} {
		t.Run(connection, func(t *testing.T) {
			received := make(chan http.Header, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { received <- r.Header }))
			defer upstream.Close()
			server := httptest.NewServer(newTestProxyWithConfig(ProxyConfig{
				TargetBaseURL: upstream.URL, AllowedEndpoints: []string{"/v1/test"}, AllowedMethods: []string{"GET"},
			}).Handler())
			defer server.Close()

			conn, err := net.Dial("tcp", server.Listener.Addr().String())
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			addresses := ""
			for _, name := range []string{
				"X-Forwarded-For", "X-Forwarded", "Forwarded", "X-Real-IP", "X-Client-IP", "True-Client-IP", "X-Cluster-Client-IP",
				"X-Original-Forwarded-For", "X-Envoy-External-Address", "Fastly-Client-IP", "CF-Connecting-IP", "CF-Connecting-IPv6",
			} {
				addresses += name + ": for=203.0.113.7\r\n"
			}
			_, err = fmt.Fprintf(conn, "GET /v1/test HTTP/1.1\r\nHost: gateway.test\r\nAuthorization: Bearer valid-token\r\n"+
				"Connection: %s\r\n%sX-Forwarded-Host: gateway.test\r\nX-Forwarded-Proto: https\r\n\r\n", connection, addresses)
			require.NoError(t, err)
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			require.NoError(t, err)
			_ = resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode)

			header := <-received
			for _, name := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				assert.NotContains(t, header, name)
			}
			for name, values := range header {
				assert.NotContains(t, strings.Join(values, ","), "203.0.113.7", name)
				assert.NotContains(t, strings.Join(values, ","), "127.0.0.1", name)
			}
		})
	}
}

func TestProviderRequest_ListedParameterName(t *testing.T) {
	const nameError = "Send the parameter 'model' only once and with exactly this name"
	for _, tt := range []struct{ name, body, wantError string }{
		{"other case", `{"Model":"secret-value"}`, nameError},
		{"other case next to an allowed value", `{"model":"gpt-4o","MODEL":"secret-value"}`, nameError},
		{"other case with an escape", `{"\u004dodel":"secret-value"}`, nameError},
		{"twice", `{"model":"secret-value","model":"gpt-4o"}`, nameError},
		{"twice with an escape", `{"model":"gpt-4o","\u006dodel":"gpt-4o"}`, nameError},
		{"missing", `{"input":"hi"}`, ""},
		{"other case in a nested object", `{"model":"gpt-4o","metadata":{"Model":"a","model":"b","model":"c"}}`, ""},
		{"another parameter twice", `{"model":"gpt-4o","n":1,"n":2}`, ""},
		{"invalid UTF-8 in another parameter", "{\"model\":\"gpt-4o\",\"input\":\"\xff\\ud800\"}", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			upstreamURL, bodies := newRecordingUpstream(t)
			h := newTestProxyWithConfig(ProxyConfig{
				TargetBaseURL: upstreamURL, AllowedEndpoints: []string{"/v1/moderations"}, AllowedMethods: []string{"POST"},
				ParamWhitelist: map[string][]string{"model": {"gpt-4o"}},
			}).Handler()
			r := httptest.NewRequest(http.MethodPost, "/v1/moderations", strings.NewReader(tt.body))
			r.Header.Set("Authorization", "Bearer valid-token")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)

			if tt.wantError == "" {
				assert.Equal(t, http.StatusOK, w.Code)
				assert.Equal(t, []string{tt.body}, *bodies, "the body is forwarded unchanged")
				return
			}
			assert.Equal(t, http.StatusBadRequest, w.Code)
			var got ErrorResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
			assert.Equal(t, ErrorResponse{Error: tt.wantError, Code: "param_not_allowed"}, got)
			assert.Empty(t, *bodies)
		})
	}
}

func TestListedParams_AmbiguousNameIsStable(t *testing.T) {
	whitelist := map[string][]string{"model": {"*"}, "Model": {"*"}}
	for range 100 { // the iteration order of a map is random
		_, ambiguous, err := listedParams([]byte(`{"MODEL":"x"}`), whitelist)
		require.NoError(t, err)
		require.Equal(t, "Model", ambiguous)
	}
}
