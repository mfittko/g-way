package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestMetricsPage_LogsErrorsAtErrorLevel(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	s := &Server{logger: zap.New(core), metricsRegistry: prometheus.NewRegistry()}
	s.metricsRegistry.MustRegister(prometheus.CollectorFunc(func(ch chan<- prometheus.Metric) {
		ch <- prometheus.NewInvalidMetric(prometheus.NewDesc("bad", "", nil, nil), errors.New("invented"))
	}))
	rr := httptest.NewRecorder()
	s.handleMetricsPrometheus(rr, httptest.NewRequest(http.MethodGet, "/metrics/prometheus", nil))
	require.Equal(t, http.StatusInternalServerError, rr.Code)
	require.Equal(t, 1, logs.Len())
	assert.Equal(t, zapcore.ErrorLevel, logs.All()[0].Level)
}

func TestMetricsPage_ShowsCostAndDateOfThePrices(t *testing.T) {
	p := newConfiguredProxy(t, map[string]string{
		"ENABLE_METRICS": "true", "METRICS_PATH": "/metrics", "ENABLE_PROJECT_METRICS": "true", "MODEL_PRICES": `{"m":{"input":3}}`,
	})
	require.Equal(t, http.StatusOK, p.send(http.MethodPost, "/v1/completions", p.token, `{"model":"m"}`).Code)

	data, err := os.ReadFile("../proxy/model_prices.json")
	require.NoError(t, err)
	var list struct{ Date time.Time }
	require.NoError(t, json.Unmarshal(data, &list))
	page := p.send(http.MethodGet, "/metrics/prometheus", "", "").Body.String()
	assert.Contains(t, page, fmt.Sprintf("\nllm_proxy_model_prices_timestamp_seconds %v\n", float64(list.Date.Unix())))
	assert.Contains(t, page, fmt.Sprintf("\nllm_proxy_estimated_cost_usd_total{model=\"m\",project=%q} 3\n", p.project))
}

func TestMetricsPages(t *testing.T) {
	existing := map[string]string{
		"llm_proxy_uptime_seconds":             "gauge",
		"llm_proxy_requests_total":             "counter",
		"llm_proxy_errors_total":               "counter",
		"llm_proxy_cache_hits_total":           "counter",
		"llm_proxy_cache_misses_total":         "counter",
		"llm_proxy_cache_bypass_total":         "counter",
		"llm_proxy_cache_stores_total":         "counter",
		"llm_proxy_goroutines":                 "gauge",
		"llm_proxy_memory_heap_alloc_bytes":    "gauge",
		"llm_proxy_memory_heap_sys_bytes":      "gauge",
		"llm_proxy_memory_heap_idle_bytes":     "gauge",
		"llm_proxy_memory_heap_inuse_bytes":    "gauge",
		"llm_proxy_memory_heap_released_bytes": "gauge",
		"llm_proxy_memory_total_alloc_bytes":   "counter",
		"llm_proxy_memory_sys_bytes":           "gauge",
		"llm_proxy_memory_mallocs_total":       "counter",
		"llm_proxy_memory_frees_total":         "counter",
		"llm_proxy_gc_runs_total":              "counter",
		"llm_proxy_gc_pause_total_seconds":     "counter",
		"llm_proxy_gc_next_bytes":              "gauge",
	}
	added := map[string]string{
		"llm_proxy_api_requests_total":             "counter",
		"llm_proxy_request_duration_seconds":       "histogram",
		"llm_proxy_time_to_first_byte_seconds":     "histogram",
		"llm_proxy_requests_running":               "gauge",
		"llm_proxy_model_prices_timestamp_seconds": "gauge",
	}
	for _, tt := range []struct {
		name, value string
		added       bool
	}{
		{"default", "", false},
		{"off", "false", false},
		{"on", "true", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newConfiguredProxy(t, map[string]string{
				"ENABLE_METRICS": "true", "METRICS_PATH": "/metrics", "ENABLE_PROJECT_METRICS": tt.value,
			})
			require.Equal(t, http.StatusOK, p.call(`{}`).Code)
			require.Equal(t, http.StatusUnauthorized, p.send(http.MethodPost, "/v1/test", "wrong", `{}`).Code)

			want := map[string]string{}
			for name, kind := range existing {
				want[name] = kind
			}
			if tt.added {
				for name, kind := range added {
					want[name] = kind
				}
			}
			page := p.send(http.MethodGet, "/metrics/prometheus", "", "").Body.String()
			got := map[string]string{}
			for line := range strings.Lines(page) {
				if fields := strings.Fields(line); fields[0] == "#" && fields[1] == "TYPE" {
					got[fields[2]] = fields[3]
				} else if fields[0] != "#" && existing[fields[0]] == "" {
					name, _, _ := strings.Cut(fields[0], "{")
					assert.Empty(t, existing[name], "an existing metric got a label: %s", line)
				}
			}
			assert.Equal(t, want, got)
			assert.Contains(t, page, "\nllm_proxy_requests_total 2\n")
			assert.Contains(t, page, "\nllm_proxy_errors_total 1\n")
			assert.Equal(t, tt.added, strings.Contains(page, p.project))
			assert.Equal(t, tt.added, strings.Contains(page, "model="))

			json := p.send(http.MethodGet, "/metrics", "", "").Body.String()
			assert.Contains(t, json, `"request_count":2,"error_count":1,`)
			assert.NotContains(t, json, p.project)
		})
	}
}
