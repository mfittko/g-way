package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/gway/internal/proxy"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"gopkg.in/yaml.v3"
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

func TestMetricsPage_ProjectNames(t *testing.T) {
	const limit = 100 * time.Millisecond
	projects := []proxy.Project{{ID: "1", Name: "same"}, {ID: "2", Name: "same"}, {ID: "3"}, {ID: "4", Name: "a\"\\\n\xff{}ü"}}
	series := `llm_proxy_project_info{name="",project="3"} 1
llm_proxy_project_info{name="a\"\\\n` + "\uFFFD" + `{}ü",project="4"} 1
llm_proxy_project_info{name="same",project="1"} 1
llm_proxy_project_info{name="same",project="2"} 1
`
	core, logs := observer.New(zapcore.DebugLevel)
	s := &Server{logger: zap.New(core), metricsRegistry: prometheus.NewRegistry()}
	type listFunc func(context.Context) ([]proxy.Project, error)
	var list atomic.Pointer[listFunc]
	use := func(f listFunc) { list.Store(&f) }
	s.metricsRegistry.MustRegister(totalsCollector{s}, newProjectCollector(func(ctx context.Context) ([]proxy.Project, error) {
		return (*list.Load())(ctx)
	}, limit, s.logger))
	scrape := func() string {
		t.Helper()
		rr := httptest.NewRecorder()
		s.handleMetricsPrometheus(rr, httptest.NewRequest(http.MethodGet, "/metrics/prometheus", nil))
		require.Equal(t, http.StatusOK, rr.Code)
		assert.Equal(t, 20, strings.Count(rr.Body.String(), "# TYPE ")-strings.Count(rr.Body.String(), "# TYPE llm_proxy_project_info "))
		return rr.Body.String()
	}
	works := func(context.Context) ([]proxy.Project, error) { return projects, nil }

	use(works)
	assert.Contains(t, scrape(), series)
	assert.Zero(t, logs.Len())

	use(func(context.Context) ([]proxy.Project, error) { return projects, errors.New("invented") })
	assert.NotContains(t, scrape(), "project_info")
	require.Equal(t, 1, logs.Len())
	assert.Equal(t, "invented", logs.TakeAll()[0].ContextMap()["error"])

	use(func(ctx context.Context) ([]proxy.Project, error) { <-ctx.Done(); return nil, ctx.Err() })
	assert.NotContains(t, scrape(), "project_info")
	assert.Equal(t, 1, len(logs.TakeAll()))

	// This store ignores its context, so its goroutine stays. Later scrapes must not add another one.
	var calls atomic.Int32
	release := make(chan struct{})
	use(func(context.Context) ([]proxy.Project, error) { calls.Add(1); <-release; return projects, nil })
	for range 3 {
		assert.NotContains(t, scrape(), "project_info")
	}
	assert.EqualValues(t, 1, calls.Load())
	assert.Equal(t, 3, len(logs.TakeAll()))

	use(works)
	close(release)
	assert.Contains(t, scrape(), series)
}

const chartDir = "../../deploy/helm/llm-proxy/"

type dashboardPanel struct {
	Title, Type     string
	FieldConfig     struct{ Defaults struct{ Unit string } }
	Options         struct{ Content string }
	Targets         []struct{ Expr string }
	Transformations []struct {
		ID      string
		Options map[string]any
	}
}

func readDashboard(t *testing.T) (text string, panels []dashboardPanel) {
	t.Helper()
	data, err := os.ReadFile(chartDir + "dashboards/llm-proxy.json")
	require.NoError(t, err)
	var dashboard struct{ Panels []dashboardPanel }
	require.NoError(t, json.Unmarshal(data, &dashboard))
	return string(data), dashboard.Panels
}

