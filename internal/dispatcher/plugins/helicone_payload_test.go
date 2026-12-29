package plugins

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sofatutor/llm-proxy/internal/dispatcher"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHeliconePayloadFromEvent_JSONAndNonJSON(t *testing.T) {
	now := time.Now()
	// JSON output
	evtJSON := dispatcher.EventPayload{
		RunID:     "run-json",
		Timestamp: now,
		Input:     json.RawMessage(`{"model":"gpt"}`),
		Output:    json.RawMessage(`{"reply":"ok"}`),
		Metadata:  map[string]any{"status": 201, "path": "/v1/chat"},
		Extra:     map[string]any{"team": "a"},
		UserProps: map[string]any{"plan": "pro"},
		Tags:      []string{"t1"},
	}
	payload, err := heliconePayloadFromEvent(evtJSON)
	if err != nil {
		t.Fatalf("heliconePayloadFromEvent error: %v", err)
	}
	pr, ok := payload["providerResponse"].(map[string]interface{})
	if !ok {
		t.Fatalf("providerResponse missing")
	}
	if pr["status"].(int) != 201 {
		t.Fatalf("status mismatch: %v", pr["status"])
	}
	if _, ok := pr["json"]; !ok {
		t.Fatalf("expected json in providerResponse for JSON output")
	}

	// Non-JSON output with base64
	evtBin := dispatcher.EventPayload{
		RunID:        "run-bin",
		Timestamp:    now,
		Input:        json.RawMessage(`{"q":"x"}`),
		Output:       []byte("not json"),
		OutputBase64: "bm90IGpzb24=",
		Metadata:     map[string]any{"status": 200},
	}
	payload2, err := heliconePayloadFromEvent(evtBin)
	if err != nil {
		t.Fatalf("heliconePayloadFromEvent error: %v", err)
	}
	pr2 := payload2["providerResponse"].(map[string]interface{})
	if _, hasJSON := pr2["json"]; !hasJSON {
		t.Fatalf("expected json object for non-JSON output")
	}
	if _, ok := pr2["json"].(map[string]interface{}); !ok {
		t.Fatalf("expected json to be an object for non-JSON output")
	}
	if pr2["base64"].(string) != "bm90IGpzb24=" {
		t.Fatalf("expected base64 field present")
	}
	if note, ok := pr2["note"].(string); !ok || note == "" {
		t.Fatalf("expected note for non-JSON output")
	}
}

func TestHeliconePayloadFromEvent_Usage(t *testing.T) {
	providerUsage := `{"prompt_tokens":11,"completion_tokens":2,"total_tokens":13,"prompt_tokens_details":{"cached_tokens":8}}`
	uncachedUsage := `{"prompt_tokens":11,"completion_tokens":2,"total_tokens":13}`
	tests := []struct {
		name   string
		output string
		tokens *dispatcher.TokensUsage
		want   string
	}{
		{"keeps the provider usage object", `{"usage":` + providerUsage + `}`, &dispatcher.TokensUsage{Prompt: 11, Completion: 2, Cached: 8}, providerUsage},
		{"injects cached tokens", `{"id":"x"}`, &dispatcher.TokensUsage{Prompt: 11, Completion: 2, Cached: 8}, providerUsage},
		{"injects no details without cached tokens", `{"id":"x"}`, &dispatcher.TokensUsage{Prompt: 11, Completion: 2}, uncachedUsage},
		{"replaces a null usage", `{"usage":null}`, &dispatcher.TokensUsage{Prompt: 11, Completion: 2}, uncachedUsage},
		{"injects nothing without provider counts", `{"id":"x"}`, nil, `null`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload, err := heliconePayloadFromEvent(dispatcher.EventPayload{
				Output:      json.RawMessage(tt.output),
				TokensUsage: tt.tokens,
			})
			require.NoError(t, err)
			body := payload["providerResponse"].(map[string]interface{})["json"].(map[string]interface{})
			got, err := json.Marshal(body["usage"])
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(got))
		})
	}
}

func TestMustMarshalJSON_Error(t *testing.T) {
	// Channels cannot be marshaled by encoding/json → force error
	ch := make(chan int)
	s := mustMarshalJSON(ch)
	if s != "<marshal error>" {
		t.Fatalf("expected '<marshal error>', got %q", s)
	}
}
