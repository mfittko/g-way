package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
		"llm_proxy_api_requests_total":         "counter",
		"llm_proxy_request_duration_seconds":   "histogram",
		"llm_proxy_time_to_first_byte_seconds": "histogram",
		"llm_proxy_requests_running":           "gauge",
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
