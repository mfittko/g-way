package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sofatutor/llm-proxy/internal/config"
	"github.com/sofatutor/llm-proxy/internal/database"
	"github.com/sofatutor/llm-proxy/internal/encryption"
	"github.com/sofatutor/llm-proxy/internal/proxy"
	"github.com/sofatutor/llm-proxy/internal/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// TestProjectResponses_MaskProviderKey sends each project request through the registered routes
// and searches the raw response for the provider key.
func TestProjectResponses_MaskProviderKey(t *testing.T) {
	const (
		oldKey    = "sk-invented-old-0123456789-wxyz"
		oldMasked = "sk-inven...wxyz"
		newKey    = "sk-replaced-new-9876543210-abcd"
		newMasked = "sk-repla...abcd"
	)
	createdAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	deactivatedAt := createdAt.Add(time.Hour)
	seeded := proxy.Project{
		ID: "project-1", Name: "Seeded", APIKey: oldKey, IsActive: false,
		DeactivatedAt: &deactivatedAt, CreatedAt: createdAt, UpdatedAt: createdAt,
	}
	seededFields := map[string]any{
		"id": "project-1", "name": "Seeded", "api_key": oldMasked, "is_active": false,
		"deactivated_at": "2026-01-02T04:04:05Z", "created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-01-02T03:04:05Z",
	}

	tests := []struct {
		name, method, path, body string
		status                   int
		isList                   bool
		generated                []string // Fields that the handler sets to a new value.
		want                     map[string]any
	}{
		{name: "list", method: http.MethodGet, path: "/manage/projects", status: http.StatusOK, isList: true},
		{name: "get by ID", method: http.MethodGet, path: "/manage/projects/project-1", status: http.StatusOK},
		{
			name: "create", method: http.MethodPost, path: "/manage/projects",
			body: `{"name":"Created","api_key":"` + newKey + `"}`, status: http.StatusCreated,
			generated: []string{"id", "created_at", "updated_at"},
			want:      map[string]any{"name": "Created", "api_key": newMasked, "is_active": true},
		},
		{
			name: "update with empty body", method: http.MethodPatch, path: "/manage/projects/project-1",
			body: `{}`, status: http.StatusOK, generated: []string{"updated_at"},
		},
		{
			name: "update of the key", method: http.MethodPatch, path: "/manage/projects/project-1",
			body: `{"api_key":"` + newKey + `"}`, status: http.StatusOK, generated: []string{"updated_at"},
			want: map[string]any{"api_key": newMasked},
		},
	}

	for _, encrypted := range []bool{false, true} {
		storeName := "plain store"
		if encrypted {
			storeName = "SecureProjectStore"
		}
		for _, tt := range tests {
			t.Run(storeName+"/"+tt.name, func(t *testing.T) {
				db, err := database.New(database.Config{Path: filepath.Join(t.TempDir(), "projects.db")})
				require.NoError(t, err)
				t.Cleanup(func() { _ = db.Close() })

				var store proxy.ProjectStore = db
				if encrypted {
					encryptor, err := encryption.NewEncryptor(bytes.Repeat([]byte{7}, encryption.KeySize))
					require.NoError(t, err)
					store = encryption.NewSecureProjectStore(db, encryptor)
				}
				require.NoError(t, store.CreateProject(context.Background(), seeded))
				row, err := db.GetProjectByID(context.Background(), seeded.ID)
				require.NoError(t, err)
				require.Equal(t, encrypted, encryption.IsEncrypted(row.APIKey))

				srv, err := New(&config.Config{
					ManagementToken: "test_management_token",
					LogLevel:        "error",
					EventBusBackend: "in-memory",
				}, database.NewDBTokenStoreAdapter(db), store)
				require.NoError(t, err)

				req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
				req.Header.Set("Authorization", "Bearer test_management_token")
				w := httptest.NewRecorder()
				srv.server.Handler.ServeHTTP(w, req)

				require.Equal(t, tt.status, w.Code)
				assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
				raw := w.Body.String()
				assert.NotContains(t, raw, oldKey)
				assert.NotContains(t, raw, newKey)

				var got map[string]any
				if tt.isList {
					var list []map[string]any
					require.NoError(t, json.Unmarshal([]byte(raw), &list))
					require.Len(t, list, 1)
					got = list[0]
				} else {
					require.NoError(t, json.Unmarshal([]byte(raw), &got))
				}

				want := map[string]any{}
				if tt.method != http.MethodPost {
					for field, value := range seededFields {
						want[field] = value
					}
				}
				for field, value := range tt.want {
					want[field] = value
				}
				for _, field := range tt.generated {
					assert.NotEmpty(t, got[field], field)
					assert.NotEqual(t, seededFields[field], got[field], field)
					want[field] = got[field]
				}
				assert.Equal(t, want, got)
			})
		}
	}
}

