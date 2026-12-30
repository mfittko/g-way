package proxy

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandler_CountsReportedTokens(t *testing.T) {
	const (
		chat       = "/v1/chat/completions"
		responses  = "/v1/responses"
		embeddings = "/v1/embeddings"
		request    = `{"model":"gpt-4o"}`
		streamed   = `{"model":"gpt-4o","stream":true}`
		text       = `data: {"choices":[{"delta":{"content":"hi"}}],"usage":null}` + "\n\n"
		usageChunk = `data: {"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":2}}` + "\n\n"
		done       = "data: [DONE]\n\n"
	)
	type tokens map[string]float64
	for _, tt := range []struct {
		name    string
		path    string
		request string
		status  int      // default 200
		chunks  []string // the client confirms each one before the provider sends the next one
		cancel  bool     // the client leaves after the first chunk
		broken  bool     // the provider aborts after the last chunk
		want    tokens
		without bool // the answer counts as an answer without usage
	}{
		{name: "all types", path: chat, request: request, want: tokens{"input": 30, "cached_input": 60, "cache_write": 10, "output": 20},
			chunks: []string{`{"choices": [], "usage": {"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120,
				"prompt_tokens_details": {"cached_tokens": 60, "cache_write_tokens": 10}}, "service_tier": "default"}`}},
		{name: "responses", path: responses, request: request, want: tokens{"input": 5, "cached_input": 3, "cache_write": 1, "output": 4},
			chunks: []string{`{"usage":{"input_tokens":9,"input_tokens_details":{"cached_tokens":3,"cache_write_tokens":1},"output_tokens":4,` +
				`"output_tokens_details":{"reasoning_tokens":2}},"metadata":{"usage":"{\"input_tokens\":999}"}}`}},
		{name: "responses stream", path: responses, request: streamed, want: tokens{"input": 9, "output": 4},
			chunks: []string{`data: {"response":{"usage":null}}` + "\n\n", `data: {"response":{"usage":{"input_tokens":9,"output_tokens":4}}}` + "\n\n"}},
		{name: "completions", path: "/v1/completions", request: request, want: tokens{"input": 1, "output": 2},
			chunks: []string{`{"usage":{"prompt_tokens":1,"completion_tokens":2}}`}},
		{name: "long embeddings", path: embeddings, request: request, want: tokens{"input": 8},
			chunks: []string{`{"data":"` + strings.Repeat("a", 300*1024) + `","usage":{"prompt_tokens":8,"total_tokens":8}}`}},
		{name: "more cached than input", path: chat, request: request, want: tokens{"cached_input": 9},
			chunks: []string{`{"usage":{"prompt_tokens":5,"prompt_tokens_details":{"cached_tokens":9}}}`}},
		{name: "stream that did not ask for usage", path: chat, request: streamed, chunks: []string{text, usageChunk, done}, want: tokens{"input": 7, "output": 2}},

		{name: "stream that refused usage", path: chat, chunks: []string{text, done}, without: true,
			request: `{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":false}}`},
		{name: "canceled stream", path: chat, request: streamed, chunks: []string{text, usageChunk}, cancel: true, without: true},
		{name: "broken stream", path: chat, request: streamed, chunks: []string{text}, broken: true, without: true},
		{name: "usage only inside text, metadata and tools", path: responses, request: request, without: true,
			chunks: []string{`{"text":"\"usage\":{\"input_tokens\":999}","tools":{"usage":{"type":"object"}},"metadata":{"usage":"999"}}`}},
		{name: "counts that are not above 0", path: chat, request: request, without: true,
			chunks: []string{`{"usage":{"prompt_tokens":0,"completion_tokens":-1}}`}},
		{name: "messages", path: "/v1/messages", request: request, without: true,
			chunks: []string{`{"usage":{"input_tokens":9,"output_tokens":4}}`}},
		{name: "error status", path: chat, request: request, status: http.StatusTooManyRequests, chunks: []string{`{"usage":{"prompt_tokens":5}}`}},
	} {
		for _, compressed := range []bool{false, true} {
			for _, observed := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/gzip=%t/observed=%t", tt.name, compressed, observed), func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), testGuard)
					defer cancel()
					received := make(chan struct{})
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, _ := io.ReadAll(r.Body)
						if strings.HasPrefix(tt.chunks[0], "data:") {
							w.Header().Set("Content-Type", "text/event-stream")
						}
						out, flush, finish := io.Writer(w), w.(http.Flusher).Flush, func() {}
						if compressed && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
							w.Header().Set("Content-Encoding", "gzip")
							gz := gzip.NewWriter(w)
							out, finish = gz, func() { _ = gz.Close() }
							flush = func() { _ = gz.Flush(); w.(http.Flusher).Flush() }
						}
						if tt.status != 0 {
							w.WriteHeader(tt.status)
						}
						for _, chunk := range tt.chunks {
							if chunk == usageChunk && !strings.Contains(string(body), `"include_usage":true`) {
								continue
							}
							_, _ = io.WriteString(out, chunk)
							flush()
							select {
							case <-received:
							case <-r.Context().Done():
								return
							}
						}
						if tt.broken {
							panic(http.ErrAbortHandler)
						}
						finish()
					}))
					defer upstream.Close()
					p, _ := newObservedProxy(t, upstream.URL, observed, func(cfg *ProxyConfig) {
						cfg.ProjectMetrics = true
						cfg.AllowedEndpoints = append(cfg.AllowedEndpoints, "/v1/completions")
					})
					front := httptest.NewServer(p.Handler())
					defer front.Close()

					req, err := http.NewRequestWithContext(ctx, http.MethodPost, front.URL+tt.path, strings.NewReader(tt.request))
					require.NoError(t, err)
					req.Header.Set("Authorization", "Bearer "+observedToken)
					req.Header.Set("Accept-Encoding", "gzip") // the client then gets the encoding as sent
					res, err := front.Client().Do(req)
					require.NoError(t, err)
					defer func() { _ = res.Body.Close() }()
					var answer io.Reader = res.Body
					if compressed && tt.path == "/v1/messages" {
						require.Equal(t, "gzip", res.Header.Get("Content-Encoding"), "other paths keep their encoding")
						answer, err = gzip.NewReader(res.Body)
						require.NoError(t, err)
					} else {
						require.Empty(t, res.Header.Get("Content-Encoding"))
					}
					for _, chunk := range tt.chunks {
						got := make([]byte, len(chunk))
						_, err = io.ReadFull(answer, got)
						require.NoError(t, err)
						require.Equal(t, chunk, string(got))
						if tt.cancel {
							cancel()
							break
						}
						received <- struct{}{}
					}
					rest, err := io.ReadAll(answer)
					assert.Empty(t, rest)
					assert.Equal(t, tt.cancel || tt.broken, err != nil)

					require.Eventually(t, func() bool { return p.Metrics().RequestCount == 1 }, testGuard, time.Millisecond)
					want := map[string]float64{}
					for kind, count := range tt.want {
						want[fmt.Sprintf(`llm_proxy_tokens_total{model="gpt-4o",project="p1",type=%q}`, kind)] = count
					}
					series := scrape(t, p)
					assert.Equal(t, want, added(nil, series, "llm_proxy_tokens_total"))
					want = map[string]float64{}
					if tt.without {
						want[`llm_proxy_responses_without_usage_total{project="p1"}`] = 1
					}
					assert.Equal(t, want, added(nil, series, "llm_proxy_responses_without_usage_total"))
				})
			}
		}
	}
}

