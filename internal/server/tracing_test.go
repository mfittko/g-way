package server

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/zap"
)

const (
	clientTraceID = "0af7651916cd43dd8448eb211c80319c"
	tracedRoute   = "/v1/completions"
)

// TestMain keeps the OTEL_ variables of the developer out of all tests, because each server start reads them.
func TestMain(m *testing.M) {
	for _, entry := range os.Environ() {
		if key, _, _ := strings.Cut(entry, "="); strings.HasPrefix(key, "OTEL_") {
			if err := os.Unsetenv(key); err != nil {
				panic(err)
			}
		}
	}
	os.Exit(m.Run())
}

// traceEnv returns the settings of a traced server.
func traceEnv(endpoint string, more map[string]string) map[string]string {
	env := map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": endpoint}
	for key, value := range more {
		env[key] = value
	}
	return env
}

// silentCollector accepts connections, never answers and counts the connections.
func silentCollector(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var accepted atomic.Int32
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	return "http://" + listener.Addr().String(), &accepted
}

func (p *configuredProxy) sendTraceparent(traceparent string) {
	p.t.Helper()
	req := httptest.NewRequest(http.MethodPost, tracedRoute, strings.NewReader(`{"model":"m"}`))
	req.Header.Set("Authorization", "Bearer "+p.token)
	if traceparent != "" {
		req.Header.Set("Traceparent", traceparent)
	}
	rr := httptest.NewRecorder()
	p.handler.ServeHTTP(rr, req)
	require.Equal(p.t, http.StatusOK, rr.Code)
}

func TestTracing_ParentAndSampler(t *testing.T) {
	const sampled, unsampled = "00-" + clientTraceID + "-b7ad6b7169203331-01", "00-" + clientTraceID + "-b7ad6b7169203331-00"
	for _, tt := range []struct {
		name, sampler, ratio, traceparent string
		wantSpans                         bool
		wantNewTrace                      bool
	}{
		{name: "valid parent", sampler: "always_on", traceparent: sampled, wantSpans: true},
		{name: "missing parent", sampler: "always_on", wantSpans: true, wantNewTrace: true},
		{name: "text as parent", sampler: "always_on", traceparent: "invented", wantSpans: true, wantNewTrace: true},
		{name: "parent with a zero trace ID", sampler: "always_on", traceparent: "00-" + strings.Repeat("0", 32) + "-b7ad6b7169203331-01", wantSpans: true, wantNewTrace: true},
		{name: "always_on without the flag", sampler: "always_on", traceparent: unsampled, wantSpans: true},
		{name: "full ratio without the flag", sampler: "traceidratio", ratio: "1", traceparent: unsampled, wantSpans: true},
		{name: "zero ratio with the flag", sampler: "traceidratio", ratio: "0", traceparent: sampled},
		{name: "default sampler with the flag", traceparent: sampled, wantSpans: true},
		{name: "default sampler without the flag", traceparent: unsampled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			collector := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			defer collector.Close()
			p := newConfiguredProxy(t, traceEnv(collector.URL, map[string]string{"OTEL_TRACES_SAMPLER": tt.sampler, "OTEL_TRACES_SAMPLER_ARG": tt.ratio}))
			spans := tracetest.NewSpanRecorder()
			p.srv.tracerProvider.RegisterSpanProcessor(spans)
			p.sendTraceparent(tt.traceparent)
			defer func() { require.NoError(t, p.srv.Shutdown(context.Background())) }()

			if !tt.wantSpans {
				assert.Empty(t, spans.Ended())
				return
			}
			require.Len(t, spans.Ended(), 2)
			for _, span := range spans.Ended() {
				assert.True(t, span.SpanContext().IsSampled())
				if tt.wantNewTrace {
					assert.True(t, span.SpanContext().TraceID().IsValid())
					assert.NotEqual(t, clientTraceID, span.SpanContext().TraceID().String())
				} else {
					assert.Equal(t, clientTraceID, span.SpanContext().TraceID().String())
				}
			}
			assert.Equal(t, !tt.wantNewTrace, spans.Ended()[1].Parent().IsValid())
		})
	}
}

func TestTracing_OffWithoutAnEndpoint(t *testing.T) {
	// The exporter uses this address when nothing sets an endpoint. Another program can own the port.
	defaultAddress, listenErr := net.Listen("tcp", "127.0.0.1:4318")
	if listenErr == nil {
		defer func() { _ = defaultAddress.Close() }()
	}
	logFile := filepath.Join(t.TempDir(), "log")
	p := newConfiguredProxy(t, traceEnv(" ", map[string]string{
		"LOG_FILE": logFile, "LOG_LEVEL": "debug", "OTEL_TRACES_SAMPLER": "always_on", "OTEL_SERVICE_NAME": "s",
	}))
	p.sendTraceparent("00-" + clientTraceID + "-b7ad6b7169203331-01")
	assert.Equal(t, http.StatusUnauthorized, p.send(http.MethodPost, tracedRoute, "wrong", `{}`).Code)
	assert.Nil(t, p.srv.tracerProvider)
	require.NoError(t, p.srv.Shutdown(context.Background()))

	if listenErr == nil {
		require.NoError(t, defaultAddress.(*net.TCPListener).SetDeadline(time.Now().Add(10*time.Millisecond)))
		_, err := defaultAddress.Accept()
		assert.ErrorIs(t, err, os.ErrDeadlineExceeded, "no connection waits")
	}
	log, err := os.ReadFile(logFile)
	require.NoError(t, err)
	assert.Contains(t, string(log), `"request_id"`)
	assert.NotContains(t, string(log), "trace_id")
}

