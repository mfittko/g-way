package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sofatutor/llm-proxy/internal/config"
	"github.com/sofatutor/llm-proxy/internal/database"
	"github.com/sofatutor/llm-proxy/internal/encryption"
	"github.com/sofatutor/llm-proxy/internal/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// faultyTokenStore returns an error for the selected calls.
type faultyTokenStore struct {
	token.TokenStore
	failID       string // UpdateToken fails for this token ID.
	applyFirst   bool   // UpdateToken writes the row before it fails.
	failList     bool
	beforeUpdate func() // Runs once, between the read and the write of the handler.
}

func (s *faultyTokenStore) UpdateToken(ctx context.Context, id string, isActive *bool, maxRequests *int) error {
	if overlap := s.beforeUpdate; overlap != nil {
		s.beforeUpdate = nil
		overlap()
	}
	if id != s.failID {
		return s.TokenStore.UpdateToken(ctx, id, isActive, maxRequests)
	}
	if s.applyFirst {
		if err := s.TokenStore.UpdateToken(ctx, id, isActive, maxRequests); err != nil {
			return err
		}
	}
	return errors.New("update failed")
}

func (s *faultyTokenStore) GetTokensByProjectID(ctx context.Context, projectID string) ([]token.TokenData, error) {
	if s.failList {
		return nil, errors.New("list failed")
	}
	return s.TokenStore.GetTokensByProjectID(ctx, projectID)
}

// revocationProxy is a server with the default caches, a SQLite file, an audit log and a cacheable upstream.
type revocationProxy struct {
	*configuredProxy
	tokenID       string
	store         *faultyTokenStore
	auditLog      string
	authorization atomic.Value // Authorization header of the last upstream request.
}

