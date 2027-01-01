package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const (
	clientTraceID     = "0af7651916cd43dd8448eb211c80319c"
	clientTraceparent = "00-" + clientTraceID + "-b7ad6b7169203331-01"
)

// newTracedProxy returns a proxy with the spans on. The project metrics are off unless configure turns them on.
func newTracedProxy(t *testing.T, upstreamURL string, configure ...func(*ProxyConfig)) (*TransparentProxy, *tracetest.InMemoryExporter) {
	t.Helper()
	p := newMeteredProxy(t, upstreamURL, append([]func(*ProxyConfig){func(cfg *ProxyConfig) { cfg.ProjectMetrics = false }}, configure...)...)
	exporter := tracetest.NewInMemoryExporter()
	p.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter), sdktrace.WithSampler(sdktrace.AlwaysSample())), "openai")
	return p, exporter
}

// waitForSpans returns the exported spans. The handler can end after the client has the last byte.
func waitForSpans(t *testing.T, exporter *tracetest.InMemoryExporter) tracetest.SpanStubs {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, span := range exporter.GetSpans() {
			if span.SpanKind == trace.SpanKindServer { // it ends last
				return true
			}
		}
		return false
	}, testGuard, time.Millisecond)
	spans := exporter.GetSpans()
	exporter.Reset()
	return spans
}

func attributesOf(span tracetest.SpanStub) map[string]any {
	attributes := map[string]any{}
	for _, a := range span.Attributes {
		attributes[string(a.Key)] = a.Value.AsInterface()
	}
	return attributes
}

// tracedUpstream answers some cases with token counts and the others as metricsUpstream.
func tracedUpstream(w http.ResponseWriter, r *http.Request) {
	switch r.Header.Get("X-Case") {
	case "usage":
		_, _ = io.WriteString(w, `{"usage":{"prompt_tokens":100,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":60,"cache_write_tokens":10}}}`)
	case "stream with usage":
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: 1\n\n")
		w.(http.Flusher).Flush()
		if strings.Contains(string(body), `"include_usage":true`) {
			_, _ = io.WriteString(w, `data: {"usage":{"prompt_tokens":7,"completion_tokens":2}}`+"\n\n")
		}
	case "server error":
		w.WriteHeader(http.StatusInternalServerError)
	default:
		metricsUpstream(w, r)
	}
}

