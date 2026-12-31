package server

import (
	"context"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/mfittko/gway/internal/proxy"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.uber.org/zap"
)

// totalsCollector exports the metrics without labels. Their values come from ProxyMetrics and the Go runtime.
type totalsCollector struct{ s *Server }

// Describe implements prometheus.Collector.
func (c totalsCollector) Describe(ch chan<- *prometheus.Desc) {
	prometheus.DescribeByCollect(c, ch)
}

// Collect implements prometheus.Collector. The proxy values are 0 until the proxy exists.
func (c totalsCollector) Collect(ch chan<- prometheus.Metric) {
	var pm proxy.ProxyMetrics
	if c.s.proxy != nil {
		pm = c.s.proxy.Metrics()
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	send := func(kind prometheus.ValueType, name, help string, value float64) {
		ch <- prometheus.MustNewConstMetric(prometheus.NewDesc(name, help, nil, nil), kind, value)
	}
	const counter, gauge = prometheus.CounterValue, prometheus.GaugeValue
	send(gauge, "llm_proxy_uptime_seconds", "Time since the server started", time.Since(c.s.metrics.StartTime).Seconds())
	send(counter, "llm_proxy_requests_total", "Total number of proxy requests", float64(pm.RequestCount))
	send(counter, "llm_proxy_errors_total", "Total number of proxy errors", float64(pm.ErrorCount))
	send(counter, "llm_proxy_cache_hits_total", "Total number of cache hits", float64(pm.CacheHits))
	send(counter, "llm_proxy_cache_misses_total", "Total number of cache misses", float64(pm.CacheMisses))
	send(counter, "llm_proxy_cache_bypass_total", "Total number of cache bypasses", float64(pm.CacheBypass))
	send(counter, "llm_proxy_cache_stores_total", "Total number of cache stores", float64(pm.CacheStores))
	send(gauge, "llm_proxy_goroutines", "Number of goroutines currently running", float64(runtime.NumGoroutine()))
	send(gauge, "llm_proxy_memory_heap_alloc_bytes", "Number of heap bytes allocated and currently in use", float64(mem.Alloc))
	send(gauge, "llm_proxy_memory_heap_sys_bytes", "Number of heap bytes obtained from the OS", float64(mem.HeapSys))
	send(gauge, "llm_proxy_memory_heap_idle_bytes", "Number of heap bytes waiting to be used", float64(mem.HeapIdle))
	send(gauge, "llm_proxy_memory_heap_inuse_bytes", "Number of heap bytes that are in use", float64(mem.HeapInuse))
	send(gauge, "llm_proxy_memory_heap_released_bytes", "Number of heap bytes released to the OS", float64(mem.HeapReleased))
	send(counter, "llm_proxy_memory_total_alloc_bytes", "Total number of bytes allocated (cumulative)", float64(mem.TotalAlloc))
	send(gauge, "llm_proxy_memory_sys_bytes", "Total number of bytes obtained from the OS", float64(mem.Sys))
	send(counter, "llm_proxy_memory_mallocs_total", "Total number of malloc operations", float64(mem.Mallocs))
	send(counter, "llm_proxy_memory_frees_total", "Total number of free operations", float64(mem.Frees))
	send(counter, "llm_proxy_gc_runs_total", "Total number of GC runs", float64(mem.NumGC))
	send(counter, "llm_proxy_gc_pause_total_seconds", "Total GC pause time in seconds", float64(mem.PauseTotalNs)/1e9)
	send(gauge, "llm_proxy_gc_next_bytes", "Target heap size for next GC cycle", float64(mem.NextGC))
}

// projectInfoLimit is the time that one scrape waits for the project names.
const projectInfoLimit = 2 * time.Second

var projectInfoDesc = prometheus.NewDesc("llm_proxy_project_info", "Name of each project, always 1", []string{"project", "name"}, nil)

// projectCollector exports the project names. It reads them at each scrape.
type projectCollector struct {
	list   func(context.Context) ([]proxy.Project, error)
	limit  time.Duration
	logger *zap.Logger
	slot   chan struct{} // holds one value during a query, so that a store that ignores its context blocks one goroutine at most
}

func newProjectCollector(list func(context.Context) ([]proxy.Project, error), limit time.Duration, logger *zap.Logger) *projectCollector {
	return &projectCollector{list: list, limit: limit, logger: logger, slot: make(chan struct{}, 1)}
}

// Describe implements prometheus.Collector.
func (c *projectCollector) Describe(ch chan<- *prometheus.Desc) { ch <- projectInfoDesc }

// Collect implements prometheus.Collector. After an error it logs and sends nothing, so that the rest of the page works.
func (c *projectCollector) Collect(ch chan<- prometheus.Metric) {
	projects, err := c.projects()
	if err != nil {
		c.logger.Error("Failed to read the project names for the metrics", zap.Error(err))
		return
	}
	for _, p := range projects {
		// A label value that is not valid UTF-8 would fail the whole page.
		ch <- prometheus.MustNewConstMetric(projectInfoDesc, prometheus.GaugeValue, 1, p.ID, strings.ToValidUTF8(p.Name, "\uFFFD"))
	}
}

func (c *projectCollector) projects() ([]proxy.Project, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.limit)
	defer cancel()
	select {
	case c.slot <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("an earlier query still runs: %w", ctx.Err())
	}
	type result struct {
		projects []proxy.Project
		err      error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-c.slot }()
		projects, err := c.list(ctx)
		done <- result{projects, err}
	}()
	select {
	case r := <-done:
		return r.projects, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// handleMetricsPrometheus returns metrics in the Prometheus format that the client asks for.
func (s *Server) handleMetricsPrometheus(w http.ResponseWriter, r *http.Request) {
	errorLog, _ := zap.NewStdLogAt(s.logger, zap.ErrorLevel) // fails only for an unknown level
	promhttp.HandlerFor(s.metricsRegistry, promhttp.HandlerOpts{ErrorLog: errorLog}).ServeHTTP(w, r)
}
