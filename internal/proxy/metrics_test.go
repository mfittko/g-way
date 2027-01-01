package proxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// scrape returns the value of each series that p exports.
func scrape(t *testing.T, p *TransparentProxy) map[string]float64 {
	t.Helper()
	registry := prometheus.NewRegistry()
	registry.MustRegister(p)
	w := httptest.NewRecorder()
	promhttp.HandlerFor(registry, promhttp.HandlerOpts{}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, w.Code)
	series := map[string]float64{}
	for line := range strings.Lines(w.Body.String()) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		name, value, _ := strings.Cut(strings.TrimSpace(line), "} ")
		if value == "" {
			name, value, _ = strings.Cut(name, " ")
		} else {
			name += "}"
		}
		number, err := strconv.ParseFloat(value, 64)
		require.NoError(t, err)
		series[name] = number
	}
	return series
}

// added returns the series with the prefix that changed, with their change.
func added(before, after map[string]float64, prefix string) map[string]float64 {
	changed := map[string]float64{}
	for name, value := range after {
		if strings.HasPrefix(name, prefix) && value != before[name] {
			changed[name] = value - before[name]
		}
	}
	return changed
}

// metricsUpstream answers by the header X-Case.
func metricsUpstream(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body) // an HTTP/1.1 server sees a disconnect only after the body
	flusher := w.(http.Flusher)
	stream := func() {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher.Flush()
		time.Sleep(60 * time.Millisecond)
		_, _ = io.WriteString(w, "data: 1\n\n")
		flusher.Flush()
	}
	switch r.Header.Get("X-Case") {
	case "early hints":
		w.WriteHeader(http.StatusEarlyHints)
	case "cacheable":
		w.Header().Set("Cache-Control", optIn)
		w.Header().Set("ETag", `"v1"`)
	case "no body":
		w.WriteHeader(http.StatusNoContent)
		return
	case "switching protocols":
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "websocket")
		w.WriteHeader(http.StatusSwitchingProtocols)
		return
	case "stream":
		stream()
		time.Sleep(60 * time.Millisecond)
	case "stalled stream":
		stream()
		<-r.Context().Done()
	case "broken stream":
		stream()
		panic(http.ErrAbortHandler)
	case "stalled header":
		<-r.Context().Done()
		return
	case "unknown model":
		w.WriteHeader(http.StatusNotFound)
	case "refused":
		w.WriteHeader(http.StatusTooManyRequests)
	}
	_, _ = io.WriteString(w, "answer")
}

func newMeteredProxy(t *testing.T, upstreamURL string, configure ...func(*ProxyConfig)) *TransparentProxy {
	t.Helper()
	p, _ := newObservedProxy(t, upstreamURL, false, append([]func(*ProxyConfig){func(cfg *ProxyConfig) {
		cfg.ProjectMetrics = true
		cfg.AllowedEndpoints = []string{"/v1/chat/completions", "/v1/completions", "/v1/embeddings", "/v1/files/*"}
		cfg.AllowedMethods = []string{http.MethodGet, http.MethodPost}
		cfg.ParamWhitelist = nil
	}}, configure...)...)
	return p
}

