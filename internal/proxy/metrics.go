package proxy

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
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
}

// callInfoFrom returns nil when the project metrics are off.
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

func (m *requestMetrics) collectors() []prometheus.Collector {
	if m == nil {
		return nil
	}
	return []prometheus.Collector{m.requests, m.duration, m.firstByte, m.running, m.tokens, m.withoutUsage, m.cost, m.withoutPrice, m.pricesDate}
}

// Describe implements prometheus.Collector.
func (p *TransparentProxy) Describe(ch chan<- *prometheus.Desc) {
	for _, c := range p.requestMetrics.collectors() {
		c.Describe(ch)
	}
}

// Collect implements prometheus.Collector. It sends nothing when the project metrics are off.
func (p *TransparentProxy) Collect(ch chan<- prometheus.Metric) {
	for _, c := range p.requestMetrics.collectors() {
		c.Collect(ch)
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

// MetricsMiddleware counts each request once in the totals and in the project metrics.
// It must be the outermost middleware, so that it sees the answers of all others and the context of the server.
func (p *TransparentProxy) MetricsMiddleware() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &metricsRecorder{ResponseWriter: w, status: http.StatusOK}
			info := &callInfo{project: labelNone, route: labelOther, source: sourceProxy}
			clientCtx := r.Context()
			if p.requestMetrics != nil {
				if route, ok := p.isEndpointAllowed(r.URL); ok {
					info.route = route
				}
				p.requestMetrics.running.Inc()
				r = r.WithContext(context.WithValue(clientCtx, ctxKeyCallInfo, info))
			}

			completed := false
			defer func() {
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
