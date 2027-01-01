package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	labelNone  = "none"  // the proxy did not learn the value
	labelOther = "other" // the value is no label of its own

	// maxModelLabels limits the series that clients can create.
	maxModelLabels = 100
)

const (
	sourceProxy    = "proxy"
	sourceProvider = "provider"
	sourceCache    = "cache"
)

const ctxKeyCallInfo contextKey = "call_info"

// callInfo carries the label values of a request from the handler to MetricsMiddleware.
type callInfo struct {
	project, model, route, source string
	clientErr                     func() error // not nil after the client left; a timeout of the proxy does not count
}

// callInfoFrom returns nil when the project metrics and the traces are off.
func callInfoFrom(ctx context.Context) *callInfo {
	info, _ := ctx.Value(ctxKeyCallInfo).(*callInfo)
	return info
}

// requestMetrics holds the metrics that ProxyConfig.ProjectMetrics adds.
type requestMetrics struct {
	requests     *prometheus.CounterVec
	duration     *prometheus.HistogramVec
	firstByte    *prometheus.HistogramVec
	running      prometheus.Gauge
	tokens       *prometheus.CounterVec
	withoutUsage *prometheus.CounterVec
	cost         *prometheus.CounterVec
	withoutPrice *prometheus.CounterVec
	pricesDate   prometheus.GaugeFunc
	prices       modelPrices

	mu     sync.Mutex
	models map[string]struct{} // names that the provider answered with a 2xx status
}

func newRequestMetrics(prices modelPrices) *requestMetrics {
	histogram := func(name, help string) *prometheus.HistogramVec {
		return prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: name, Help: help,
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 60, 120, 300, 600},
		}, []string{"model", "route"})
	}
	return &requestMetrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_proxy_api_requests_total", Help: "Total number of API requests",
		}, []string{"project", "model", "route", "status", "source"}),
		duration:  histogram("llm_proxy_request_duration_seconds", "Time from the request to the last byte of a provider answer"),
		firstByte: histogram("llm_proxy_time_to_first_byte_seconds", "Time from the request to the first body byte of a provider answer"),
		running: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "llm_proxy_requests_running", Help: "Number of API requests in progress",
		}),
		tokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_proxy_tokens_total", Help: "Total number of tokens that the provider reported",
		}, []string{"project", "model", "type"}),
		withoutUsage: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_proxy_responses_without_usage_total", Help: "Total number of successful provider answers without token counts",
		}, []string{"project"}),
		cost: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_proxy_estimated_cost_usd_total", Help: "Estimated cost of the reported tokens in US dollars",
		}, []string{"project", "model"}),
		withoutPrice: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_proxy_responses_without_price_total", Help: "Total number of answers with token counts that have no complete price",
		}, []string{"model"}),
		pricesDate: prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "llm_proxy_model_prices_timestamp_seconds", Help: "Date of the built-in price list as a Unix time",
		}, func() float64 { return float64(prices.Date.Unix()) }),
		prices: prices,
		models: map[string]struct{}{},
	}
}

func (p *TransparentProxy) collectors() []prometheus.Collector {
	if !p.config.ProjectMetrics {
		return nil
	}
	m := p.requestMetrics
	return []prometheus.Collector{m.requests, m.duration, m.firstByte, m.running, m.tokens, m.withoutUsage, m.cost, m.withoutPrice, m.pricesDate}
}

// Describe implements prometheus.Collector.
func (p *TransparentProxy) Describe(ch chan<- *prometheus.Desc) {
	for _, c := range p.collectors() {
		c.Describe(ch)
	}
}

// Collect implements prometheus.Collector. It sends nothing when the project metrics are off.
func (p *TransparentProxy) Collect(ch chan<- prometheus.Metric) {
	for _, c := range p.collectors() {
		c.Collect(ch)
	}
}

// SetTracerProvider turns the spans on. Call it before the proxy serves requests.
// The spans have the value of provider as gen_ai.provider.name.
func (p *TransparentProxy) SetTracerProvider(tp trace.TracerProvider, provider string) {
	p.tracer = tp.Tracer("github.com/mfittko/gway/internal/proxy")
	p.providerName = provider
	if p.requestMetrics == nil {
		p.requestMetrics = newRequestMetrics(modelPrices{}) // for the model label, Collect does not send its values
	}
}

