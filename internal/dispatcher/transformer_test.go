package dispatcher

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sofatutor/llm-proxy/internal/eventbus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	completionJSON = `{"id":"c1","model":"gpt-4o","choices":[{"message":{"role":"assistant","content":"hi"}}],` +
		`"usage":{"prompt_tokens":11,"completion_tokens":2,"total_tokens":13,"prompt_tokens_details":{"cached_tokens":8}}}`
	completionStream = `data: {"id":"c1","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"delta":{"content":"he"}}],"usage":null}` + "\n\n" +
		`data: {"id":"c1","choices":[{"delta":{"content":"llo"},"finish_reason":"stop"}],"usage":null}` + "\n\n" +
		`data: {"id":"c1","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":2,"total_tokens":13,"prompt_tokens_details":{"cached_tokens":8}}}` + "\n\n" +
		"data: [DONE]\n\n"
	threadStream = "event: thread.run.created\n" + `data: {"id":"r1","status":"queued"}` + "\n\n" +
		"event: thread.message.delta\n" + `data: {"delta":{"content":[null,{"text":{"value":null}},{"text":{"value":"hi"}}]}}` + "\n\n" +
		"event: thread.run.completed\n" +
		`data: {"usage":{"prompt_tokens":11,"completion_tokens":2,"total_tokens":13,"prompt_tokens_details":{"cached_tokens":8}}}` + "\n\n"
)

func gzipBytes(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, err := zw.Write([]byte(s))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func TestTransform_ProviderUsage(t *testing.T) {
	const chatPath = "/v1/chat/completions"
	tests := []struct {
		name        string
		path        string
		contentType string
		encoding    string
		body        []byte
	}{
		{"non-streamed", chatPath, "application/json", "", []byte(completionJSON)},
		{"non-streamed gzip", chatPath, "application/json", "gzip", gzipBytes(t, completionJSON)},
		{"streamed", chatPath, "text/event-stream", "", []byte(completionStream)},
		{"streamed gzip", chatPath, "text/event-stream", "gzip", gzipBytes(t, completionStream)},
		{"thread stream", "/v1/threads/t1/runs", "text/event-stream", "", []byte(threadStream)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			headers := http.Header{"Content-Type": {tt.contentType}}
			if tt.encoding != "" {
				headers.Set("Content-Encoding", tt.encoding)
			}
			payload, err := NewDefaultEventTransformer(false).Transform(eventbus.Event{
				Method: "POST", Path: tt.path, Status: 200, ResponseHeaders: headers, ResponseBody: tt.body,
			})
			require.NoError(t, err)
			assert.Equal(t, &TokensUsage{Prompt: 11, Completion: 2, Cached: 8}, payload.TokensUsage)
			assert.NotContains(t, string(payload.Output), "response_headers")
			assert.NotContains(t, string(payload.Output), tt.contentType)
		})
	}
}

func TestTransform_NonStreamedOutputCarriesProviderTokenUsage(t *testing.T) {
	payload, err := NewDefaultEventTransformer(false).Transform(eventbus.Event{
		Method: "POST", Path: "/v1/chat/completions", ResponseBody: []byte(completionJSON),
		ResponseHeaders: http.Header{"Content-Type": {"application/json"}},
	})
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(payload.Output, &out))
	assert.Equal(t, map[string]any{
		"prompt_tokens": 11.0, "completion_tokens": 2.0, "total_tokens": 13.0, "cached_tokens": 8.0,
		"prompt_tokens_details": map[string]any{"cached_tokens": 8.0},
	}, out["token_usage"])
}