func newRevocationProxy(t *testing.T, hashed bool) *revocationProxy {
	t.Helper()
	p := &revocationProxy{configuredProxy: &configuredProxy{t: t}}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.upstream.Add(1)
		p.authorization.Store(r.Header.Get("Authorization"))
		w.Header().Set("Cache-Control", "public, max-age=60")
		_, _ = w.Write([]byte("answer"))
	}))
	t.Cleanup(upstream.Close)

	dir := t.TempDir()
	p.auditLog = filepath.Join(dir, "audit.log")
	configPath := filepath.Join(dir, "api_providers.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
default_api: local
apis:
  local:
    base_url: `+upstream.URL+`
    allowed_endpoints: [/v1/test]
    allowed_methods: [GET]
`), 0o600))
	t.Setenv("HTTP_CACHE_ENABLED", "true")
	t.Setenv("HTTP_CACHE_BACKEND", "")

	db, err := database.New(database.Config{Path: filepath.Join(dir, "proxy.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	p.store = &faultyTokenStore{TokenStore: database.NewDBTokenStoreAdapter(db)}
	var opts []ServerOption
	if hashed {
		hasher := encryption.NewTokenHasher()
		p.store.TokenStore = encryption.NewSecureTokenStore(p.store.TokenStore, hasher)
		opts = append(opts, WithTokenHasher(hasher))
	}
	srv, err := NewWithDatabase(&config.Config{
		ManagementToken:      "invented-management-token",
		LogLevel:             "error",
		EventBusBackend:      "in-memory",
		APIConfigPath:        configPath,
		DefaultAPIProvider:   "local",
		EnforceProjectActive: true,
		ActiveCacheTTL:       time.Hour,
		ActiveCacheMax:       10,
		APIKeyCacheTTL:       time.Hour,
		APIKeyCacheMax:       10,
		AuditEnabled:         true,
		AuditLogFile:         p.auditLog,
	}, p.store, db, db, opts...)
	require.NoError(t, err)
	require.NoError(t, srv.initializeAPIRoutes())
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	p.handler = srv.server.Handler

	var created struct{ ID string }
	require.NoError(t, json.Unmarshal(p.manage(http.MethodPost, "/manage/projects", `{"name":"p","api_key":"invented-old-key"}`), &created))
	p.project = created.ID
	p.tokenID, p.token = p.newToken()
	return p
}

func (p *revocationProxy) newToken() (id, value string) {
	p.t.Helper()
	var created struct{ ID, Token string }
	require.NoError(p.t, json.Unmarshal(p.manage(http.MethodPost, "/manage/tokens", `{"project_id":"`+p.project+`","duration_minutes":60}`), &created))
	return created.ID, created.Token
}

func (p *revocationProxy) get(path string) *httptest.ResponseRecorder {
	return p.send(http.MethodGet, path, p.token, "")
}

// change sends a management request. The path can contain {token} and {project}.
func (p *revocationProxy) change(method, path, body string) *httptest.ResponseRecorder {
	path = strings.NewReplacer("{token}", p.tokenID, "{project}", p.project).Replace(path)
	return p.send(method, path, "invented-management-token", body)
}

func (p *revocationProxy) stored(id string) token.TokenData {
	p.t.Helper()
	td, err := p.store.GetTokenByID(context.Background(), id)
	require.NoError(p.t, err)
	return td
}

func (p *revocationProxy) isActive(id string) bool {
	p.t.Helper()
	return p.stored(id).IsActive
}

// apply sends the request of the edit and checks its status.
func (p *revocationProxy) apply(edit tokenEdit) {
	p.t.Helper()
	require.Equal(p.t, edit.status, p.change(edit.method, edit.path, edit.body).Code)
}

// applyOverlapped applies the edit and runs overlap between its read and its write.
func (p *revocationProxy) applyOverlapped(edit tokenEdit, overlap func()) {
	p.t.Helper()
	p.store.beforeUpdate = overlap
	p.apply(edit)
	require.Nil(p.t, p.store.beforeUpdate, "the edit did not write the token")
}

// auditResults returns the results of the audit events with the action.
func (p *revocationProxy) auditResults(action string) []string {
	p.t.Helper()
	raw, err := os.ReadFile(p.auditLog)
	require.NoError(p.t, err)
	var results []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var event struct{ Action, Result string }
		require.NoError(p.t, json.Unmarshal([]byte(line), &event))
		if event.Action == action {
			results = append(results, event.Result)
		}
	}
	return results
}

// tokenEdit is a management request that writes a token.
type tokenEdit struct {
	name, method, path, body string
	status                   int
}

var (
	revocationWays = []tokenEdit{
		{"DELETE token", http.MethodDelete, "/manage/tokens/{token}", "", http.StatusNoContent},
		{"PATCH token", http.MethodPatch, "/manage/tokens/{token}", `{"is_active":false}`, http.StatusOK},
		{"POST bulk revocation", http.MethodPost, "/manage/projects/{project}/tokens/revoke", "", http.StatusOK},
		{"PATCH project", http.MethodPatch, "/manage/projects/{project}", `{"is_active":false,"revoke_tokens":true}`, http.StatusOK},
	}
	activation = tokenEdit{"PATCH is_active true", http.MethodPatch, "/manage/tokens/{token}", `{"is_active":true}`, http.StatusOK}
	limitEdit  = tokenEdit{"PATCH max_requests", http.MethodPatch, "/manage/tokens/{token}", `{"max_requests":5}`, http.StatusOK}
)

func TestLimitEdit_KeepsOverlappingRevocation(t *testing.T) {
	for _, way := range revocationWays {
		t.Run(way.name, func(t *testing.T) {
			p := newRevocationProxy(t, false)
			p.applyOverlapped(limitEdit, func() { p.apply(way) })
			got := p.stored(p.tokenID)
			assert.False(t, got.IsActive)
			assert.NotNil(t, got.DeactivatedAt)
			assert.Equal(t, intPtr(5), got.MaxRequests)
		})
	}
}

func TestStatusEdit_KeepsOverlappingLimit(t *testing.T) {
	for _, edit := range append([]tokenEdit{activation}, revocationWays...) {
		t.Run(edit.name, func(t *testing.T) {
			p := newRevocationProxy(t, false)
			p.applyOverlapped(edit, func() { p.apply(limitEdit) })
			got := p.stored(p.tokenID)
			assert.Equal(t, edit.name == activation.name, got.IsActive)
			assert.Equal(t, intPtr(5), got.MaxRequests)
		})
	}
}

func TestTokenEdit_KeepsRequestsCountedMeanwhile(t *testing.T) {
	for _, edit := range append([]tokenEdit{activation, limitEdit}, revocationWays...) {
		t.Run(edit.name, func(t *testing.T) {
			p := newRevocationProxy(t, true)
			countRequest := func() {
				require.NoError(t, p.store.IncrementTokenUsage(context.Background(), p.token))
			}
			countRequest()
			var newest *time.Time
			p.applyOverlapped(edit, func() {
				countRequest()
				newest = p.stored(p.tokenID).LastUsedAt
			})
			got := p.stored(p.tokenID)
			assert.Equal(t, 2, got.RequestCount)
			assert.Equal(t, newest, got.LastUsedAt)
		})
	}
}

func TestRevocation_StoresFirstDeactivationTime(t *testing.T) {
	for _, way := range revocationWays {
		t.Run(way.name, func(t *testing.T) {
			p := newRevocationProxy(t, false)
			p.apply(way)
			first := p.stored(p.tokenID).DeactivatedAt
			require.NotNil(t, first)
			for _, second := range revocationWays {
				p.apply(second)
				assert.Equal(t, first, p.stored(p.tokenID).DeactivatedAt, "second revocation: %s", second.name)
			}

			p.apply(activation)
			require.True(t, p.isActive(p.tokenID))
			require.Nil(t, p.stored(p.tokenID).DeactivatedAt)

			p.applyOverlapped(way, func() {
				p.apply(revocationWays[0])
				first = p.stored(p.tokenID).DeactivatedAt
			})
			require.NotNil(t, first)
			assert.Equal(t, first, p.stored(p.tokenID).DeactivatedAt, "overlapping revocation")
		})
	}
}

func TestRevokedToken_RefusedOnNextRequest(t *testing.T) {
	for _, way := range revocationWays {
		for _, hashed := range []bool{false, true} {
			for _, inactiveInDatabase := range []bool{false, true} {
				name := way.name + "/plaintext token"
				if hashed {
					name = way.name + "/hashed token"
				}
				if inactiveInDatabase {
					name += "/already inactive in the database"
				}
				t.Run(name, func(t *testing.T) {
					p := newRevocationProxy(t, hashed)
					require.Equal(t, http.StatusOK, p.get("/v1/test").Code)
					if inactiveInDatabase { // Another process revoked the token.
						require.NoError(t, p.store.UpdateToken(context.Background(), p.tokenID, new(false), nil))
					}
					hit := p.get("/v1/test")
					require.Equal(t, http.StatusOK, hit.Code)
					require.Equal(t, "hit", hit.Header().Get("X-PROXY-CACHE"))

					require.Equal(t, way.status, p.change(way.method, way.path, way.body).Code)

					assert.Equal(t, http.StatusUnauthorized, p.get("/v1/test").Code, "request that the HTTP cache can answer")
					assert.Equal(t, http.StatusUnauthorized, p.get("/v1/test?n=2").Code, "request for the upstream")
					assert.Equal(t, int32(1), p.upstream.Load())
				})
			}
		}
	}
}

func TestRevokeToken_StoreErrorAfterWriteStillInvalidates(t *testing.T) {
	p := newRevocationProxy(t, false)
	require.Equal(t, http.StatusOK, p.get("/v1/test").Code)
	p.store.failID, p.store.applyFirst = p.tokenID, true
	require.Equal(t, http.StatusInternalServerError, p.change(http.MethodDelete, "/manage/tokens/{token}", "").Code)
	assert.Equal(t, http.StatusUnauthorized, p.get("/v1/test").Code)
}

func TestNewRequestLimit_EnforcedOnNextRequest(t *testing.T) {
	p := newRevocationProxy(t, false)
	require.Equal(t, http.StatusOK, p.get("/v1/test?n=1").Code)
	// The usage of an unlimited token is written later, so count one request now.
	require.NoError(t, p.store.IncrementTokenUsage(context.Background(), p.token))
	require.Equal(t, http.StatusOK, p.change(http.MethodPatch, "/manage/tokens/{token}", `{"max_requests":1}`).Code)
	assert.Equal(t, http.StatusTooManyRequests, p.get("/v1/test?n=2").Code)
	assert.Equal(t, int32(1), p.upstream.Load())
}

func TestRequestLimitAbove32Bit_TokenStaysUsable(t *testing.T) {
	p := newRevocationProxy(t, false)
	require.Equal(t, http.StatusOK, p.change(http.MethodPatch, "/manage/tokens/{token}", `{"max_requests":2147483648}`).Code)

	assert.Equal(t, http.StatusOK, p.get("/v1/test").Code)
	assert.Equal(t, int32(1), p.upstream.Load())
	for _, path := range []string{"/manage/tokens/{token}", "/manage/tokens", "/manage/tokens?projectId={project}"} {
		rr := p.change(http.MethodGet, path, "")
		assert.Equal(t, http.StatusOK, rr.Code, path)
		assert.Contains(t, rr.Body.String(), `"max_requests":2147483648`, path)
	}
	assert.Equal(t, http.StatusOK, p.change(http.MethodPost, "/manage/projects/{project}/tokens/revoke", "").Code)
	assert.False(t, p.isActive(p.tokenID))
}

func TestProjectChange_AppliesToNextRequest(t *testing.T) {
	t.Run("provider key", func(t *testing.T) {
		p := newRevocationProxy(t, false)
		require.Equal(t, http.StatusOK, p.get("/v1/test?n=1").Code)
		require.Equal(t, "Bearer invented-old-key", p.authorization.Load())
		require.Equal(t, http.StatusOK, p.change(http.MethodPatch, "/manage/projects/{project}", `{"api_key":"invented-new-key"}`).Code)
		require.Equal(t, http.StatusOK, p.get("/v1/test?n=2").Code)
		assert.Equal(t, "Bearer invented-new-key", p.authorization.Load())
	})
	t.Run("status", func(t *testing.T) {
		p := newRevocationProxy(t, false)
		require.Equal(t, http.StatusOK, p.get("/v1/test?n=1").Code)
		p.setActive(false)
		assert.Equal(t, http.StatusForbidden, p.get("/v1/test?n=2").Code)
		p.setActive(true)
		assert.Equal(t, http.StatusOK, p.get("/v1/test?n=3").Code)
	})
}

func TestBulkRevocation_ReportsFailureAndRecovers(t *testing.T) {
	ways := []struct {
		name, method, path, body, action string
	}{
		{"PATCH project", http.MethodPatch, "/manage/projects/{project}", `{"name":"renamed","is_active":false,"revoke_tokens":true}`, "project.update"},
		{"POST bulk revocation", http.MethodPost, "/manage/projects/{project}/tokens/revoke", "", "token.revoke_batch"},
	}
	for _, way := range ways {
		for _, failList := range []bool{false, true} {
			name := way.name + "/failed token"
			if failList {
				name = way.name + "/failed list"
			}
			t.Run(name, func(t *testing.T) {
				p := newRevocationProxy(t, false)
				p.newToken()
				p.newToken()
				if way.method == http.MethodPatch {
					p.setActive(false) // The project is already inactive.
				}
				tokens, err := p.store.GetTokensByProjectID(context.Background(), p.project)
				require.NoError(t, err)
				require.Len(t, tokens, 3)
				p.store.failList = failList
				if !failList {
					p.store.failID = tokens[1].ID // One token between two others.
				}
				before := len(p.auditResults(way.action))

				rr := p.change(way.method, way.path, way.body)

				require.Equal(t, http.StatusInternalServerError, rr.Code)
				var body map[string]any
				require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
				assert.NotEmpty(t, body["error"])
				assert.Equal(t, []string{"failure"}, p.auditResults(way.action)[before:])
				for i, td := range tokens {
					assert.Equal(t, failList || i == 1, p.isActive(td.ID), "token %d", i)
				}
				if way.method == http.MethodPatch {
					assert.Contains(t, p.change(http.MethodGet, "/manage/projects/{project}", "").Body.String(), `"name":"renamed"`)
				} else if !failList {
					delete(body, "error")
					assert.Equal(t, map[string]any{
						"revoked_count": 2.0, "already_revoked_count": 0.0, "total_tokens": 3.0, "failed_count": 1.0,
					}, body)
				}

				p.store.failList, p.store.failID = false, ""
				require.Equal(t, http.StatusOK, p.change(way.method, way.path, way.body).Code)
				assert.Equal(t, []string{"failure", "success"}, p.auditResults(way.action)[before:])
				for i, td := range tokens {
					assert.False(t, p.isActive(td.ID), "token %d", i)
				}
			})
		}
	}
}
