package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/gway/internal/config"
	"github.com/mfittko/gway/internal/database"
	"github.com/mfittko/gway/internal/encryption"
	"github.com/mfittko/gway/internal/proxy"
	"github.com/mfittko/gway/internal/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// newHashedTokenServer returns a server that stores token hashes in SQLite, and its token store and log.
func newHashedTokenServer(t *testing.T) (*Server, token.TokenStore, *observer.ObservedLogs) {
	t.Helper()
	db, err := database.New(database.Config{Path: filepath.Join(t.TempDir(), "tokens.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.CreateProject(context.Background(), proxy.Project{ID: "project-1", Name: "One", APIKey: "key", IsActive: true}))

	store := encryption.NewSecureTokenStore(database.NewDBTokenStoreAdapter(db), encryption.NewTokenHasher())
	srv, err := New(&config.Config{ManagementToken: "test_management_token", EventBusBackend: "in-memory"}, store, db)
	require.NoError(t, err)
	core, logs := observer.New(zapcore.DebugLevel)
	srv.logger = zap.New(core)
	return srv, store, logs
}

func manageTokens(t *testing.T, srv *Server, method, path, body string) string {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test_management_token")
	w := httptest.NewRecorder()
	srv.server.Handler.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	return w.Body.String()
}

func TestTokenSecret_HashAndTokenStayInside(t *testing.T) {
	srv, _, logs := newHashedTokenServer(t)

	var created struct{ ID, Token string }
	require.NoError(t, json.Unmarshal([]byte(manageTokens(t, srv, http.MethodPost, "/manage/tokens",
		`{"project_id":"project-1","duration_minutes":60}`)), &created))
	require.NoError(t, token.ValidateTokenFormat(created.Token))

	entries := logs.FilterMessage("token created").All()
	require.Len(t, entries, 1)
	fields := entries[0].ContextMap()
	assert.NotEmpty(t, fields["request_id"])
	delete(fields, "request_id")
	assert.Equal(t, map[string]any{"token_id": created.ID, "project_id": "project-1"}, fields)

	hash := encryption.NewTokenHasher().CreateLookupKey(created.Token)
	for name, body := range map[string]string{
		"list":            manageTokens(t, srv, http.MethodGet, "/manage/tokens", ""),
		"list by project": manageTokens(t, srv, http.MethodGet, "/manage/tokens?projectId=project-1", ""),
		"get":             manageTokens(t, srv, http.MethodGet, "/manage/tokens/"+created.ID, ""),
		"update":          manageTokens(t, srv, http.MethodPatch, "/manage/tokens/"+created.ID, `{"max_requests":5}`),
	} {
		assert.Contains(t, body, `"token":"****"`, name)
		// Eight characters from any position count as a part of the hash.
		for i := 0; i+8 <= len(hash); i++ {
			if strings.Contains(body, hash[i:i+8]) {
				t.Errorf("%s contains a part of the hash: %s", name, body)
				break
			}
		}
	}
}

// Tokens from earlier versions hold a UUIDv7. They must work until they expire.
func TestTokenSecret_UUIDv7TokenStaysValid(t *testing.T) {
	const oldToken = "sk-AZRgo7EofZq8dEpR0uTnVA" // UUIDv7 0194 60a3 b128 7d9a bc74 4a51 d2e4 e754
	id, err := token.DecodeToken(oldToken)
	require.NoError(t, err)
	require.EqualValues(t, 7, id.Version())

	_, store, _ := newHashedTokenServer(t)
	expiresAt := time.Now().Add(time.Hour)
	require.NoError(t, store.CreateToken(context.Background(), token.TokenData{
		ID: "token-1", Token: oldToken, ProjectID: "project-1", ExpiresAt: &expiresAt, IsActive: true, CreatedAt: time.Now(),
	}))
	projectID, err := token.NewValidator(store).ValidateTokenWithTracking(context.Background(), oldToken)
	require.NoError(t, err)
	assert.Equal(t, "project-1", projectID)
}
