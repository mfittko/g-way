package proxy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/mfittko/gway/internal/middleware"
	"go.opentelemetry.io/otel/trace"
)

// reportsUsage reports whether the proxy reads the token counts from the answer to r.
func reportsUsage(r *http.Request) bool {
	switch r.URL.Path {
	case "/v1/chat/completions", "/v1/completions", "/v1/embeddings", "/v1/responses":
		return strings.EqualFold(r.Method, http.MethodPost)
	}
	return false
}

// usageBody passes the last bytes of an answer to record at the first Close, also after an abort.
type usageBody struct {
	io.ReadCloser
	tail   middleware.TailBuffer
	record func(tail []byte) // nil after the first Close
}

func (b *usageBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.tail.Append(p[:n])
	return n, err
}

func (b *usageBody) Close() error {
	if b.record != nil {
		b.record(b.tail.Bytes())
		b.record = nil
	}
	return b.ReadCloser.Close()
}

type inputDetails struct {
	Cached     int64 `json:"cached_tokens"`
	CacheWrite int64 `json:"cache_write_tokens"`
}

// tokenCounts returns the counts above 0 of the last usage object in tail by the label type.
// Quotes inside generated text are escaped, so such text does not match.
func tokenCounts(tail []byte) map[string]int64 {
	key := []byte(`"usage":`)
	for i := bytes.LastIndex(tail, key); i >= 0; i = bytes.LastIndex(tail, key) {
		// /v1/responses uses the input and output names, the other paths the prompt and completion names.
		var usage struct {
			Input         int64        `json:"input_tokens"`
			Prompt        int64        `json:"prompt_tokens"`
			InputDetails  inputDetails `json:"input_tokens_details"`
			PromptDetails inputDetails `json:"prompt_tokens_details"`
			Output        int64        `json:"output_tokens"`
			Completion    int64        `json:"completion_tokens"`
		}
		err := json.NewDecoder(bytes.NewReader(tail[i+len(key):])).Decode(&usage)
		tail = tail[:i]
		if err != nil {
			continue
		}
		details := cmp.Or(usage.InputDetails, usage.PromptDetails)
		counts := map[string]int64{}
		for kind, count := range map[string]int64{
			"input":        cmp.Or(usage.Input, usage.Prompt) - details.Cached - details.CacheWrite,
			"cached_input": details.Cached,
			"cache_write":  details.CacheWrite,
			"output":       cmp.Or(usage.Output, usage.Completion),
		} {
			if count > 0 {
				counts[kind] = count
			}
		}
		if len(counts) > 0 {
			return counts
		}
	}
	return nil
}

// recordUsage counts the tokens of the 2xx answer res when its body closes.
func (m *requestMetrics) recordUsage(res *http.Response, info *callInfo) {
	if res.Request.URL.Path == "/v1/messages" {
		m.withoutUsage.WithLabelValues(info.project).Inc() // its counts have another meaning, so they are not read
		return
	}
	if !reportsUsage(res.Request) {
		return
	}
	res.Body = &usageBody{ReadCloser: res.Body, record: func(tail []byte) {
		counts := tokenCounts(tail)
		if len(counts) == 0 {
			m.withoutUsage.WithLabelValues(info.project).Inc()
			return
		}
		setUsageAttributes(trace.SpanFromContext(res.Request.Context()), counts)
		model := m.modelLabel(info.model)
		for kind, count := range counts {
			m.tokens.WithLabelValues(info.project, model, kind).Add(float64(count))
		}
		// The requested name has a price also when its label is "other".
		if cost, ok := m.prices.cost(info.model, counts); ok {
			m.cost.WithLabelValues(info.project, model).Add(cost)
		} else {
			m.withoutPrice.WithLabelValues(model).Inc()
		}
	}}
}
