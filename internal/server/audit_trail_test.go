package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/gway/internal/audit"
	"github.com/mfittko/gway/internal/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// newAuditedProxy is a configuredProxy that writes audit events to a file and to its database.
func newAuditedProxy(t *testing.T, env map[string]string) *configuredProxy {
	t.Helper()
	all := map[string]string{"AUDIT_ENABLED": "true", "AUDIT_LOG_FILE": filepath.Join(t.TempDir(), "audit.log")}
	for key, value := range env {
		all[key] = value
	}
	return newConfiguredProxy(t, all)
}

func (p *configuredProxy) serve(r *http.Request) *httptest.ResponseRecorder {
	if r.Header.Get("Authorization") == "" {
		r.Header.Set("Authorization", "Bearer invented-management-token")
	}
	w := httptest.NewRecorder()
	p.handler.ServeHTTP(w, r)
	return w
}

// auditEvents returns the stored events of an action, the newest first.
func (p *configuredProxy) auditEvents(action string) []map[string]any {
	p.t.Helper()
	w := p.serve(httptest.NewRequest(http.MethodGet, "/manage/audit?action="+action, nil))
	require.Equal(p.t, http.StatusOK, w.Code)
	var answer struct{ Events []map[string]any }
	require.NoError(p.t, json.Unmarshal(w.Body.Bytes(), &answer))
	return answer.Events
}

func TestAuditTrail_DatabaseOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	p := newAuditedProxy(t, map[string]string{"AUDIT_LOG_FILE": "", "AUDIT_STORE_IN_DB": "true"})
	assert.Len(t, p.auditEvents("project.create"), 1)
	files, err := os.ReadDir(".")
	require.NoError(t, err)
	assert.Empty(t, files, "the server writes no audit file")
}

func TestAuditTrail_NoTarget(t *testing.T) {
	p := newConfiguredProxy(t, nil)
	cfg := *p.srv.config
	cfg.AuditEnabled, cfg.AuditLogFile, cfg.AuditStoreInDB = true, "", false
	_, err := NewWithDatabase(&cfg, p.srv.tokenStore, p.srv.projectStore, p.srv.db)
	require.ErrorContains(t, err, "audit is enabled, but has no target: set AUDIT_LOG_FILE or AUDIT_STORE_IN_DB=true, or turn the audit off with AUDIT_ENABLED=false")
}

func TestAuditTrail_TimeFilters(t *testing.T) {
	p := newAuditedProxy(t, nil)
	noon := time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC)
	for _, offset := range []time.Duration{-time.Second, 0, 500 * time.Millisecond, time.Second} {
		event := audit.NewEvent("x", "test", audit.ResultSuccess)
		event.Timestamp = noon.Add(offset)
		require.NoError(t, p.srv.db.StoreAuditEvent(context.Background(), event))
	}
	tests := []struct {
		name, start, end string
		want             int // -1 is a refusal
	}{
		{"both limits are included", "2026-01-31T12:00:00Z", "2026-01-31T12:00:00Z", 1},
		{"fraction", "2026-01-31T12:00:00.5Z", "", 2},
		{"offset", "2026-01-31T13:00:00+01:00", "2026-01-31T12:00:00.5Z", 2},
		{"start in the year 0", "0000-01-01T00:00:00Z", "", 4},
		{"start in the year 0 in UTC", "0001-01-01T00:00:00+01:00", "", 4},
		{"end in the year 10000 in UTC", "", "9999-12-31T23:59:59-01:00", 4},
		{"end rounds up to the year 10000", "", "9999-12-31T23:59:59.9999999Z", 4},
		{"no RFC 3339 time", "2026-01-31", "", -1},
		{"invalid end", "", "now", -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query := url.Values{"action": {"x"}, "start_time": {tt.start}, "end_time": {tt.end}}
			w := p.serve(httptest.NewRequest(http.MethodGet, "/manage/audit?"+query.Encode(), nil))
			if tt.want < 0 {
				assert.Equal(t, http.StatusBadRequest, w.Code)
				assert.Equal(t, `{"error":"start_time and end_time must be RFC 3339 times, for example 2026-01-31T12:00:00Z"}`+"\n", w.Body.String())
				return
			}
			var answer struct {
				Events     []any
				Pagination struct {
					Total int `json:"total_count"`
				}
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &answer))
			assert.Len(t, answer.Events, tt.want)
			assert.Equal(t, tt.want, answer.Pagination.Total)
		})
	}
}

func TestAuditTrail_RequestID(t *testing.T) {
	p := newAuditedProxy(t, nil)
	r := httptest.NewRequest(http.MethodGet, "/manage/projects", nil)
	r.Header.Set("X-Request-ID", "id-of-the-client")
	serverID := p.serve(r).Header().Get("X-Request-ID")

	event := p.auditEvents("project.list")[0]
	assert.NotEqual(t, "id-of-the-client", serverID)
	assert.Equal(t, serverID, event["request_id"])
	assert.Contains(t, event["metadata"], `"client_request_id":"id-of-the-client"`)
}

