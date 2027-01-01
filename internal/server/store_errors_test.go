package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mfittko/gway/internal/config"
	"github.com/mfittko/gway/internal/database"
	"github.com/mfittko/gway/internal/encryption"
	"github.com/mfittko/gway/internal/proxy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStoreErrors_Management sends each request that first reads a project or a token.
func TestStoreErrors_Management(t *testing.T) {
	project, missing := uuid.NewString(), uuid.NewString()
	type request struct{ name, method, path, body, record string }
	requests := func(id string) []request {
		return []request{
			{"get project", "GET", "/manage/projects/" + id, "", "project"},
			{"update project", "PATCH", "/manage/projects/" + id, `{"name":"n"}`, "project"},
			{"revoke project tokens", "POST", "/manage/projects/" + id + "/tokens/revoke", "", "project"},
			{"create token", "POST", "/manage/tokens", `{"project_id":"` + id + `","duration_minutes":60}`, "project"},
			{"enroll", "POST", "/enroll", "", "project"},
			{"get token", "GET", "/manage/tokens/" + id, "", "token"},
			{"update token", "PATCH", "/manage/tokens/" + id, `{"is_active":false}`, "token"},
			{"revoke token", "DELETE", "/manage/tokens/" + id, "", "token"},
		}
	}
	tests := []struct {
		name, id   string
		closed     bool // the database does not answer
		otherKey   bool // the server has another ENCRYPTION_KEY than the one that stored the project
		wantStatus int
		wantText   string // the record replaces %
	}{
		{"missing record", missing, false, false, http.StatusNotFound, "% not found"},
		{"database outage", project, true, false, http.StatusInternalServerError, "failed to get %"},
		{"wrong encryption key", project, false, true, http.StatusInternalServerError, "failed to get %"},
	}
	for _, tt := range tests {
		for _, req := range requests(tt.id) {
			if tt.otherKey && req.record == "token" {
				continue // tokens have a hash and need no key
			}
			t.Run(tt.name+"/"+req.name, func(t *testing.T) {
				dir := t.TempDir()
				db, err := database.New(database.Config{Path: filepath.Join(dir, "test.db")})
				require.NoError(t, err)
				t.Cleanup(func() { _ = db.Close() })
				newStore := func(key byte) proxy.ProjectStore {
					encryptor, err := encryption.NewEncryptor(bytes.Repeat([]byte{key}, encryption.KeySize))
					require.NoError(t, err)
					return encryption.NewSecureProjectStore(db, encryptor)
				}
				store := newStore(1)
				require.NoError(t, store.CreateProject(context.Background(), proxy.Project{ID: project, Name: "p", APIKey: "provider-key", IsActive: true}))
				if tt.otherKey {
					store = newStore(2)
				}
				auditFile := filepath.Join(dir, "audit.log")
				srv, err := New(&config.Config{
					RequestTimeout: time.Second, ManagementToken: "management-token", EventBusBackend: "in-memory",
					AuditEnabled: true, AuditLogFile: auditFile,
					EnrollmentKey: "enrollment-key", EnrollmentProjectID: tt.id, EnrollmentMaxPerHour: 5,
					EnrollmentTokenDurationMinutes: 60, EnrollmentTokenMaxRequests: 1,
				}, database.NewDBTokenStoreAdapter(db), store)
				require.NoError(t, err)
				t.Cleanup(func() { _ = srv.auditLogger.Close() })
				if tt.closed {
					require.NoError(t, db.Close())
				}

				r := httptest.NewRequest(req.method, req.path, strings.NewReader(req.body))
				r.Header.Set("Authorization", "Bearer management-token")
				if req.name == "enroll" {
					r.Header.Set("Authorization", "Bearer enrollment-key")
				}
				w := httptest.NewRecorder()
				srv.server.Handler.ServeHTTP(w, r)

				text := strings.ReplaceAll(tt.wantText, "%", req.record)
				assert.Equal(t, tt.wantStatus, w.Code)
				assert.Equal(t, `{"error":"`+text+`"}`+"\n", w.Body.String())
				if req.name != "get project" { // the only one of these requests without an audit event
					events, err := os.ReadFile(auditFile)
					require.NoError(t, err)
					assert.Contains(t, string(events), `"error_type":"`+text+`"`)
				}
			})
		}
	}
}
