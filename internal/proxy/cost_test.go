package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandler_EstimatesTheCost(t *testing.T) {
	const (
		allTypes = `{"prompt_tokens":100,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":60,"cache_write_tokens":10}}`
		simple   = `{"prompt_tokens":100,"completion_tokens":20}`
	)
	overrides := map[string]map[string]float64{
		"invented":            {"input": 2, "cached_input": 0.5, "cache_write": 3, "output": 10},
		"invented-2026-12-01": {"input": 4, "output": 20},
		"input-only":          {"input": 2},
		"gpt-4.1":             {"input": 1000, "output": 0},
	}
	for _, tt := range []struct {
		name, model, usage string
		status             int  // default 200
		full               bool // no label is free for a new model
		want               float64
		unpriced           bool // the answer counts as an answer without a price
	}{
		{name: "all types", model: "invented", usage: allTypes, want: 30*2 + 60*0.5 + 10*3 + 20*10},
		{name: "date without its own price", model: "invented-2026-12-02", usage: allTypes, want: 320},
		{name: "date with its own price", model: "invented-2026-12-01", usage: simple, want: 100*4 + 20*20},
		{name: "model with the label other", model: "invented", usage: allTypes, full: true, want: 320},
		{name: "built-in price", model: "gpt-4o", usage: simple, want: 100*2.5 + 20*10},
		{name: "override of a built-in price", model: "gpt-4.1", usage: simple, want: 100 * 1000},

		{name: "date with its own price but not for each type", model: "invented-2026-12-01", usage: allTypes, unpriced: true},
		{name: "override replaces the whole entry", model: "gpt-4.1", usage: allTypes, unpriced: true},
		{name: "type without a price", model: "input-only", usage: simple, unpriced: true},
		{name: "model without a price", model: "unknown", usage: simple, unpriced: true},
		{name: "longer name", model: "invented-mini", usage: simple, unpriced: true},
		{name: "text after the date", model: "invented-2026-12-02-mini", usage: simple, unpriced: true},
		{name: "date without hyphens", model: "invented-20261202", usage: simple, unpriced: true},
		{name: "no model", usage: simple, unpriced: true},

		{name: "no usage", model: "unknown", usage: "null"},
		{name: "error status", model: "unknown", usage: simple, status: http.StatusTooManyRequests},
	} {
		t.Run(tt.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tt.status != 0 {
					w.WriteHeader(tt.status)
				}
				_, _ = io.WriteString(w, `{"usage":`+tt.usage+`}`)
			}))
			defer upstream.Close()
			p := newMeteredProxy(t, upstream.URL, func(cfg *ProxyConfig) { cfg.ModelPrices = overrides })
			label := tt.model
			if tt.model == "" {
				label = labelNone
			}
			if tt.full {
				label = labelOther
				for i := range maxModelLabels {
					p.requestMetrics.models[strconv.Itoa(i)] = struct{}{}
				}
			}
			body := `{}`
			if tt.model != "" {
				body = fmt.Sprintf(`{"model":%q}`, tt.model)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+observedToken)
			p.Handler().ServeHTTP(httptest.NewRecorder(), req)

			series := scrape(t, p)
			cost := map[string]float64{}
			if tt.want != 0 {
				cost[fmt.Sprintf(`llm_proxy_estimated_cost_usd_total{model=%q,project="p1"}`, label)] = tt.want / 1e6
			}
			assert.InDeltaMapValues(t, cost, added(nil, series, "llm_proxy_estimated_cost_usd_total"), 1e-12)
			unpriced := map[string]float64{}
			if tt.unpriced {
				unpriced[fmt.Sprintf(`llm_proxy_responses_without_price_total{model=%q}`, label)] = 1
			}
			assert.Equal(t, unpriced, added(nil, series, "llm_proxy_responses_without_price_total"))
		})
	}
}

func TestModelPrices_CoverTheDefaultAllowlist(t *testing.T) {
	data, err := os.ReadFile("model_prices.json")
	require.NoError(t, err)
	var list struct {
		Source, Commit, License string
		Date                    time.Time
		Models                  map[string]map[string]float64
	}
	require.NoError(t, json.Unmarshal(data, &list))
	assert.Equal(t, "https://github.com/BerriAI/litellm/blob/"+list.Commit+"/model_prices_and_context_window.json", list.Source)
	assert.Regexp(t, "^[0-9a-f]{40}$", list.Commit)
	assert.False(t, list.Date.IsZero())
	assert.Contains(t, list.License, "Copyright (c) 2023 Berri AI")
	assert.Contains(t, list.License, "Permission is hereby granted, free of charge")

	cfg, err := LoadAPIConfigFromFile("../../config/api_providers.yaml")
	require.NoError(t, err)
	checked := 0
	for _, api := range cfg.APIs {
		for _, model := range api.ParamWhitelist["model"] {
			if strings.Contains(model, "*") {
				continue
			}
			checked++
			assert.Contains(t, list.Models[model], "input", model)
			assert.Contains(t, list.Models[model], "output", model)
		}
	}
	assert.NotZero(t, checked)
}