func TestDashboardAndRules_UseMetricsOfThePage(t *testing.T) {
	p := newConfiguredProxy(t, map[string]string{
		"ENABLE_METRICS": "true", "METRICS_PATH": "/metrics", "ENABLE_PROJECT_METRICS": "true", "MODEL_PRICES": `{"m":{"input":3}}`,
	})
	for path, model := range map[string]string{"/v1/completions": "m", "/v1/test": "", "/v1/messages": "m"} {
		require.Equal(t, http.StatusOK, p.send(http.MethodPost, path, p.token, `{"model":"`+model+`"}`).Code)
	}
	require.Equal(t, http.StatusOK, p.send(http.MethodPost, "/v1/completions", p.token, `{"model":"no-price"}`).Code)
	onPage := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^llm_proxy_\w+`).FindAllString(p.send(http.MethodGet, "/metrics/prometheus", "", "").Body.String(), -1) {
		onPage[m] = true
	}

	dashboard, panels := readDashboard(t)
	rules, err := os.ReadFile(chartDir + "rules/llm-proxy.yaml")
	require.NoError(t, err)
	metric := regexp.MustCompile(`llm_proxy_\w+`)
	for _, name := range metric.FindAllString(dashboard+string(rules), -1) {
		assert.True(t, onPage[name], "the page has no %s", name)
	}

	// A sum over a rate starts again at 0 with each pod. Only these gauges and runtime values stand alone.
	summed := regexp.MustCompile(`sum(?: by \([a-z, ]+\))? ?\((?:rate|increase)\(llm_proxy_\w+\{[^}]*\}\[(?:\w+|\$__range)\](?: offset -1d)?\)\)`)
	alone := regexp.MustCompile(`^llm_proxy_(uptime_|goroutines|memory_|gc_|requests_running|model_prices_|project_info)`)
	withProject := regexp.MustCompile(`^llm_proxy_(api_requests|tokens|responses_without_usage|estimated_cost|project_info)`)
	selector := regexp.MustCompile(`(llm_proxy_\w+)(\{[^}]*\})?`)
	var rows []string
	for _, panel := range panels {
		if panel.Type == "row" {
			rows = append(rows, panel.Title)
		}
		for _, target := range panel.Targets {
			for _, name := range metric.FindAllString(summed.ReplaceAllString(target.Expr, ""), -1) {
				assert.Regexp(t, alone, name, "%s: %s", panel.Title, target.Expr)
			}
			for _, m := range selector.FindAllStringSubmatch(target.Expr, -1) {
				filters := `{namespace=~"$namespace", job="$job"`
				if withProject.MatchString(m[1]) {
					filters += `, project=~"$project"`
				}
				assert.True(t, strings.HasPrefix(m[2], filters), "%s: %s", panel.Title, target.Expr)
			}
		}
	}
	assert.Equal(t, []string{"Overview", "Usage", "Cost", "Latency", "Errors", "Cache Performance", "Runtime & Resources"}, rows)
}

func TestDashboard_Cost(t *testing.T) {
	data, err := os.ReadFile(chartDir + "rules/llm-proxy_test.yaml")
	require.NoError(t, err)
	var promtool struct {
		Tests []struct {
			Queries []struct{ Expr string } `yaml:"promql_expr_test"`
		}
	}
	require.NoError(t, yaml.Unmarshal(data, &promtool))
	tested := map[string]bool{}
	for _, test := range promtool.Tests {
		for _, query := range test.Queries {
			tested[query.Expr] = true
		}
	}

	_, panels := readDashboard(t)
	byTitle := map[string]dashboardPanel{}
	for _, panel := range panels {
		byTitle[panel.Title] = panel
	}
	values := strings.NewReplacer("$namespace", ".*", "$job", "llm-proxy", "$project", ".*", "$__range", "1h")
	for title, queries := range map[string]int{
		"Usage and Cost by Project":       4,
		"Estimated Cost per Day, Project": 1,
		"Estimated Cost per Day, Model":   1,
		"Answers without a Price":         1,
		"Answers without Usage":           1,
		"Price List":                      2,
	} {
		panel := byTitle[title]
		require.Len(t, panel.Targets, queries, title)
		if title == "Price List" {
			continue
		}
		for _, target := range panel.Targets {
			assert.True(t, tested[values.Replace(target.Expr)], "promtool does not test %s", target.Expr)
		}
	}
	// The unit "short" shows 1351 requests as 1 K.
	assert.Equal(t, "locale", byTitle["Usage and Cost by Project"].FieldConfig.Defaults.Unit)
	var join map[string]any
	for _, transformation := range byTitle["Usage and Cost by Project"].Transformations {
		if transformation.ID == "joinByField" {
			join = transformation.Options
		}
	}
	assert.Equal(t, map[string]any{"byField": "project", "mode": "outer"}, join)
	note := byTitle["About These Numbers"].Options.Content
	for _, text := range []string{"estimate", "invoice", "first scrape", "created-timestamp-zero-ingestion"} {
		assert.Contains(t, note, text)
	}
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
		"llm_proxy_project_info":                   "gauge",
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