func TestTracing_SpansOfARequest(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(tracedUpstream))
	defer upstream.Close()
	p, exporter := newTracedProxy(t, upstream.URL, func(cfg *ProxyConfig) {
		cfg.HTTPCacheEnabled = true
		cfg.RequestTimeout = time.Second
	})
	front := httptest.NewServer(p.Handler())
	defer front.Close()

	const (
		chat  = "/v1/chat/completions"
		known = `{"model":"gpt-4o"}`
	)
	type attrs = map[string]any
	request := func(method, route, source string, status int, project bool) attrs {
		a := attrs{"http.request.method": method, "http.route": route, "llm_proxy.source": source, "http.response.status_code": int64(status)}
		if project {
			a["llm_proxy.project.id"] = "p1"
		}
		return a
	}
	provider := func(operation, model string, status int, usage ...int64) attrs {
		a := attrs{"gen_ai.provider.name": "openai"}
		if operation != "" {
			a["gen_ai.operation.name"] = operation
		}
		if model != "" {
			a["gen_ai.request.model"] = model
		}
		if status != 0 {
			a["http.response.status_code"] = int64(status)
		}
		for i, count := range usage {
			a[[]string{"gen_ai.usage.input_tokens", "gen_ai.usage.output_tokens", "gen_ai.usage.cache_read.input_tokens", "gen_ai.usage.cache_write.input_tokens"}[i]] = count
		}
		return a
	}
	const ok, failed = codes.Unset, codes.Error

	for _, tt := range []struct {
		name         string
		upstreamCase string
		method       string // default POST
		path         string
		body         string
		token        string // default observedToken
		noServer     bool   // stop the provider first
		wantName     string
		want         attrs
		wantStatus   codes.Code
		wantProvider string // empty means no provider span
		provider     attrs
		provStatus   codes.Code
	}{
		{name: "normal answer", upstreamCase: "usage", path: chat, body: known,
			wantName: "POST " + chat, want: request("POST", chat, "provider", 200, true),
			wantProvider: "chat gpt-4o", provider: provider("chat", "gpt-4o", 200, 100, 20, 60, 10)},
		{name: "stream", upstreamCase: "stream with usage", path: chat, body: `{"model":"gpt-4o","stream":true}`,
			wantName: "POST " + chat, want: request("POST", chat, "provider", 200, true),
			wantProvider: "chat gpt-4o", provider: provider("chat", "gpt-4o", 200, 7, 2)},
		{name: "broken stream", upstreamCase: "broken stream", path: chat, body: known,
			wantName: "POST " + chat, want: request("POST", chat, "provider", 200, true), wantStatus: failed,
			wantProvider: "chat gpt-4o", provider: provider("chat", "gpt-4o", 200), provStatus: failed},
		{name: "stream that reaches the time limit", upstreamCase: "stalled stream", path: chat, body: known,
			wantName: "POST " + chat, want: request("POST", chat, "provider", 200, true), wantStatus: failed,
			wantProvider: "chat gpt-4o", provider: provider("chat", "gpt-4o", 200), provStatus: failed},
		{name: "no answer before the time limit", upstreamCase: "stalled header", path: chat, body: known,
			wantName: "POST " + chat, want: request("POST", chat, "proxy", 504, true), wantStatus: failed,
			wantProvider: "chat gpt-4o", provider: provider("chat", "gpt-4o", 0), provStatus: failed},
		{name: "embeddings", path: "/v1/embeddings", body: `{"model":"embed"}`,
			wantName: "POST /v1/embeddings", want: request("POST", "/v1/embeddings", "provider", 200, true),
			wantProvider: "embeddings embed", provider: provider("embeddings", "embed", 200)},
		{name: "completions without a model", path: "/v1/completions", body: `{}`,
			wantName: "POST /v1/completions", want: request("POST", "/v1/completions", "provider", 200, true),
			wantProvider: "text_completion", provider: provider("text_completion", "", 200)},
		{name: "path without a model", upstreamCase: "cacheable", method: http.MethodGet, path: "/v1/files/file-1",
			wantName: "GET /v1/files/*", want: request("GET", "/v1/files/*", "provider", 200, true),
			wantProvider: "GET /v1/files/*", provider: provider("", "", 200)},
		{name: "cache hit", upstreamCase: "cacheable", method: http.MethodGet, path: "/v1/files/file-1",
			wantName: "GET /v1/files/*", want: request("GET", "/v1/files/*", "cache", 200, true)},
		{name: "denied token", path: chat, body: known, token: "wrong",
			wantName: "POST " + chat, want: request("POST", chat, "proxy", 401, false)},
		{name: "denied path", path: "/v1/secret/id-1", body: known,
			wantName: "POST other", want: request("POST", "other", "proxy", 404, true)},
		{name: "denied method", method: "INVENTED", path: chat,
			wantName: "_OTHER " + chat, want: request("_OTHER", chat, "proxy", 405, true)},
		{name: "provider refuses", upstreamCase: "refused", path: chat, body: known,
			wantName: "POST " + chat, want: request("POST", chat, "provider", 429, true),
			wantProvider: "chat gpt-4o", provider: provider("chat", "gpt-4o", 429), provStatus: failed},
		{name: "provider error", upstreamCase: "server error", path: chat, body: known,
			wantName: "POST " + chat, want: request("POST", chat, "provider", 500, true), wantStatus: failed,
			wantProvider: "chat gpt-4o", provider: provider("chat", "gpt-4o", 500), provStatus: failed},
		{name: "unknown model", upstreamCase: "unknown model", path: chat, body: `{"model":"invented"}`,
			wantName: "POST " + chat, want: request("POST", chat, "provider", 404, true), wantStatus: ok,
			wantProvider: "chat other", provider: provider("chat", "other", 404), provStatus: failed},
		{name: "unreachable provider", path: chat, body: known, noServer: true,
			wantName: "POST " + chat, want: request("POST", chat, "proxy", 502, true), wantStatus: failed,
			wantProvider: "chat gpt-4o", provider: provider("chat", "gpt-4o", 0), provStatus: failed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.noServer {
				upstream.Close()
			}
			method, token := tt.method, tt.token
			if method == "" {
				method = http.MethodPost
			}
			if token == "" {
				token = observedToken
			}
			req, err := http.NewRequest(method, front.URL+tt.path, strings.NewReader(tt.body))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("X-Case", tt.upstreamCase)
			req.Header.Set("Traceparent", clientTraceparent)
			res, err := front.Client().Do(req)
			require.NoError(t, err)
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()

			spans := waitForSpans(t, exporter)
			server := spans[len(spans)-1]
			got := attributesOf(server)
			assert.NotEmpty(t, got["llm_proxy.request.id"])
			// A cached answer still has the ID of the request that stored it.
			if id := res.Header.Get("X-Request-ID"); id != "" && tt.want["llm_proxy.source"] != "cache" {
				assert.Equal(t, id, got["llm_proxy.request.id"])
			}
			delete(got, "llm_proxy.request.id")
			assert.Equal(t, tt.wantName, server.Name)
			assert.Equal(t, trace.SpanKindServer, server.SpanKind)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantStatus, server.Status.Code)
			assert.Empty(t, server.Status.Description)
			assert.Equal(t, clientTraceID, server.SpanContext.TraceID().String())
			assert.Equal(t, "b7ad6b7169203331", server.Parent.SpanID().String())

			if tt.wantProvider == "" {
				assert.Len(t, spans, 1)
				return
			}
			require.Len(t, spans, 2)
			client := spans[0]
			assert.Equal(t, tt.wantProvider, client.Name)
			assert.Equal(t, trace.SpanKindClient, client.SpanKind)
			assert.Equal(t, tt.provider, attributesOf(client))
			assert.Equal(t, tt.provStatus, client.Status.Code)
			assert.Empty(t, client.Status.Description)
			assert.Equal(t, clientTraceID, client.SpanContext.TraceID().String())
			assert.Equal(t, server.SpanContext.SpanID(), client.Parent.SpanID())
		})
	}
	assert.Empty(t, scrape(t, p), "the spans do not turn the project metrics on")
}