// TestProjectJSON_OmitsProviderKey covers a handler that encodes proxy.Project directly.
func TestProjectJSON_OmitsProviderKey(t *testing.T) {
	body, err := json.Marshal(proxy.Project{ID: "project-1", APIKey: "sk-invented-old-0123456789-wxyz"})
	require.NoError(t, err)
	assert.Contains(t, string(body), `"id":"project-1"`)
	assert.NotContains(t, string(body), "sk-invented")
	assert.NotContains(t, string(body), "api_key")
}

// TestObfuscation_TokenResponses verifies that tokens are obfuscated in API responses
func TestObfuscation_TokenResponses(t *testing.T) {
	cfg := &config.Config{
		ManagementToken: "test_management_token",
		LogLevel:        "error",
		EventBusBackend: "in-memory",
	}

	tokenStore := &MockTokenStoreExtended{Mock: &mock.Mock{}}
	projectStore := &MockProjectStoreExtended{Mock: &mock.Mock{}}

	server, err := New(cfg, tokenStore, projectStore)
	require.NoError(t, err)

	fullToken := "sk-1234567890abcdefghijklmnop"
	tokenID := "token-uuid-1"
	expiresAt := time.Now().Add(24 * time.Hour)

	t.Run("GET_TokenList_ReturnsObfuscatedTokens", func(t *testing.T) {
		tokenStore.On("ListTokens", mock.Anything).Return([]token.TokenData{
			{
				ID:           tokenID,
				Token:        fullToken,
				ProjectID:    "project-1",
				ExpiresAt:    &expiresAt,
				IsActive:     true,
				RequestCount: 10,
				CreatedAt:    time.Now(),
			},
		}, nil)

		req := httptest.NewRequest("GET", "/manage/tokens", nil)
		req.Header.Set("Authorization", "Bearer test_management_token")
		w := httptest.NewRecorder()

		server.handleTokens(w, req)

		assert.Equal(t, 200, w.Code)

		var response []TokenListResponse
		err := json.NewDecoder(w.Body).Decode(&response)
		require.NoError(t, err)
		require.Len(t, response, 1)

		assert.Equal(t, tokenID, response[0].ID)
		assert.NotEqual(t, fullToken, response[0].Token, "Token should be obfuscated")
		assert.Equal(t, token.ObfuscateToken(fullToken), response[0].Token)
	})

	t.Run("GET_TokenByID_ReturnsObfuscatedToken", func(t *testing.T) {
		tokenStore.On("GetTokenByID", mock.Anything, tokenID).Return(token.TokenData{
			ID:           tokenID,
			Token:        fullToken,
			ProjectID:    "project-1",
			ExpiresAt:    &expiresAt,
			IsActive:     true,
			RequestCount: 5,
			CreatedAt:    time.Now(),
		}, nil)

		req := httptest.NewRequest("GET", "/manage/tokens/"+tokenID, nil)
		req.Header.Set("Authorization", "Bearer test_management_token")
		w := httptest.NewRecorder()

		server.handleTokenByID(w, req)

		assert.Equal(t, 200, w.Code)

		var response TokenListResponse
		err := json.NewDecoder(w.Body).Decode(&response)
		require.NoError(t, err)

		assert.Equal(t, tokenID, response.ID)
		assert.NotEqual(t, fullToken, response.Token, "Token should be obfuscated")
		assert.Equal(t, token.ObfuscateToken(fullToken), response.Token)
	})

	t.Run("POST_TokenCreate_ReturnsFullToken", func(t *testing.T) {
		projectStore.On("GetProjectByID", mock.Anything, "project-1").Return(proxy.Project{
			ID:       "project-1",
			Name:     "Test Project",
			APIKey:   "sk-test-key",
			IsActive: true,
		}, nil)
		tokenStore.On("CreateToken", mock.Anything, mock.AnythingOfType("token.TokenData")).Return(nil)

		reqBody := map[string]interface{}{
			"project_id":       "project-1",
			"duration_minutes": 1440,
		}
		body, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/manage/tokens", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer test_management_token")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		server.handleTokens(w, req)

		assert.Equal(t, 200, w.Code)

		var response map[string]interface{}
		err := json.NewDecoder(w.Body).Decode(&response)
		require.NoError(t, err)

		// Token ID should be present for management operations
		idValue, ok := response["id"].(string)
		require.True(t, ok, "Response should contain id field")
		assert.NotEmpty(t, idValue, "Created token id should be set")

		// Token should be present and NOT obfuscated (full token on creation)
		tokenValue, ok := response["token"].(string)
		require.True(t, ok, "Response should contain token field")
		assert.True(t, strings.HasPrefix(tokenValue, "sk-"), "Token should have sk- prefix")
		assert.NotContains(t, tokenValue, "****", "Created token should NOT be obfuscated")
		assert.Greater(t, len(tokenValue), 20, "Token should be full length")
	})
}