func TestTracing_SilentCollectorDelaysNoRequest(t *testing.T) {
	const (
		clients    = 2     // The proxy keeps 2 idle connections. More clients would use up the local ports.
		requests   = 5_000 // for each client
		flushLimit = 200 * time.Millisecond
	)
	collector, accepted := silentCollector(t)
	p := newConfiguredProxy(t, traceEnv(collector, map[string]string{"LOG_LEVEL": "error"}))
	p.srv.traceFlushLimit = flushLimit

	var failed, slow atomic.Int32
	var running sync.WaitGroup
	for range clients {
		running.Go(func() {
			for range requests {
				start := time.Now()
				if p.send(http.MethodPost, tracedRoute, p.token, `{"model":"m"}`).Code != http.StatusOK {
					failed.Add(1)
				}
				if time.Since(start) > 5*time.Second { // the export waits 10 seconds for the collector
					slow.Add(1)
				}
			}
		})
	}
	running.Wait()
	assert.Zero(t, failed.Load())
	assert.Zero(t, slow.Load())
	assert.EqualValues(t, clients*requests, p.upstream.Load())
	assert.Positive(t, accepted.Load(), "the export runs")

	start := time.Now()
	require.NoError(t, p.srv.Shutdown(context.Background()))
	assert.GreaterOrEqual(t, time.Since(start), flushLimit)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestTracing_FlushAfterAFailedHTTPShutdown(t *testing.T) {
	t.Run("silent collector", func(t *testing.T) {
		collector, _ := silentCollector(t)
		for key, value := range traceEnv(collector, nil) {
			t.Setenv(key, value)
		}
		p, stop := proxyWithARunningStream(t)
		defer stop()
		p.srv.traceFlushLimit = 200 * time.Millisecond
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		require.ErrorIs(t, p.srv.Shutdown(ctx), context.DeadlineExceeded)
		assert.GreaterOrEqual(t, time.Since(start), 200*time.Millisecond)
		assert.Less(t, time.Since(start), 5*time.Second)
	})
	t.Run("collector that answers", func(t *testing.T) {
		var exports atomic.Int32
		collector := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { exports.Add(1) }))
		defer collector.Close()
		for key, value := range traceEnv(collector.URL, nil) {
			t.Setenv(key, value)
		}
		p, stop := proxyWithARunningStream(t)
		defer stop()
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		require.ErrorIs(t, p.srv.Shutdown(ctx), context.DeadlineExceeded)
		assert.EqualValues(t, 1, exports.Load(), "the finished request arrives")
	})
}

// proxyWithARunningStream returns a proxy with one finished request and one stream that runs until stop.
func proxyWithARunningStream(t *testing.T) (p *timeoutProxy, stop func()) {
	t.Helper()
	release := make(chan struct{})
	p = newTimeoutProxy(t, notReached, notReached, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			return
		}
		sendEvent(w, "first")
		<-release
	})
	_, err := io.Copy(io.Discard, p.open(http.MethodGet, "").Body)
	require.NoError(t, err)
	_, err = io.ReadFull(p.open(http.MethodPost, `{"stream":true}`).Body, make([]byte, 5))
	require.NoError(t, err)
	return p, func() { close(release) }
}