func TestTracing_KeepsTheCostMetric(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(tracedUpstream))
	defer upstream.Close()
	p, exporter := newTracedProxy(t, upstream.URL, func(cfg *ProxyConfig) {
		cfg.ProjectMetrics = true
		cfg.ModelPrices = map[string]map[string]float64{"invented": {"input": 2, "cached_input": 0.5, "cache_write": 3, "output": 10}}
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"invented"}`))
	req.Header.Set("Authorization", "Bearer "+observedToken)
	req.Header.Set("X-Case", "usage")
	p.Handler().ServeHTTP(httptest.NewRecorder(), req)

	assert.Len(t, waitForSpans(t, exporter), 2)
	assert.InDeltaMapValues(t, map[string]float64{
		`llm_proxy_estimated_cost_usd_total{model="invented",project="p1"}`: (30*2 + 60*0.5 + 10*3 + 20*10) / 1e6,
	}, added(nil, scrape(t, p), "llm_proxy_estimated_cost_usd_total"), 1e-12)
}

func TestTracing_ProviderSpanEndsWithTheLastByte(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			_, _ = io.WriteString(w, "last")
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	p, exporter := newTracedProxy(t, upstream.URL, func(cfg *ProxyConfig) { cfg.FlushInterval = -1 })
	front := httptest.NewServer(p.Handler())
	defer front.Close()

	req, err := http.NewRequest(http.MethodPost, front.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","stream":true}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+observedToken)
	res, err := front.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	_, err = io.ReadFull(res.Body, make([]byte, len("first")))
	require.NoError(t, err)
	assert.Empty(t, exporter.GetSpans(), "the stream still runs")
	released := time.Now()
	close(release)
	rest, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	assert.Equal(t, "last", string(rest))

	spans := waitForSpans(t, exporter)
	require.Len(t, spans, 2)
	assert.False(t, spans[0].EndTime.Before(released))
	assert.False(t, spans[1].EndTime.Before(spans[0].EndTime))
}

func TestTracing_ClientAbortEndsBothSpans(t *testing.T) {
	for _, tt := range []struct {
		upstreamCase string
		wantStatus   int64
		wantEvent    bool // ReverseProxy panics only after the header
	}{
		{upstreamCase: "stalled stream", wantStatus: 200, wantEvent: true},
		{upstreamCase: "stalled header", wantStatus: 408},
	} {
		t.Run(tt.upstreamCase, func(t *testing.T) {
			reached := make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(reached)
				metricsUpstream(w, r)
			}))
			defer upstream.Close()
			p, exporter := newTracedProxy(t, upstream.URL)
			front := httptest.NewServer(p.Handler())
			defer front.Close()

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, front.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","stream":true}`))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+observedToken)
			req.Header.Set("X-Case", tt.upstreamCase)
			if tt.wantEvent {
				res, err := front.Client().Do(req)
				require.NoError(t, err)
				defer func() { _ = res.Body.Close() }()
				_, err = io.ReadFull(res.Body, make([]byte, 5))
				require.NoError(t, err)
				cancel()
			} else {
				go func() { <-reached; cancel() }()
				_, err := front.Client().Do(req) //nolint:bodyclose // there is no answer
				require.ErrorIs(t, err, context.Canceled)
			}

			spans := waitForSpans(t, exporter)
			require.Len(t, spans, 2)
			got := attributesOf(spans[1])
			assert.Equal(t, true, got["llm_proxy.client_aborted"])
			assert.Equal(t, tt.wantStatus, got["http.response.status_code"])
			assert.NotContains(t, attributesOf(spans[0]), "gen_ai.usage.input_tokens")
			for _, span := range spans {
				assert.Equal(t, codes.Unset, span.Status.Code, span.Name)
				if !tt.wantEvent {
					assert.Empty(t, span.Events)
					continue
				}
				require.Len(t, span.Events, 1, span.Name)
				assert.Contains(t, fmt.Sprint(span.Events[0].Attributes), "net/http: abort Handler")
			}
		})
	}
}

