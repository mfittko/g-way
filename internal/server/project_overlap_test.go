package server

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/mfittko/gway/internal/proxy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// overlappedProjectStore runs afterRead once, between the read and the write of the handler.
type overlappedProjectStore struct {
	proxy.ProjectStore
	afterRead func()
}

func (s *overlappedProjectStore) GetProjectByID(ctx context.Context, id string) (proxy.Project, error) {
	project, err := s.ProjectStore.GetProjectByID(ctx, id)
	if overlap := s.afterRead; overlap != nil {
		s.afterRead = nil
		overlap()
	}
	return project, err
}

func TestProjectEdit_KeepsOverlappingChange(t *testing.T) {
	const (
		rename     = `{"name":"new"}`
		newKey     = `{"api_key":"invented-new-key"}`
		deactivate = `{"is_active":false}`
		activate   = `{"is_active":true}`
	)
	for _, tt := range []struct {
		name, before, edit, overlap string
		wantName, wantKey           string
		wantActive                  bool
	}{
		{"rename keeps a new key", "", rename, newKey, "new", "invented-new-key", true},
		{"rename keeps a deactivation", "", rename, deactivate, "new", "invented-old-key", false},
		{"new key keeps a deactivation", "", newKey, deactivate, "p", "invented-new-key", false},
		{"deactivation keeps a new key", "", deactivate, newKey, "p", "invented-new-key", false},
		{"activation keeps a new name", deactivate, activate, rename, "new", "invented-old-key", true},
		{"repeated deactivation wins over an activation", deactivate, deactivate, activate, "p", "invented-old-key", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newRevocationProxy(t, false)
			patch := func(body string) {
				t.Helper()
				require.Equal(t, http.StatusOK, p.change(http.MethodPatch, "/manage/projects/{project}", body).Code)
			}
			if tt.before != "" {
				patch(tt.before)
			}
			store := &overlappedProjectStore{ProjectStore: p.srv.projectStore}
			p.srv.projectStore = store
			store.afterRead = func() { patch(tt.overlap) }
			patch(tt.edit)
			require.Nil(t, store.afterRead, "the edit did not read the project")

			got, err := store.GetProjectByID(context.Background(), p.project)
			require.NoError(t, err)
			assert.Equal(t, tt.wantName, got.Name)
			assert.Equal(t, tt.wantKey, got.APIKey)
			assert.Equal(t, tt.wantActive, got.IsActive)
			assert.Equal(t, tt.wantActive, got.DeactivatedAt == nil)

			// The next proxy request uses the stored key and status.
			if tt.wantActive {
				require.Equal(t, http.StatusOK, p.get("/v1/test").Code)
				assert.Equal(t, "Bearer "+tt.wantKey, p.authorization.Load())
			} else {
				assert.Equal(t, http.StatusForbidden, p.get("/v1/test").Code)
			}
		})
	}
}

func TestProjectUpdate_AuditNamesWrittenStatus(t *testing.T) {
	p := newRevocationProxy(t, false)
	for _, want := range []string{
		`"updated_fields":["is_active","deactivated_at"]`,
		`"updated_fields":["is_active"]`, // the same status again
	} {
		require.Equal(t, http.StatusOK, p.change(http.MethodPatch, "/manage/projects/{project}", `{"is_active":false}`).Code)
		raw, err := os.ReadFile(p.auditLog)
		require.NoError(t, err)
		assert.Contains(t, string(raw), want)
	}
}