func TestTracing_SpansArriveAtTheCollector(t *testing.T) {
	host, err := os.Hostname()
	require.NoError(t, err)
	for _, tt := range []struct {
		name       string
		attributes string
		provider   string // value of DEFAULT_API_PROVIDER
		want       map[string]string
	}{
		{name: "defaults", provider: "local", want: map[string]string{"service.instance.id": host, "service.name": "llm-proxy"}},
		{name: "own values", provider: "missing", attributes: "service.instance.id=own,service.name=mine,team=a",
			want: map[string]string{"service.instance.id": "own", "service.name": "mine", "team": "a"}},
		{name: "partly invalid values", attributes: "service.instance.id=own,invalid",
			want: map[string]string{"service.instance.id": "own", "service.name": "llm-proxy"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			type received struct {
				path, authorization string
				body                []byte
			}
			exports := make(chan received, 10)
			collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				exports <- received{r.URL.Path, r.Header.Get("Authorization"), body}
			}))
			defer collector.Close()
			p := newConfiguredProxy(t, traceEnv(collector.URL, map[string]string{
				"OTEL_EXPORTER_OTLP_HEADERS": "authorization=Basic%20invented", "OTEL_RESOURCE_ATTRIBUTES": tt.attributes,
				"DEFAULT_API_PROVIDER":        tt.provider,
				"OTEL_EXPORTER_OTLP_PROTOCOL": "http/json", // the test then needs no protobuf package
			}))
			p.sendTraceparent("")
			require.NoError(t, p.srv.Shutdown(context.Background()))

			require.Len(t, exports, 1)
			got := <-exports
			assert.Equal(t, "/v1/traces", got.path)
			assert.Equal(t, "Basic invented", got.authorization)
			type attributes []struct {
				Key   string
				Value struct{ StringValue string }
			}
			var export struct {
				ResourceSpans []struct {
					Resource   struct{ Attributes attributes }
					ScopeSpans []struct {
						Spans []struct {
							Name       string
							Attributes attributes
						}
					}
				}
			}
			require.NoError(t, json.Unmarshal(got.body, &export))
			require.Len(t, export.ResourceSpans, 1)
			resource := map[string]string{}
			for _, a := range export.ResourceSpans[0].Resource.Attributes {
				resource[a.Key] = a.Value.StringValue
			}
			assert.Subset(t, resource, tt.want)
			require.Len(t, export.ResourceSpans[0].ScopeSpans, 1)
			spans := export.ResourceSpans[0].ScopeSpans[0].Spans
			require.Len(t, spans, 2)
			assert.Equal(t, "text_completion m", spans[0].Name)
			assert.Equal(t, "POST "+tracedRoute, spans[1].Name)
			provider := map[string]string{}
			for _, a := range spans[0].Attributes {
				provider[a.Key] = a.Value.StringValue
			}
			assert.Equal(t, "local", provider["gen_ai.provider.name"], "the name in the provider configuration")
		})
	}
}

func TestTracing_FailedExportIsLoggedWithoutTheHeaders(t *testing.T) {
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "invented reason", http.StatusBadRequest)
	}))
	defer collector.Close()
	logFile := filepath.Join(t.TempDir(), "log")
	p := newConfiguredProxy(t, traceEnv("", map[string]string{
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": collector.URL + "/own/path", // this variable alone is enough
		"OTEL_EXPORTER_OTLP_HEADERS":         "x-api-key=invented-secret", "LOG_FILE": logFile,
	}))
	p.sendTraceparent("")
	require.NoError(t, p.srv.Shutdown(context.Background()))
	log, err := os.ReadFile(logFile)
	require.NoError(t, err)
	assert.Contains(t, string(log), "invented reason")
	assert.Contains(t, string(log), "/own/path")
	assert.NotContains(t, string(log), "invented-secret")
	assert.NotContains(t, strings.ToLower(string(log)), "x-api-key")
}

func TestTracing_InvalidExporterSettingsGiveNoProvider(t *testing.T) {
	// The exporter refuses a certificate for an endpoint without TLS.
	certificate := httptest.NewTLSServer(nil)
	defer certificate.Close()
	file := filepath.Join(t.TempDir(), "ca.pem")
	block := &pem.Block{Type: "CERTIFICATE", Bytes: certificate.Certificate().Raw}
	require.NoError(t, os.WriteFile(file, pem.EncodeToMemory(block), 0o600))
	for key, value := range traceEnv("http://127.0.0.1:1", map[string]string{"OTEL_EXPORTER_OTLP_CERTIFICATE": file}) {
		t.Setenv(key, value)
	}
	provider, err := newTracerProvider(context.Background(), zap.NewNop())
	assert.Nil(t, provider)
	assert.ErrorContains(t, err, "failed to create the trace exporter")
}

func TestTracing_EndpointMustBeAnHTTPURLWithAHost(t *testing.T) {
	for _, key := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"} {
		for endpoint, valid := range map[string]bool{
			"http://collector:4318":  true,
			"https://collector:4318": true,
			"10.0.0.5:4318":          false,
			"collector:4318":         false,
			"//collector:4318":       false,
			"grpc://collector:4317":  false,
			"http://:4318":           false,
		} {
			t.Run(key+" "+endpoint, func(t *testing.T) {
				// The other variable is valid, so that each one has its own check.
				for name, value := range traceEnv("http://127.0.0.1:1", map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://127.0.0.1:1", key: endpoint}) {
					t.Setenv(name, value)
				}
				provider, err := newTracerProvider(context.Background(), zap.NewNop())
				if valid {
					require.NoError(t, err)
					require.NotNil(t, provider)
					require.NoError(t, provider.Shutdown(context.Background()))
					return
				}
				assert.Nil(t, provider)
				require.ErrorContains(t, err, key+" ")
				assert.NotContains(t, err.Error(), endpoint)
			})
		}
	}
}

func TestTracing_ProxyServesRequestsWithAMalformedEndpoint(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "log")
	p := newConfiguredProxy(t, traceEnv("collector:4317", map[string]string{"LOG_FILE": logFile}))
	assert.Nil(t, p.srv.tracerProvider)
	p.sendTraceparent("")
	require.NoError(t, p.srv.Shutdown(context.Background()))
	log, err := os.ReadFile(logFile)
	require.NoError(t, err)
	assert.Contains(t, string(log), `"level":"error"`)
	assert.Contains(t, string(log), "OTEL_EXPORTER_OTLP_ENDPOINT")
	assert.NotContains(t, string(log), "collector:4317")
}