// startRequestSpan continues the trace of the client, or starts a new one.
func (p *TransparentProxy) startRequestSpan(r *http.Request, route string) (context.Context, trace.Span) {
	method := "_OTHER" // a client can invent methods
	if p.isMethodAllowed(r.Method) {
		method = strings.ToUpper(r.Method)
	}
	// The carrier has no tracestate, because the span would keep it.
	parent := propagation.TraceContext{}.Extract(r.Context(), propagation.MapCarrier{"traceparent": r.Header.Get("Traceparent")})
	return p.tracer.Start(parent, method+" "+route, trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
		attribute.String("http.request.method", method), attribute.String("http.route", route)))
}

// finishRequestSpan sets the values that the end of the request shows. The caller ends the span.
func finishRequestSpan(span trace.Span, info *callInfo, rec *metricsRecorder, completed bool) {
	clientGone := info.clientErr() != nil
	if completed || rec.wroteHeader {
		span.SetAttributes(attribute.Int("http.response.status_code", rec.status))
	}
	if info.project != labelNone {
		span.SetAttributes(attribute.String("llm_proxy.project.id", info.project))
	}
	span.SetAttributes(attribute.String("llm_proxy.source", info.source))
	// The proxy itself completes the answer to a client that left before the header of the provider, with any error status.
	// It also completes a cached answer, because the cache path ignores a failed write.
	if clientGone && (!completed || info.source != sourceProvider) {
		span.SetAttributes(attribute.Bool("llm_proxy.client_aborted", true))
	}
	if rec.status >= 500 || !completed && !clientGone {
		span.SetStatus(codes.Error, "")
	}
}

// serveProvider sends r to the provider inside of a span that ends with the last byte of the answer.
func (p *TransparentProxy) serveProvider(w http.ResponseWriter, r *http.Request, info *callInfo) {
	if p.tracer == nil {
		p.proxy.ServeHTTP(w, r)
		return
	}
	// This name stays for a path without a model. The method and the path are allowed here.
	ctx, span := p.tracer.Start(r.Context(), strings.ToUpper(r.Method)+" "+info.route, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("gen_ai.provider.name", p.providerName)))
	defer span.End() // not inside of a function, because End must see the panic of an aborted answer
	completed := false
	defer func() {
		if operation := genAIOperation(r); operation != "" {
			name := operation
			span.SetAttributes(attribute.String("gen_ai.operation.name", operation))
			if model := p.requestMetrics.modelLabel(info.model); model != labelNone {
				name += " " + model
				span.SetAttributes(attribute.String("gen_ai.request.model", model))
			}
			span.SetName(name)
		}
		answered := completed && info.source == sourceProvider
		if !answered && info.clientErr() == nil {
			span.SetStatus(codes.Error, "")
		}
	}()
	p.proxy.ServeHTTP(w, r.WithContext(ctx))
	completed = true
}

// genAIOperation returns the operation name of the OpenTelemetry conventions, or an empty string.
func genAIOperation(r *http.Request) string {
	if !strings.EqualFold(r.Method, http.MethodPost) {
		return ""
	}
	switch r.URL.Path {
	case "/v1/chat/completions", "/v1/responses", "/v1/messages":
		return "chat"
	case "/v1/completions":
		return "text_completion"
	case "/v1/embeddings":
		return "embeddings"
	}
	return ""
}

// setUsageAttributes adds the token counts. As in the OpenTelemetry conventions, the input contains the cached tokens.
func setUsageAttributes(span trace.Span, counts map[string]int64) {
	for name, count := range map[string]int64{
		"gen_ai.usage.input_tokens":             counts["input"] + counts["cached_input"] + counts["cache_write"],
		"gen_ai.usage.output_tokens":            counts["output"],
		"gen_ai.usage.cache_read.input_tokens":  counts["cached_input"],
		"gen_ai.usage.cache_write.input_tokens": counts["cache_write"],
	} {
		if count > 0 {
			span.SetAttributes(attribute.Int64(name, count))
		}
	}
}

// recordProviderAnswer marks the provider as the source of res. For a 2xx answer, it accepts the model as a label
// and counts the tokens. Call it before anything reads the body of res.
func (p *TransparentProxy) recordProviderAnswer(res *http.Response) {
	info := callInfoFrom(res.Request.Context())
	// The proxy supports no protocol switch and answers 502 itself.
	if info == nil || res.StatusCode == http.StatusSwitchingProtocols {
		return
	}
	info.source = sourceProvider
	span := trace.SpanFromContext(res.Request.Context())
	span.SetAttributes(attribute.Int("http.response.status_code", res.StatusCode))
	if res.StatusCode >= 400 {
		span.SetStatus(codes.Error, "")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return
	}
	m := p.requestMetrics
	m.recordUsage(res, info)
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.models) < maxModelLabels && info.model != "" {
		m.models[info.model] = struct{}{}
	}
}