func TestHandler_MetricsCountEachRequestOnce(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(metricsUpstream))
	defer upstream.Close()
	p := newMeteredProxy(t, upstream.URL, func(cfg *ProxyConfig) {
		cfg.HTTPCacheEnabled = true
		cfg.MaxRequestSize = 100
		cfg.RequestTimeout = time.Second
	})
	front := httptest.NewServer(p.Handler())
	defer front.Close()

	const (
		chat  = "/v1/chat/completions"
		known = `{"model":"gpt-4o"}`
	)
	large := `{"model":"gpt-4o","input":"` + strings.Repeat("a", 100) + `"}`
	labels := func(project, model, route, status, source string) string {
		return fmt.Sprintf(`llm_proxy_api_requests_total{model=%q,project=%q,route=%q,source=%q,status=%q}`, model, project, route, source, status)
	}
	for _, tt := range []struct {
		name      string
		method    string
		path      string
		body      string
		chunked   bool // send the body without a length
		header    []string
		token     string // default observedToken
		cancel    bool   // leave after the first chunk
		noServer  bool   // stop the provider first
		want      string
		wantError bool
	}{
		{name: "answer", path: chat, body: known, want: labels("p1", "gpt-4o", chat, "200", "provider")},
		{name: "completions", path: "/v1/completions", body: `{"model":"gpt-legacy"}`, want: labels("p1", "gpt-legacy", "/v1/completions", "200", "provider")},
		{name: "embeddings", path: "/v1/embeddings", body: `{"model":"embed"}`, want: labels("p1", "embed", "/v1/embeddings", "200", "provider")},
		{name: "body without a model", path: chat, body: `{}`, want: labels("p1", "none", chat, "200", "provider")},
		{name: "early hints", path: chat, body: known, want: labels("p1", "gpt-4o", chat, "200", "provider")},
		{name: "no body", path: chat, body: known, want: labels("p1", "gpt-4o", chat, "204", "provider")},
		{name: "switching protocols", path: chat, body: known, header: []string{"Connection", "Upgrade", "Upgrade", "websocket"}, want: labels("p1", "gpt-4o", chat, "502", "proxy"), wantError: true},
		{name: "stream", path: chat, body: known, want: labels("p1", "gpt-4o", chat, "200", "provider")},
		{name: "stalled stream", path: chat, body: known, cancel: true, want: labels("p1", "gpt-4o", chat, "canceled", "provider")},
		{name: "broken stream", path: chat, body: known, want: labels("p1", "gpt-4o", chat, "broken", "provider"), wantError: true},
		{name: "stalled stream", path: chat, body: known, want: labels("p1", "gpt-4o", chat, "broken", "provider"), wantError: true},
		{name: "stalled header", path: chat, body: known, want: labels("p1", "gpt-4o", chat, "504", "proxy"), wantError: true},
		{name: "cacheable", method: http.MethodGet, path: "/v1/files/file-1", want: labels("p1", "none", "/v1/files/*", "200", "provider")},
		{name: "cacheable", method: http.MethodGet, path: "/v1/files/file-1", want: labels("p1", "none", "/v1/files/*", "200", "cache")},
		{name: "cacheable", method: http.MethodGet, path: "/v1/files/file-1", header: []string{"If-None-Match", `"v1"`}, want: labels("p1", "none", "/v1/files/*", "304", "cache")},
		{name: "denied token", path: chat, body: known, token: "wrong", want: labels("none", "none", chat, "401", "proxy"), wantError: true},
		{name: "denied path", path: "/v1/secret/id-1", body: known, want: labels("p1", "none", "other", "404", "proxy"), wantError: true},
		{name: "declared body above the limit", path: chat, body: large, want: labels("none", "none", chat, "413", "proxy"), wantError: true},
		{name: "chunked body above the limit", path: chat, body: large, chunked: true, want: labels("p1", "none", chat, "413", "proxy"), wantError: true},
		{name: "unknown model", path: chat, body: `{"model":"gpt-invented"}`, want: labels("p1", "other", chat, "404", "provider"), wantError: true},
		{name: "refused", path: chat, body: known, want: labels("p1", "gpt-4o", chat, "429", "provider"), wantError: true},
		{name: "unreachable provider", path: chat, body: known, noServer: true, want: labels("p1", "gpt-4o", chat, "502", "proxy"), wantError: true},
	} {
		t.Run(tt.name+" "+tt.want, func(t *testing.T) {
			if tt.noServer {
				upstream.Close()
			}
			before, totals := scrape(t, p), p.Metrics()

			ctx, cancel := context.WithTimeout(context.Background(), testGuard)
			defer cancel()
			var body io.Reader = strings.NewReader(tt.body)
			if tt.chunked {
				body = io.MultiReader(body)
			}
			method := tt.method
			if method == "" {
				method = http.MethodPost
			}
			req, err := http.NewRequestWithContext(ctx, method, front.URL+tt.path, body)
			require.NoError(t, err)
			token := tt.token
			if token == "" {
				token = observedToken
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("X-Case", tt.name)
			for i := 0; i < len(tt.header); i += 2 {
				req.Header.Set(tt.header[i], tt.header[i+1])
			}
			res, err := front.Client().Do(req)
			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			if tt.cancel {
				_, err = io.ReadFull(res.Body, make([]byte, 5))
				require.NoError(t, err)
				cancel()
			} else {
				_, _ = io.Copy(io.Discard, res.Body)
			}

			// The handler can end after the client has the last byte.
			require.Eventually(t, func() bool { return p.Metrics().RequestCount > totals.RequestCount }, testGuard, time.Millisecond)
			require.Eventually(t, func() bool { return scrape(t, p)["llm_proxy_requests_running"] == 0 }, testGuard, time.Millisecond)
			after := scrape(t, p)
			assert.Equal(t, map[string]float64{tt.want: 1}, added(before, after, "llm_proxy_api_requests_total"))
			assert.Equal(t, totals.RequestCount+1, p.Metrics().RequestCount)
			assert.Equal(t, tt.wantError, p.Metrics().ErrorCount == totals.ErrorCount+1)

			durations := added(before, after, "llm_proxy_request_duration_seconds_count")
			firstBytes := added(before, after, "llm_proxy_time_to_first_byte_seconds_count")
			if !strings.Contains(tt.want, `source="provider"`) {
				assert.Empty(t, durations)
				assert.Empty(t, firstBytes)
				return
			}
			// The labels without project, source and status.
			model, route := labelValue(tt.want, "model"), labelValue(tt.want, "route")
			histogram := fmt.Sprintf("{model=%q,route=%q}", model, route)
			assert.Equal(t, map[string]float64{"llm_proxy_request_duration_seconds_count" + histogram: 1}, durations)
			assert.Equal(t, map[string]float64{"llm_proxy_time_to_first_byte_seconds_count" + histogram: 1}, firstBytes)
			sum := func(name string) float64 { return after[name+histogram] - before[name+histogram] }
			duration, firstByte := sum("llm_proxy_request_duration_seconds_sum"), sum("llm_proxy_time_to_first_byte_seconds_sum")
			assert.Positive(t, firstByte)
			assert.LessOrEqual(t, firstByte, duration+1e-9)
			if strings.Contains(tt.name, "stream") {
				assert.GreaterOrEqual(t, firstByte, 0.06, "the header alone is not the first byte")
				assert.Greater(t, duration, firstByte)
			}
			if tt.name == "stream" {
				assert.GreaterOrEqual(t, duration, 0.12, "the duration ends with the last byte")
			}
		})
	}

	t.Run("buckets", func(t *testing.T) {
		series := scrape(t, p)
		for _, name := range []string{"llm_proxy_request_duration_seconds", "llm_proxy_time_to_first_byte_seconds"} {
			prefix := fmt.Sprintf(`%s_bucket{model="gpt-4o",route=%q,le="`, name, chat)
			var bounds []string
			for _, le := range []string{"0.05", "0.1", "0.25", "0.5", "1", "2.5", "5", "10", "20", "30", "60", "120", "300", "600", "+Inf"} {
				if _, ok := series[prefix+le+`"}`]; ok {
					bounds = append(bounds, le)
				}
			}
			assert.Len(t, bounds, 15)
			assert.Len(t, added(nil, series, prefix), len(bounds))
		}
	})
}