func TestTransform_StreamedOutputIsMergedCompletion(t *testing.T) {
	payload, err := NewDefaultEventTransformer(false).Transform(eventbus.Event{
		Method: "POST", Path: "/v1/chat/completions", ResponseBody: []byte(completionStream),
		ResponseHeaders: http.Header{"Content-Type": {"text/event-stream"}},
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"c1","object":"chat.completion.chunk","created":0,"model":"gpt-4o",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],
		"usage":{"prompt_tokens":11,"completion_tokens":2,"total_tokens":13,"prompt_tokens_details":{"cached_tokens":8}}}`,
		string(payload.Output))
}

func TestTransform_NoTokensUsageWithoutProviderCounts(t *testing.T) {
	tests := []struct {
		name  string
		usage string
	}{
		{"estimated because usage is absent", ``},
		{"usage string", `,"usage":"11"`},
		{"usage null", `,"usage":null`},
		{"count strings", `,"usage":{"prompt_tokens":"11","completion_tokens":"2"}`},
		{"count nulls", `,"usage":{"prompt_tokens":null,"completion_tokens":null}`},
		{"count objects", `,"usage":{"prompt_tokens":{},"completion_tokens":{}}`},
		{"one count missing", `,"usage":{"prompt_tokens":11}`},
	}
	for _, tt := range tests {
		chunk := `{"choices":[{"message":{"content":"hi"},"delta":{"content":"hi"}}]` + tt.usage + `}`
		for kind, body := range map[string]string{
			"json":   chunk,
			"stream": "data: " + chunk + "\n\ndata: " + chunk + "\n\n",
		} {
			t.Run(tt.name+" "+kind, func(t *testing.T) {
				payload, err := NewDefaultEventTransformer(false).Transform(eventbus.Event{
					Method: "POST", Path: "/v1/chat/completions", ResponseBody: []byte(body),
				})
				require.NoError(t, err)
				assert.Nil(t, payload.TokensUsage)
				assert.NotEmpty(t, payload.Output)
			})
		}
	}
}

func TestTransform_MalformedCachedTokensKeepsCounts(t *testing.T) {
	for _, cached := range []string{`"8"`, `null`, `{}`} {
		payload, err := NewDefaultEventTransformer(false).Transform(eventbus.Event{
			Method: "POST", Path: "/v1/chat/completions",
			ResponseBody: []byte(`{"usage":{"prompt_tokens":11,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":` + cached + `}}}`),
		})
		require.NoError(t, err)
		assert.Equal(t, &TokensUsage{Prompt: 11, Completion: 2}, payload.TokensUsage, cached)
	}
}

func TestTransform_IdentityMetadata(t *testing.T) {
	payload, err := NewDefaultEventTransformer(false).Transform(eventbus.Event{
		Method: "POST", Path: "/v1/chat/completions", ProjectID: "p1", TokenID: "sk-abcde...wxyz",
	})
	require.NoError(t, err)
	assert.Equal(t, "p1", payload.Metadata["project_id"])
	assert.Equal(t, "sk-abcde...wxyz", payload.Metadata["token_id"])
}

// An event that an earlier version stored in Redis Streams has no identity fields.
func TestTransform_StoredEventWithoutIdentity(t *testing.T) {
	// ResponseBody is the base64 form of {"usage":{"prompt_tokens":11,"completion_tokens":2}}.
	stored := `{"LogID":7,"RequestID":"r1","Method":"POST","Path":"/v1/chat/completions","Status":200,"Duration":1000000,` +
		`"ResponseHeaders":{"Content-Type":["application/json"]},` +
		`"ResponseBody":"eyJ1c2FnZSI6eyJwcm9tcHRfdG9rZW5zIjoxMSwiY29tcGxldGlvbl90b2tlbnMiOjJ9fQ==","RequestBody":"e30="}`
	var evt eventbus.Event
	require.NoError(t, json.Unmarshal([]byte(stored), &evt))

	payload, err := NewDefaultEventTransformer(false).Transform(evt)
	require.NoError(t, err)
	assert.Equal(t, int64(7), payload.LogID)
	assert.Equal(t, "", payload.Metadata["project_id"])
	assert.Equal(t, "", payload.Metadata["token_id"])
	assert.Equal(t, &TokensUsage{Prompt: 11, Completion: 2}, payload.TokensUsage)
}