func TestHandler_CacheHitAddsNoTokens(t *testing.T) {
	for _, contentType := range []string{"application/json", "text/event-stream"} {
		t.Run(contentType, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", contentType)
				_, _ = io.WriteString(w, `data: {"usage":{"prompt_tokens":7}}`)
			}))
			defer upstream.Close()
			p := newMeteredProxy(t, upstream.URL, func(cfg *ProxyConfig) {
				cfg.HTTPCacheEnabled = true
				cfg.HTTPCacheStreamResponses = true
			})
			handler := p.Handler()
			// The different encodings share one entry, because the proxy removes the header before the lookup.
			for encoding, wantStatus := range []string{"llm-proxy; miss", "llm-proxy; hit"} {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
				req.Header.Set("Authorization", "Bearer "+observedToken)
				req.Header.Set("Cache-Control", optIn)
				req.Header.Set("Accept-Encoding", []string{"gzip", "br"}[encoding])
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				if contentType == "application/json" && encoding == 0 {
					wantStatus = "llm-proxy; stored (forced)"
				}
				require.Equal(t, wantStatus, w.Header().Get("Cache-Status"))
				series := scrape(t, p)
				assert.Equal(t, map[string]float64{`llm_proxy_tokens_total{model="gpt-4o",project="p1",type="input"}`: 7}, added(nil, series, "llm_proxy_tokens_total"))
				assert.Empty(t, added(nil, series, "llm_proxy_responses_without_usage_total"))
			}
		})
	}
}
