package server

import (
	"net/http"
	"runtime"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/sofatutor/llm-proxy/internal/proxy"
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

// handleMetricsPrometheus returns metrics in the Prometheus format that the client asks for.
func (s *Server) handleMetricsPrometheus(w http.ResponseWriter, r *http.Request) {
	errorLog, _ := zap.NewStdLogAt(s.logger, zap.ErrorLevel) // fails only for an unknown level
	promhttp.HandlerFor(s.metricsRegistry, promhttp.HandlerOpts{ErrorLog: errorLog}).ServeHTTP(w, r)
}
