package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sofatutor/llm-proxy/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestManageProjectsLogs_ContainNoSecrets(t *testing.T) {
	// Invented values. The second letter makes every piece of four characters belong to one value only.
	const (
		managementToken = "QMA1QMB2QMC3QMD4QME5QM"
		wrongToken      = "QWA1QWB2QWC3QWD4QWE5QW"
		cookie          = "QZA1QZB2QZC3QZD4QZE5QZ"
		unknownHeader   = "QUA1QUB2QUC3QUD4QUE5QU"
	)
	tests := []struct {
		name       string
		bearer     string
		wantStatus int
	}{
		{"correct management token", managementToken, http.StatusOK},
		{"wrong management token", wrongToken, http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, err := New(&config.Config{
				ManagementToken: managementToken,
				EventBusBackend: "in-memory",
			}, &mockTokenStore{}, &mockProjectStore{})
			require.NoError(t, err)
			core, logs := observer.New(zapcore.DebugLevel)
			srv.logger = zap.New(core)

			req := httptest.NewRequest(http.MethodGet, "/manage/projects", nil)
			req.RemoteAddr = "192.0.2.7:4711"
			req.Header.Set("Authorization", "Bearer "+tt.bearer)
			req.Header.Set("Cookie", "session="+cookie)
			req.Header.Set("X-Unknown", unknownHeader)
			req.Header.Set("User-Agent", "test-agent/1.0")
			req.Header.Set("X-Request-ID", "request-1")
			rr := httptest.NewRecorder()
			srv.server.Handler.ServeHTTP(rr, req)
			require.Equal(t, tt.wantStatus, rr.Code)

			started := logs.FilterMessage("request started").All()
			require.Len(t, started, 1)
			fields := started[0].ContextMap()
			assert.Equal(t, "test-agent/1.0", fields["user_agent"])
			assert.Equal(t, "request-1", fields["request_id"])
			assert.Equal(t, "192.0.2.7", fields["client_ip"])

			encoder := zapcore.NewJSONEncoder(zap.NewDevelopmentEncoderConfig())
			for _, entry := range logs.All() {
				line, err := encoder.EncodeEntry(entry.Entry, entry.Context)
				require.NoError(t, err)
				for _, secret := range []string{managementToken, wrongToken, cookie, unknownHeader} {
					// Four consecutive characters from any position count as a part.
					for i := 0; i+4 <= len(secret); i++ {
						if strings.Contains(line.String(), secret[i:i+4]) {
							t.Errorf("log contains %q of %s: %s", secret[i:i+4], secret, line.String())
							break
						}
					}
				}
			}
		})
	}
}