func TestTracing_ClientAbortInTheRequestBody(t *testing.T) {
	for _, tt := range []struct {
		name         string
		whitelist    map[string][]string
		wantStatuses []int64
	}{
		{"param whitelist", map[string][]string{"model": {"gpt-4o"}}, []int64{400}},
		{"no param whitelist", nil, []int64{408, 502}}, // the transport reports the cancel or the read error
	} {
		t.Run(tt.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(metricsUpstream))
			defer upstream.Close()
			p, exporter := newTracedProxy(t, upstream.URL, func(cfg *ProxyConfig) { cfg.ParamWhitelist = tt.whitelist })
			front := httptest.NewServer(p.Handler())
			defer front.Close()

			conn, err := net.Dial("tcp", front.Listener.Addr().String())
			require.NoError(t, err)
			_, err = io.WriteString(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: proxy\r\nAuthorization: Bearer "+observedToken+
				"\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n"+`{"model":"gpt-4o",`)
			require.NoError(t, err)
			require.NoError(t, conn.Close())

			spans := waitForSpans(t, exporter)
			request := spans[len(spans)-1]
			got := attributesOf(request)
			assert.Equal(t, true, got["llm_proxy.client_aborted"])
			assert.Equal(t, "proxy", got["llm_proxy.source"])
			status, _ := got["http.response.status_code"].(int64)
			assert.Contains(t, tt.wantStatuses, status)
			wantCode := codes.Unset
			if status >= 500 {
				wantCode = codes.Error
			}
			assert.Equal(t, wantCode, request.Status.Code)
		})
	}
}

func TestTracing_ReadTimeoutIsNoClientAbort(t *testing.T) {
	for _, tt := range []struct {
		name         string
		path         string
		whitelist    map[string][]string
		wantStatuses []int
	}{
		{"param whitelist", "/v1/chat/completions", map[string][]string{"model": {"gpt-4o"}}, []int{400}},
		{"no param whitelist", "/v1/chat/completions", nil, []int{408, 502}}, // the transport reports the cancel or the read error
		{"unread body", "/v1/files/file-1", nil, []int{408, 502}},            // the close of the body reads the rest
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, exporter := newTracedProxy(t, "http://127.0.0.1:1", func(cfg *ProxyConfig) { cfg.ParamWhitelist = tt.whitelist })
			front := httptest.NewUnstartedServer(p.Handler())
			front.Config.ReadTimeout = 200 * time.Millisecond
			front.Start()
			defer front.Close()

			conn, err := net.Dial("tcp", front.Listener.Addr().String())
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			require.NoError(t, conn.SetReadDeadline(time.Now().Add(testGuard)))
			_, err = io.WriteString(conn, "POST "+tt.path+" HTTP/1.1\r\nHost: proxy\r\nAuthorization: Bearer "+observedToken+
				"\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n"+`{"model":"gpt-4o",`)
			require.NoError(t, err)
			res, err := http.ReadResponse(bufio.NewReader(conn), nil)
			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			assert.Contains(t, tt.wantStatuses, res.StatusCode)

			spans := waitForSpans(t, exporter)
			got := attributesOf(spans[len(spans)-1])
			assert.NotContains(t, got, "llm_proxy.client_aborted")
			assert.Equal(t, "proxy", got["llm_proxy.source"])
			assert.Equal(t, int64(res.StatusCode), got["http.response.status_code"])
		})
	}
}