func (m *requestMetrics) modelLabel(name string) string {
	if name == "" {
		return labelNone
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.models[name]; ok {
		return name
	}
	return labelOther
}

// MetricsMiddleware counts each request once in the totals and in the project metrics, and gives it a span.
// It must be the outermost middleware, so that it sees the answers of all others and the context of the server.
func (p *TransparentProxy) MetricsMiddleware() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &metricsRecorder{ResponseWriter: w, status: http.StatusOK}
			clientCtx := r.Context()
			info := &callInfo{project: labelNone, route: labelOther, source: sourceProxy, clientErr: clientCtx.Err}
			ctx := clientCtx
			var span trace.Span // nil when the spans are off
			if p.requestMetrics != nil {
				info.route = p.upstream.route(r.URL) // authenticate replaces it with the route of the project
				p.requestMetrics.running.Inc()
				if p.tracer != nil {
					ctx, span = p.startRequestSpan(r, info.route)
					defer span.End()
				}
				r = r.WithContext(context.WithValue(ctx, ctxKeyCallInfo, info))
				if span != nil && r.Body != nil {
					body := &timeoutBody{ReadCloser: r.Body}
					r.Body = body
					info.clientErr = func() error {
						if body.timedOut.Load() {
							return nil
						}
						return clientCtx.Err()
					}
				}
			}

			completed := false
			defer func() {
				if span != nil {
					finishRequestSpan(span, info, rec, completed)
				}
				status, failed := strconv.Itoa(rec.status), rec.status >= 400
				if !completed { // ReverseProxy panics when an answer ends in the middle
					status, failed = "broken", true
					if clientCtx.Err() != nil {
						status, failed = "canceled", false
					}
				}
				p.recordRequest(info, status, failed, start, rec.firstByteAt)
			}()
			next.ServeHTTP(rec, r)
			completed = true
		})
	}
}

// timeoutBody remembers that the read deadline of the server ended a read of the request body.
// The server then cancels the request context, as it does when the client leaves.
type timeoutBody struct {
	io.ReadCloser
	timedOut atomic.Bool // the transport can read the body in another goroutine
}

func (b *timeoutBody) Read(buf []byte) (int, error) {
	n, err := b.ReadCloser.Read(buf)
	b.note(err)
	return n, err
}

// Close notes the error too, because the body of the server reads its rest on Close.
func (b *timeoutBody) Close() error {
	err := b.ReadCloser.Close()
	b.note(err)
	return err
}

func (b *timeoutBody) note(err error) {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		b.timedOut.Store(true)
	}
}

func (p *TransparentProxy) recordRequest(info *callInfo, status string, failed bool, start, firstByteAt time.Time) {
	duration := time.Since(start)
	p.metrics.mu.Lock()
	p.metrics.RequestCount++
	if failed {
		p.metrics.ErrorCount++
	}
	p.metrics.TotalResponseTime += duration
	p.metrics.mu.Unlock()

	m := p.requestMetrics
	if m == nil {
		return
	}
	model := m.modelLabel(info.model)
	m.requests.WithLabelValues(info.project, model, info.route, status, info.source).Inc()
	if info.source == sourceProvider {
		m.duration.WithLabelValues(model, info.route).Observe(duration.Seconds())
		if !firstByteAt.IsZero() {
			m.firstByte.WithLabelValues(model, info.route).Observe(firstByteAt.Sub(start).Seconds())
		}
	}
	m.running.Dec() // last, so that a scrape without running requests has all their values
}

// metricsRecorder records the final status and the time of the first body byte, or of the header without a body.
type metricsRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	wroteBody   bool
	firstByteAt time.Time
}

// WriteHeader ignores informational answers, because the final header follows them.
func (w *metricsRecorder) WriteHeader(status int) {
	if status >= 200 && !w.wroteHeader {
		w.wroteHeader = true
		w.status = status
		w.firstByteAt = time.Now()
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *metricsRecorder) Write(b []byte) (int, error) {
	if !w.wroteBody && len(b) > 0 {
		w.wroteHeader, w.wroteBody = true, true
		w.firstByteAt = time.Now()
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap gives http.ResponseController access to the writer of the server.
func (w *metricsRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