// The server cancels the request context after a read timeout, as it does when the client leaves.
func TestHandler_ReadTimeoutThatBreaksAnAnswerIsNotCanceled(t *testing.T) {
	stop := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "data: 1\n\n")
		w.(http.Flusher).Flush()
		<-stop
	}))
	defer upstream.Close()
	defer close(stop)

	for _, projectMetrics := range []bool{false, true} {
		t.Run(fmt.Sprint("project metrics ", projectMetrics), func(t *testing.T) {
			p := newMeteredProxy(t, upstream.URL, func(cfg *ProxyConfig) { cfg.ProjectMetrics = projectMetrics })
			front := httptest.NewUnstartedServer(p.Handler())
			front.Config.ReadTimeout = 400 * time.Millisecond
			front.Start()
			defer front.Close()

			conn, err := net.Dial("tcp", front.Listener.Addr().String())
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			require.NoError(t, conn.SetReadDeadline(time.Now().Add(testGuard)))
			_, err = io.WriteString(conn, "POST /v1/files/file-1 HTTP/1.1\r\nHost: proxy\r\nAuthorization: Bearer "+observedToken+
				"\r\nContent-Length: 1000000\r\n\r\nthe rest never arrives")
			require.NoError(t, err)
			res, err := http.ReadResponse(bufio.NewReader(conn), nil)
			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			assert.Equal(t, http.StatusOK, res.StatusCode)
			_, err = io.ReadAll(res.Body)
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)

			require.Eventually(t, func() bool { return p.Metrics().RequestCount == 1 }, testGuard, time.Millisecond)
			assert.Equal(t, int64(1), p.Metrics().ErrorCount)
			if projectMetrics {
				require.Eventually(t, func() bool { return scrape(t, p)["llm_proxy_requests_running"] == 0 }, testGuard, time.Millisecond)
				assert.Equal(t, map[string]float64{
					`llm_proxy_api_requests_total{model="none",project="p1",route="/v1/files/*",source="provider",status="broken"}`: 1,
				}, added(nil, scrape(t, p), "llm_proxy_api_requests_total"))
			}
		})
	}
}

