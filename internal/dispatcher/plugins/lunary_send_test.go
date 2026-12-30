package plugins

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sofatutor/llm-proxy/internal/dispatcher"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLunary_SendEvents_Results(t *testing.T) {
	tests := []struct {
		name        string
		answer      string
		wantRefused bool
	}{
		{"accepted", `{"results":[{"id":"r1","success":true}]}`, false},
		{"refused", `{"results":[{"id":"r1","success":false,"error":"invented-text"}]}`, true},
		{"second event refused", `{"results":[{"success":true},{"success":false}]}`, true},
		{"entry without success", `{"results":[{"id":"r1"},null]}`, false},
		{"no results", `{"ok":true}`, false},
		{"empty results", `{"results":[]}`, false},
		{"results is not a list", `{"results":"invented"}`, false},
		{"success is not a boolean", `{"results":[{"success":false},{"success":"no"}]}`, false},
		{"cut answer", `{"results":[{"success":false},{"succ`, false},
		{"no JSON", `ok`, false},
		{"empty answer", ``, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tt.answer))
			}))
			defer srv.Close()
			plugin := NewLunaryPlugin()
			require.NoError(t, plugin.Init(map[string]string{"api-key": "invented-key", "endpoint": srv.URL}))

			err := plugin.SendEvents(context.Background(), []dispatcher.EventPayload{{RunID: "r1"}})
			if !tt.wantRefused {
				assert.NoError(t, err)
				return
			}
			var permanent *dispatcher.PermanentBackendError
			require.ErrorAs(t, err, &permanent)
			assert.True(t, permanent.Retry)
			assert.NotContains(t, err.Error(), "invented-text")
		})
	}
}

func TestLunary_RefusedInResultsIsRetriedAndDropped(t *testing.T) {
	var mu sync.Mutex
	requests := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		id := strings.Join(requestIDs(body), ",")
		mu.Lock()
		defer mu.Unlock()
		requests[id]++
		_, _ = fmt.Fprintf(w, `{"results":[{"success":%t}]}`, id != "refused")
	}))
	defer srv.Close()

	logger, logs := captureLogs(t)
	service, stop := startService(t, "lunary", srv.URL, "invented-key", 1, chatEvents("r0", "refused", "r1"), logger)
	requireStats(t, service, 1, 2)
	stop()

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, map[string]int{"r0": 1, "refused": 4, "r1": 1}, requests)
	assert.Equal(t, 1, strings.Count(logs.String(), `"request_ids":["refused"]`))
}

func TestLunary_Init_MissingAPIKey(t *testing.T) {
	plugin := NewLunaryPlugin()
	if err := plugin.Init(map[string]string{}); err == nil {
		t.Fatalf("expected error for missing api-key")
	}
}