// TestObfuscation_ProjectResponses verifies that API keys are obfuscated in project API responses
func TestObfuscation_ProjectResponses(t *testing.T) {
	cfg := &config.Config{
		ManagementToken: "test_management_token",
		LogLevel:        "error",
		EventBusBackend: "in-memory",
	}

	tokenStore := &MockTokenStoreExtended{Mock: &mock.Mock{}}
	projectStore := &MockProjectStoreExtended{Mock: &mock.Mock{}}

	server, err := New(cfg, tokenStore, projectStore)
	require.NoError(t, err)

	fullAPIKey := "sk-proj-1234567890abcdefghijklmnopqrstuvwxyz"

	t.Run("GET_ProjectList_ReturnsObfuscatedAPIKeys", func(t *testing.T) {
		projectStore.On("ListProjects", mock.Anything).Return([]proxy.Project{
			{
				ID:        "project-1",
				Name:      "Test Project",
				APIKey:    fullAPIKey,
				IsActive:  true,
				CreatedAt: time.Now(),
				UpdatedAt: time.Now(),
			},
		}, nil)

		req := httptest.NewRequest("GET", "/manage/projects", nil)
		req.Header.Set("Authorization", "Bearer test_management_token")
		w := httptest.NewRecorder()

		server.handleListProjects(w, req)

		assert.Equal(t, 200, w.Code)

		var response []ProjectResponse
		err := json.NewDecoder(w.Body).Decode(&response)
		require.NoError(t, err)
		require.Len(t, response, 1)

		// API key should be obfuscated
		assert.NotEqual(t, fullAPIKey, response[0].APIKey, "API key should be obfuscated")
		assert.Contains(t, response[0].APIKey, "...", "Obfuscated API key should contain ellipsis")
	})

	t.Run("GET_ProjectByID_ReturnsObfuscatedAPIKey", func(t *testing.T) {
		projectStore.On("GetProjectByID", mock.Anything, "project-1").Return(proxy.Project{
			ID:        "project-1",
			Name:      "Test Project",
			APIKey:    fullAPIKey,
			IsActive:  true,
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
		}, nil)

		req := httptest.NewRequest("GET", "/manage/projects/project-1", nil)
		req.Header.Set("Authorization", "Bearer test_management_token")
		w := httptest.NewRecorder()

		server.handleGetProject(w, req)

		assert.Equal(t, 200, w.Code)

		var response ProjectResponse
		err := json.NewDecoder(w.Body).Decode(&response)
		require.NoError(t, err)

		// API key should be obfuscated
		assert.NotEqual(t, fullAPIKey, response.APIKey, "API key should be obfuscated")
		assert.Contains(t, response.APIKey, "...", "Obfuscated API key should contain ellipsis")
	})

	t.Run("PATCH_Project_EmptyAPIKey_DoesNotUpdate", func(t *testing.T) {
		existingProject := proxy.Project{
			ID:        "project-1",
			Name:      "Test Project",
			APIKey:    fullAPIKey,
			IsActive:  true,
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
		}

		projectStore.On("GetProjectByID", mock.Anything, "project-1").Return(existingProject, nil)
		projectStore.On("UpdateProject", mock.Anything, mock.MatchedBy(func(p proxy.Project) bool {
			// Verify that API key was NOT changed when empty string is sent
			return p.APIKey == fullAPIKey
		})).Return(nil)

		reqBody := map[string]interface{}{
			"name":    "Updated Name",
			"api_key": "", // Empty string should not update
		}
		body, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("PATCH", "/manage/projects/project-1", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer test_management_token")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		server.handleUpdateProject(w, req)

		assert.Equal(t, 200, w.Code)

		// Verify UpdateProject was called
		projectStore.AssertCalled(t, "UpdateProject", mock.Anything, mock.MatchedBy(func(p proxy.Project) bool {
			return p.APIKey == fullAPIKey // Should still have original key
		}))
	})

	t.Run("PATCH_Project_WithAPIKey_DoesUpdate", func(t *testing.T) {
		existingProject := proxy.Project{
			ID:        "project-1",
			Name:      "Test Project",
			APIKey:    fullAPIKey,
			IsActive:  true,
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
		}

		newAPIKey := "sk-proj-newkey9876543210"
		projectStore.On("GetProjectByID", mock.Anything, "project-2").Return(existingProject, nil)
		projectStore.On("UpdateProject", mock.Anything, mock.MatchedBy(func(p proxy.Project) bool {
			// Verify that API key WAS changed when non-empty string is sent
			return p.APIKey == newAPIKey
		})).Return(nil)

		reqBody := map[string]interface{}{
			"api_key": newAPIKey,
		}
		body, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("PATCH", "/manage/projects/project-2", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer test_management_token")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		server.handleUpdateProject(w, req)

		assert.Equal(t, 200, w.Code)

		// Verify UpdateProject was called with new key
		projectStore.AssertCalled(t, "UpdateProject", mock.Anything, mock.MatchedBy(func(p proxy.Project) bool {
			return p.APIKey == newAPIKey
		}))
	})

	t.Run("PATCH_Project_RejectsObfuscatedKey", func(t *testing.T) {
		// Create a fresh mock for this test
		freshProjectStore := &MockProjectStoreExtended{Mock: &mock.Mock{}}
		freshServer, err := New(cfg, tokenStore, freshProjectStore)
		require.NoError(t, err)

		existingProject := proxy.Project{
			ID:        "project-3",
			Name:      "Test Project",
			APIKey:    fullAPIKey,
			IsActive:  true,
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
		}

		freshProjectStore.On("GetProjectByID", mock.Anything, "project-3").Return(existingProject, nil).Once()

		// Try to update with obfuscated key
		reqBody := map[string]interface{}{
			"api_key": "sk-proj-...xyz", // Obfuscated format
		}
		body, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("PATCH", "/manage/projects/project-3", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer test_management_token")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		freshServer.handleUpdateProject(w, req)

		// Should reject with 400 Bad Request
		assert.Equal(t, 400, w.Code)
		assert.Contains(t, w.Body.String(), "cannot save obfuscated API key")

		// Verify UpdateProject was NOT called
		freshProjectStore.AssertNotCalled(t, "UpdateProject", mock.Anything, mock.Anything)
	})

	t.Run("POST_Project_RejectsObfuscatedKey", func(t *testing.T) {
		// Try to create project with obfuscated key
		reqBody := map[string]interface{}{
			"name":    "New Project",
			"api_key": "sk-proj-****xyz", // Obfuscated format
		}
		body, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/manage/projects", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer test_management_token")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		server.handleCreateProject(w, req)

		// Should reject with 400 Bad Request
		assert.Equal(t, 400, w.Code)
		assert.Contains(t, w.Body.String(), "cannot save obfuscated API key")

		// Verify CreateProject was NOT called
		projectStore.AssertNotCalled(t, "CreateProject", mock.Anything, mock.Anything)
	})
}