func TestMetricsMiddleware_NoFirstByteWithoutAnAnswer(t *testing.T) {
	p := newMeteredProxy(t, "http://127.0.0.1:1")
	handler := p.MetricsMiddleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		callInfoFrom(r.Context()).source = sourceProvider
		panic(http.ErrAbortHandler)
	}))
	assert.PanicsWithValue(t, http.ErrAbortHandler, func() {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/files/file-1", nil))
	})
	series := scrape(t, p)
	assert.Len(t, added(nil, series, "llm_proxy_request_duration_seconds_count"), 1)
	assert.Empty(t, added(nil, series, "llm_proxy_time_to_first_byte_seconds_count"))
}

func labelValue(series, label string) string {
	_, rest, _ := strings.Cut(series, label+`="`)
	value, _, _ := strings.Cut(rest, `"`)
	return value
}

func TestHandler_ModelLabelIsLimited(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(metricsUpstream))
	defer upstream.Close()
	p := newMeteredProxy(t, upstream.URL)
	handler := p.Handler()
	send := func(model, upstreamCase string) string {
		before := scrape(t, p)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":%q}`, model)))
		req.Header.Set("Authorization", "Bearer "+observedToken)
		req.Header.Set("X-Case", upstreamCase)
		handler.ServeHTTP(httptest.NewRecorder(), req)
		for series := range added(before, scrape(t, p), "llm_proxy_api_requests_total") {
			return labelValue(series, "model")
		}
		return ""
	}

	assert.Equal(t, "other", send("model-0", "unknown model"), "the provider did not accept the name")
	for i := range 100 {
		name := fmt.Sprintf("model-%d", i)
		require.Equal(t, name, send(name, ""))
	}
	assert.Equal(t, "other", send("model-100", ""))
	assert.Equal(t, "model-0", send("model-0", "refused"), "an accepted name stays")
}

func TestHandler_ProjectMetricsLeaveAnUnstreamedRequestUnchanged(t *testing.T) {
	const body = `{"model":"gpt-4o", "stream":false}`
	var got string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received, _ := io.ReadAll(r.Body)
		got = string(received)
	}))
	defer upstream.Close()
	p := newMeteredProxy(t, upstream.URL)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+observedToken)
	p.Handler().ServeHTTP(httptest.NewRecorder(), req)
	assert.Equal(t, body, got)
}

func TestHandler_ProjectMetricsLeaveTheEventUnchanged(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(metricsUpstream))
	defer upstream.Close()
	p, events := newObservedProxy(t, upstream.URL, true, func(cfg *ProxyConfig) { cfg.ProjectMetrics = true })
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"gpt-embed"}`))
	req.Header.Set("Authorization", "Bearer "+observedToken)
	p.Handler().ServeHTTP(httptest.NewRecorder(), req)
	select {
	case event := <-events:
		assert.Empty(t, event.Model)
	case <-time.After(testGuard):
		t.Fatal("no event")
	}
	assert.Contains(t, scrape(t, p), `llm_proxy_api_requests_total{model="gpt-embed",project="p1",route="/v1/embeddings",source="provider",status="200"}`)
}

func TestHandler_TotalsCountWithoutProjectMetrics(t *testing.T) {
	p := newMeteredProxy(t, "http://127.0.0.1:1", func(cfg *ProxyConfig) { cfg.ProjectMetrics = false })
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
	req.Header.Set("Authorization", "Bearer "+observedToken)
	p.Handler().ServeHTTP(httptest.NewRecorder(), req)
	assert.Equal(t, int64(1), p.Metrics().RequestCount)
	assert.Equal(t, int64(1), p.Metrics().ErrorCount)
	assert.Empty(t, scrape(t, p))
}