func TestTracing_ClientAbortDependsOnTheSource(t *testing.T) {
	for _, tt := range []struct {
		source      string
		status      int
		wantAborted any
		wantCode    codes.Code
	}{
		{sourceProxy, 401, true, codes.Unset},
		{sourceProxy, 503, true, codes.Error},
		{sourceProvider, 200, nil, codes.Unset}, // the client left after the last byte
		{sourceCache, 200, true, codes.Unset},
	} {
		t.Run(fmt.Sprint(tt.source, " ", tt.status), func(t *testing.T) {
			p, exporter := newTracedProxy(t, "http://127.0.0.1:1")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			handler := p.MetricsMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				callInfoFrom(r.Context()).source = tt.source
				cancel()
				w.WriteHeader(tt.status)
			}))
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/files/file-1", nil).WithContext(ctx))

			span := waitForSpans(t, exporter)[0]
			got := attributesOf(span)
			assert.Equal(t, tt.wantAborted, got["llm_proxy.client_aborted"])
			assert.Equal(t, int64(tt.status), got["http.response.status_code"])
			assert.Equal(t, tt.wantCode, span.Status.Code)
		})
	}
}

func TestTracing_NoStatusCodeWithoutAnAnswer(t *testing.T) {
	p, exporter := newTracedProxy(t, "http://127.0.0.1:1")
	handler := p.MetricsMiddleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	assert.PanicsWithValue(t, http.ErrAbortHandler, func() {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/files/file-1", nil))
	})
	spans := waitForSpans(t, exporter)
	assert.NotContains(t, attributesOf(spans[0]), "http.response.status_code")
	assert.Equal(t, codes.Error, spans[0].Status.Code)
}

func TestTracing_SpansContainNoPrivateValue(t *testing.T) {
	const marker = "MARKER"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Answer", marker)
		switch r.Header.Get("X-Case") {
		case "error":
			w.WriteHeader(http.StatusBadRequest)
		case "broken":
			_, _ = io.WriteString(w, marker)
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		_, _ = io.WriteString(w, `{"text":"`+marker+`","usage":{"prompt_tokens":3}}`)
	}))
	defer upstream.Close()
	p, exporter := newTracedProxy(t, upstream.URL)
	store := new(MockProjectStore)
	store.On("GetAPIKeyForProject", mock.Anything, "p1").Return("key-"+marker, nil)
	p.projectStore = store
	validator := new(MockTokenValidator)
	validator.On("ValidateToken", mock.Anything, "token-"+marker).Return("p1", nil)
	validator.On("ValidateTokenWithTracking", mock.Anything, "token-"+marker).Return("p1", nil)
	validator.On("ValidateToken", mock.Anything, mock.Anything).Return("", errors.New(marker))
	p.tokenValidator = validator
	front := httptest.NewServer(p.Handler())
	defer front.Close()

	for _, tt := range []struct{ name, method, path, token, model string }{
		{name: "answer", method: http.MethodPost, path: "/v1/chat/completions", token: "token-" + marker, model: "gpt-4o"},
		{name: "broken", method: http.MethodPost, path: "/v1/chat/completions", token: "token-" + marker, model: "gpt-4o"},
		{name: "error", method: http.MethodPost, path: "/v1/chat/completions", token: "token-" + marker, model: marker},
		{name: "path parameter", method: http.MethodGet, path: "/v1/files/" + marker, token: "token-" + marker},
		{name: "denied token", method: http.MethodPost, path: "/v1/chat/completions", token: "other-" + marker, model: marker},
		{name: "denied path", method: http.MethodPost, path: "/v1/" + marker, token: "token-" + marker},
		{name: "denied method", method: marker, path: "/v1/files/" + marker, token: "token-" + marker},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":%q}]}`, tt.model, marker)
			req, err := http.NewRequest(tt.method, front.URL+tt.path+"?q="+marker, strings.NewReader(body))
			require.NoError(t, err)
			for name, value := range map[string]string{
				"Authorization": "Bearer " + tt.token, "X-Case": tt.name, "User-Agent": marker, "X-Real-IP": marker,
				"Traceparent": clientTraceparent, "Tracestate": "vendor=" + marker, "Baggage": "user=" + marker,
			} {
				req.Header.Set(name, value)
			}
			res, err := front.Client().Do(req)
			require.NoError(t, err)
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()

			spans := waitForSpans(t, exporter)
			encoded, err := json.Marshal(spans)
			require.NoError(t, err)
			for _, text := range []string{string(encoded), fmt.Sprintf("%+v", spans)} {
				assert.Contains(t, text, "http.route", "the search sees the attributes")
				assert.NotContains(t, text, marker)
				assert.NotContains(t, text, "127.0.0.1", "no address of the client or the provider")
			}
			for _, span := range spans {
				assert.Zero(t, span.SpanContext.TraceState().Len())
			}
		})
	}
}