func TestDefaultEventTransformer_Transform(t *testing.T) {
	transformer := &DefaultEventTransformer{}

	tests := []struct {
		name     string
		event    eventbus.Event
		wantNil  bool
		wantType string
	}{
		{
			name: "POST request should be transformed",
			event: eventbus.Event{
				RequestID:    "test-123",
				Method:       "POST",
				Path:         "/v1/chat/completions",
				Status:       200,
				Duration:     100 * time.Millisecond,
				RequestBody:  []byte(`{"model":"gpt-4","messages":[]}`),
				ResponseBody: []byte(`{"choices":[]}`),
				ResponseHeaders: http.Header{
					"Content-Type": []string{"application/json"},
				},
			},
			wantNil:  false,
			wantType: "llm",
		},
		{
			name: "GET request should be filtered out",
			event: eventbus.Event{
				RequestID: "test-456",
				Method:    "GET",
				Path:      "/health",
				Status:    200,
			},
			wantNil: true,
		},
		{
			name: "OPTIONS request should be filtered out",
			event: eventbus.Event{
				RequestID: "test-789",
				Method:    "OPTIONS",
				Path:      "/v1/chat/completions",
				Status:    204,
			},
			wantNil: true,
		},
		{
			name: "binary body should use base64",
			event: eventbus.Event{
				RequestID:    "test-bin",
				Method:       "POST",
				Path:         "/v1/chat/completions",
				Status:       200,
				Duration:     100 * time.Millisecond,
				RequestBody:  []byte{0x1f, 0x8b, 0x08, 0x00}, // not valid JSON
				ResponseBody: []byte{0x1f, 0x8b, 0x08, 0x00},
			},
			wantNil:  false,
			wantType: "llm",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := transformer.Transform(tt.event)
			if err != nil {
				t.Fatalf("Transform failed: %v", err)
			}

			if tt.wantNil {
				if result != nil {
					t.Errorf("Expected nil result for %s request", tt.event.Method)
				}
				return
			}

			if result == nil {
				t.Fatal("Expected non-nil result")
			}

			if result.Type != tt.wantType {
				t.Errorf("Expected Type %s, got %s", tt.wantType, result.Type)
			}

			if result.RunID == "" {
				t.Error("Expected non-empty RunID")
			}

			if result.Event != "start" {
				t.Errorf("Expected Event 'start', got %s", result.Event)
			}

			// Check metadata
			if result.Metadata == nil {
				t.Fatal("Expected non-nil Metadata")
			}

			if result.Metadata["method"] != tt.event.Method {
				t.Errorf("Expected method %s in metadata, got %s",
					tt.event.Method, result.Metadata["method"])
			}

			if result.Metadata["request_id"] != tt.event.RequestID {
				t.Errorf("Expected request_id %s in metadata, got %s",
					tt.event.RequestID, result.Metadata["request_id"])
			}

			// Check input/output
			if len(tt.event.RequestBody) > 0 {
				if json.Valid(tt.event.RequestBody) {
					if result.Input == nil {
						t.Error("Expected Input to be set for valid JSON RequestBody")
					}
					if result.InputBase64 != "" {
						t.Error("Expected InputBase64 to be empty for valid JSON RequestBody")
					}
				} else {
					if result.Input == nil {
						t.Error("Expected Input to be set for non-JSON (binary) RequestBody: should be a placeholder string")
					}
					if result.InputBase64 != "" {
						t.Error("Expected InputBase64 to be empty for non-JSON (binary) RequestBody: now always a placeholder string")
					}
				}
			}

			if len(tt.event.ResponseBody) > 0 {
				if json.Valid(tt.event.ResponseBody) {
					if result.Output == nil {
						t.Error("Expected Output to be set for valid JSON ResponseBody")
					}
					if result.OutputBase64 != "" {
						t.Error("Expected OutputBase64 to be empty for valid JSON ResponseBody")
					}
				} else {
					if result.Output == nil {
						t.Error("Expected Output to be set for non-JSON (binary) ResponseBody: should be a placeholder string")
					}
					if result.OutputBase64 != "" {
						t.Error("Expected OutputBase64 to be empty for non-JSON (binary) ResponseBody: now always a placeholder string")
					}
				}
			}
		})
	}
}