func TestAuditTrail_Client(t *testing.T) {
	p := newAuditedProxy(t, nil)
	for _, tt := range []struct {
		name, peer, wantIP, wantAgent string
		wantOrigin                    bool
	}{
		{"internet", "203.0.113.5:1", "203.0.113.5", "direct", false},
		{"admin UI in the cluster", "10.0.0.2:1", "198.51.100.7", "browser", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/manage/projects", nil)
			r.RemoteAddr = tt.peer
			r.Header.Set("X-Forwarded-For", "1.1.1.1, 198.51.100.7")
			r.Header.Set("User-Agent", "direct")
			r.Header.Set("X-Forwarded-User-Agent", "browser")
			r.Header.Set("X-Admin-Origin", "1")
			p.serve(r)

			event := p.auditEvents("project.list")[0]
			assert.Equal(t, tt.wantIP, event["client_ip"])
			assert.Equal(t, tt.wantAgent, event["user_agent"])
			assert.Equal(t, tt.wantOrigin, strings.Contains(event["metadata"].(string), `"origin":"admin-ui"`))
		})
	}
}

func TestAuditTrail_RefusedManagementToken(t *testing.T) {
	p := newAuditedProxy(t, nil)
	core, logs := observer.New(zap.WarnLevel)
	p.srv.logger = zap.New(core)
	r := httptest.NewRequest(http.MethodGet, "/manage/projects", nil)
	r.RemoteAddr = "10.0.0.2:1"
	r.Header.Set("X-Forwarded-For", "198.51.100.7")
	r.Header.Set("Authorization", "Bearer wrong-management-token")
	w := p.serve(r)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	require.Equal(t, 1, logs.Len())
	assert.Equal(t, "management token refused", logs.All()[0].Message)
	assert.Equal(t, map[string]any{"client_ip": "198.51.100.7", "request_id": w.Header().Get("X-Request-ID")}, logs.All()[0].ContextMap())
}

// TestAuditTrail_Shutdown stops the server while a request runs.
func TestAuditTrail_Shutdown(t *testing.T) {
	for _, tt := range []struct {
		name    string
		tooSlow bool // the request is longer than the time of the HTTP shutdown
	}{{"request ends in time", false}, {"request is too slow", true}} {
		t.Run(tt.name, func(t *testing.T) {
			p := newAuditedProxy(t, nil)
			core, logs := observer.New(zap.ErrorLevel)
			p.srv.logger = zap.New(core)
			file := p.srv.auditLogger.GetPath()
			started, release := make(chan struct{}), make(chan struct{})
			p.srv.mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
				if tt.tooSlow {
					p.srv.usageStatsAgg.RecordTokenUsage(p.token) // this count waits while the HTTP shutdown uses up its time
				}
				close(started)
				<-release
				if !tt.tooSlow {
					p.srv.usageStatsAgg.RecordTokenUsage(p.token)
				}
				_ = p.srv.auditLogger.Log(p.srv.auditEvent("slow", "test", audit.ResultSuccess, r, "id"))
			})
			ts := httptest.NewUnstartedServer(nil)
			ts.Config = p.server
			ts.Start()
			answered := make(chan struct{})
			go func() {
				defer close(answered)
				if res, err := http.Get(ts.URL + "/slow"); err == nil {
					_ = res.Body.Close()
				}
			}()
			waitFor(t, started, "the request")

			ctx, cancel := context.WithTimeout(context.Background(), testGuard)
			if tt.tooSlow {
				ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
			}
			defer cancel()
			stopped := make(chan error, 1)
			go func() { stopped <- p.srv.Shutdown(ctx) }()
			if tt.tooSlow {
				defer close(release)
				require.ErrorIs(t, <-stopped, context.DeadlineExceeded)
			} else {
				time.Sleep(100 * time.Millisecond) // the old order closed the audit file in this time
				close(release)
				require.NoError(t, <-stopped)
				waitFor(t, answered, "the answer")
			}
			assert.Empty(t, logs.All(), "Shutdown waits for the counts, because the program ends after it")
			stored, err := p.srv.db.GetTokenByToken(context.Background(), p.token)
			require.NoError(t, err)
			assert.Equal(t, 1, stored.RequestCount)

			if !tt.tooSlow { // the program ends before a later event
				events, err := p.srv.db.CountAuditEvents(context.Background(), database.AuditEventFilters{Action: "slow"})
				require.NoError(t, err)
				assert.Equal(t, 1, events, "the event is in the database")
				lines, err := os.ReadFile(file)
				require.NoError(t, err)
				assert.Contains(t, string(lines), `"action":"slow"`)
			}
		})
	}
}