func TestUpdateModelPricesScript(t *testing.T) {
	const (
		commit = "0123456789abcdef0123456789abcdef01234567"
		target = "internal/proxy/model_prices.json"
		// The stub refuses a call without the user agent and an address that it does not know.
		curl = `#!/bin/sh
case "$*" in *"-A update-model-prices "*) ;; *) exit 2 ;; esac
for url; do :; done
case "$url" in
"https://api.github.com/repos/BerriAI/litellm/commits?path=model_prices_and_context_window.json&per_page=1") exec cat commits.json ;;
https://raw.githubusercontent.com/BerriAI/litellm/` + commit + `/*) exec cat "${url##*/}" ;;
esac
exit 22
`
		prices = `{
	"sample_spec": {"litellm_provider": "one of the providers", "mode": "one of chat", "input_cost_per_token": 0},
	"model-b": {"litellm_provider": "openai", "mode": "embedding", "input_cost_per_token": 2e-08, "output_cost_per_token": 0.0},
	"model-a": {"litellm_provider": "anthropic", "mode": "chat", "input_cost_per_token": 1.1e-06, "output_cost_per_token": 4.4e-06,
		"cache_read_input_token_cost": 2.75e-07, "cache_creation_input_token_cost": 0.000015625, "input_cost_per_token_flex": 1},
	"ft:model-a": {"litellm_provider": "openai", "mode": "chat", "input_cost_per_token": 1},
	"azure/model-a": {"litellm_provider": "azure", "mode": "chat", "input_cost_per_token": 1},
	"image": {"litellm_provider": "openai", "mode": "image_generation", "input_cost_per_token": 1},
	"container": {"litellm_provider": "openai", "mode": "chat"}
}`
		want = `{
  "source": "https://github.com/BerriAI/litellm/blob/` + commit + `/model_prices_and_context_window.json",
  "commit": "` + commit + `",
  "date": "2026-12-01T10:00:00Z",
  "license": "MIT \"License\"\n",
  "models": {
    "model-a": {"input":1.1,"cached_input":0.275,"cache_write":15.625,"output":4.4},
    "model-b": {"input":0.02,"output":0}
  }
}
`
	)
	script, err := os.ReadFile("../../scripts/update-model-prices.sh")
	require.NoError(t, err)
	for _, tt := range []struct {
		name, file, content string // replaces a file
		missing             bool   // removes the file instead
		wantError           string // empty: accepted
	}{
		{name: "accepted"},
		{name: "commit not found", file: "commits.json", content: `[]`, wantError: "ERROR"},
		{name: "commits not downloaded", file: "commits.json", missing: true, wantError: "commits.json"},
		{name: "prices not downloaded", file: "model_prices_and_context_window.json", missing: true, wantError: "model_prices_and_context_window.json"},
		{name: "license not downloaded", file: "LICENSE", missing: true, wantError: "LICENSE"},
		{name: "prices empty", file: "model_prices_and_context_window.json", content: "", wantError: "ERROR"},
		{name: "license empty", file: "LICENSE", content: "", wantError: "the license is empty"},
		{name: "prices cut off", file: "model_prices_and_context_window.json", content: prices[:200], wantError: "ERROR"},
		{name: "required model missing", file: "model_prices_and_context_window.json", content: strings.Replace(prices, `"model-b"`, `"model-c"`, 1), wantError: "no price for model-b"},
		{name: "required model without a price", file: "model_prices_and_context_window.json", content: strings.Replace(prices, `"input_cost_per_token": 2e-08, `, "", 1), wantError: "no price for model-b"},
		{name: "negative price", file: "model_prices_and_context_window.json", content: strings.Replace(prices, "4.4e-06", "-4.4e-06", 1), wantError: "invalid price for model-a"},
		{name: "price that is no number", file: "model_prices_and_context_window.json", content: strings.Replace(prices, "2.75e-07", `"2.75e-07"`, 1), wantError: "invalid price for model-a"},
		{name: "allowlist without models", file: "config/api_providers.yaml", content: "apis: {}\n", wantError: "ERROR"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, content string, mode os.FileMode) {
				path := filepath.Join(dir, name)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, []byte(content), mode))
			}
			write("scripts/update-model-prices.sh", string(script), 0o755)
			write("bin/curl", curl, 0o755)
			write("config/api_providers.yaml", "    param_whitelist:\n      model:\n        # comment\n        - model-a\n        - model-a-*\n\n"+
				"        - model-b # comment\n    allowed_origins:\n      - https://example.com\n", 0o644)
			write("commits.json", `[{"sha":"`+commit+`","commit":{"committer":{"date":"2026-12-01T10:00:00Z"}}}]`, 0o644)
			write("model_prices_and_context_window.json", prices, 0o644)
			write("LICENSE", "MIT \"License\"\n", 0o644)
			write(target, "old", 0o644)
			if tt.file != "" {
				require.NoError(t, os.Remove(filepath.Join(dir, tt.file)))
				if !tt.missing {
					write(tt.file, tt.content, 0o644)
				}
			}
			for range 2 {
				cmd := exec.Command(filepath.Join(dir, "scripts/update-model-prices.sh"))
				cmd.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
				output, err := cmd.CombinedOutput()
				got, readErr := os.ReadFile(filepath.Join(dir, target))
				require.NoError(t, readErr)
				if tt.wantError == "" {
					require.NoError(t, err, string(output))
					assert.Equal(t, want, string(got))
					continue
				}
				require.Error(t, err)
				assert.Contains(t, string(output), tt.wantError)
				assert.Contains(t, string(output), "Run the script again, or keep the old file.")
				assert.Equal(t, "old", string(got))
			}
			files, err := os.ReadDir(filepath.Join(dir, filepath.Dir(target)))
			require.NoError(t, err)
			assert.Len(t, files, 1, "no temporary file stays")
		})
	}
}