func TestTracing_ProviderReceivesNoTraceContext(t *testing.T) {
	received := make(chan http.Header, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Clone()
		w.Header().Set("Cache-Control", "public, max-age=60")
	}))
	defer upstream.Close()
	p, exporter := newTracedProxy(t, upstream.URL, func(cfg *ProxyConfig) { cfg.HTTPCacheEnabled = true })
	handler := p.Handler()

	for _, tt := range []struct {
		name    string
		headers []string
	}{
		{name: "new trace"},
		{name: "trace of the client that revalidates a cached answer", headers: []string{"Traceparent", clientTraceparent,
			"Tracestate", "vendor=1", "Baggage", "user=alice", "Cache-Control", "no-cache"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/files/file-1", nil)
			req.Header.Set("Authorization", "Bearer "+observedToken)
			for i := 0; i < len(tt.headers); i += 2 {
				req.Header.Set(tt.headers[i], tt.headers[i+1])
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
			require.Len(t, waitForSpans(t, exporter), 2, "tracing is on")
			require.Len(t, received, 1)
			header := <-received
			for _, name := range []string{"Traceparent", "Tracestate", "Baggage"} {
				assert.NotContains(t, header, name)
			}
		})
	}
}

func TestTracing_LogLinesWithARequestIDHaveTheTraceID(t *testing.T) {
	for _, traced := range []bool{true, false} {
		t.Run(fmt.Sprintf("traced=%t", traced), func(t *testing.T) {
			p, _ := newTracedProxy(t, "http://127.0.0.1:1")
			if !traced {
				p.tracer = nil
			}
			core, logs := observer.New(zap.DebugLevel)
			p.logger = zap.New(core)
			failing := new(MockProjectStore)
			failing.On("GetAPIKeyForProject", mock.Anything, "p1").Return("", errors.New("invented"))
			send := func(handler http.Handler, token string) {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{}`))
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Traceparent", clientTraceparent)
				handler.ServeHTTP(httptest.NewRecorder(), req)
			}

			send(p.Handler(), observedToken) // the provider is unreachable
			send(p.Handler(), "wrong")
			p.projectStore = failing
			send(p.Handler(), observedToken)
			failing.On("GetProjectActive", mock.Anything, "p1").Return(false, errors.New("invented"))
			p.config.EnforceProjectActive = true
			send(p.Handler(), observedToken)
			// Handler does not use this middleware and does not set all times.
			send(p.MetricsMiddleware()(p.LoggingMiddleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				ctx := r.Context()
				for i, key := range []contextKey{ctxKeyProxyReceivedAt, ctxKeyProxySentBackendAt, ctxKeyProxyFirstRespAt, ctxKeyProxyFinalRespAt} {
					ctx = context.WithValue(ctx, key, time.Unix(int64(i+1), 0))
				}
				logProxyTimings(p.logger, ctx)
			}))), observedToken)

			messages := map[string]bool{}
			for _, entry := range logs.All() {
				fields := entry.ContextMap()
				if _, ok := fields["request_id"]; !ok {
					continue
				}
				messages[entry.Message] = true
				if traced {
					assert.Equal(t, clientTraceID, fields["trace_id"], entry.Message)
				} else {
					assert.NotContains(t, fields, "trace_id", entry.Message)
				}
			}
			for _, message := range []string{
				"Proxying request", "Proxy error", "Validation error", "Upstream API key lookup failed", "Request started", "Request completed",
				"Proxy overhead (pre-backend)", "Backend latency (first byte)", "Streaming duration", "Total proxy duration",
				"Failed to check project active status",
			} {
				assert.True(t, messages[message], message)
			}
		})
	}
}
