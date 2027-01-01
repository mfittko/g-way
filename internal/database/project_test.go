package database

import (
	"context"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mfittko/gway/internal/proxy"
	"github.com/stretchr/testify/require"
)

// TestProjectCRUD tests project CRUD operations.
func TestProjectCRUD(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()

	ctx := context.Background()

	// Create a test project
	project := proxy.Project{
		ID:        "test-project-id",
		Name:      "Test Project",
		APIKey:    "test-api-key",
		CreatedAt: time.Now().UTC().Truncate(time.Second),
		UpdatedAt: time.Now().UTC().Truncate(time.Second),
	}

	// Test CreateProject
	err := db.CreateProject(ctx, project)
	if err != nil {
		t.Fatalf("Failed to create project: %v", err)
	}

	// Test GetProjectByID
	retrievedProject, err := db.GetProjectByID(ctx, project.ID)
	if err != nil {
		t.Fatalf("Failed to get project by ID: %v", err)
	}
	if retrievedProject.ID != project.ID {
		t.Fatalf("Expected project ID %s, got %s", project.ID, retrievedProject.ID)
	}
	if retrievedProject.Name != project.Name {
		t.Fatalf("Expected project name %s, got %s", project.Name, retrievedProject.Name)
	}
	if retrievedProject.APIKey != project.APIKey {
		t.Fatalf("Expected project API key %s, got %s", project.APIKey, retrievedProject.APIKey)
	}

	// Test GetProjectByID with non-existent ID
	_, err = db.GetProjectByID(ctx, "non-existent")
	if err != ErrProjectNotFound {
		t.Fatalf("Expected ErrProjectNotFound, got %v", err)
	}

	// Test UpdateProject
	err = db.UpdateProject(ctx, project.ID, proxy.ProjectUpdate{Name: new("Updated Project"), APIKey: new("updated-api-key")})
	if err != nil {
		t.Fatalf("Failed to update project: %v", err)
	}

	retrievedAfterUpdate, err := db.GetProjectByID(ctx, project.ID)
	if err != nil {
		t.Fatalf("Failed to get project after update: %v", err)
	}
	if retrievedAfterUpdate.Name != "Updated Project" {
		t.Fatalf("Expected updated name %s, got %s", "Updated Project", retrievedAfterUpdate.Name)
	}
	if retrievedAfterUpdate.APIKey != "updated-api-key" {
		t.Fatalf("Expected updated API key %s, got %s", "updated-api-key", retrievedAfterUpdate.APIKey)
	}

	// Create a second project for ListProjects test
	project2 := proxy.Project{
		ID:        "test-project-id-2",
		Name:      "Test Project 2",
		APIKey:    "test-api-key-2",
		CreatedAt: time.Now().UTC().Truncate(time.Second),
		UpdatedAt: time.Now().UTC().Truncate(time.Second),
	}
	err = db.CreateProject(ctx, project2)
	if err != nil {
		t.Fatalf("Failed to create second project: %v", err)
	}

	// Test ListProjects
	projects, err := db.ListProjects(ctx)
	if err != nil {
		t.Fatalf("Failed to list projects: %v", err)
	}
	if len(projects) != 2 {
		t.Fatalf("Expected 2 projects, got %d", len(projects))
	}

	// Test DeleteProject
	err = db.DeleteProject(ctx, project.ID)
	if err != nil {
		t.Fatalf("Failed to delete project: %v", err)
	}

	// Verify project was deleted
	_, err = db.GetProjectByID(ctx, project.ID)
	if err != ErrProjectNotFound {
		t.Fatalf("Expected ErrProjectNotFound after deletion, got %v", err)
	}

	// Test DeleteProject with non-existent ID
	err = db.DeleteProject(ctx, "non-existent")
	if err != ErrProjectNotFound {
		t.Fatalf("Expected ErrProjectNotFound, got %v", err)
	}
}

func TestProjectCRUD_Errors(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()

	project := proxy.Project{
		ID:        "dup-id",
		Name:      "Dup Project",
		APIKey:    "key",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if err := db.CreateProject(ctx, project); err != nil {
		t.Fatalf("Failed to create project: %v", err)
	}
	// Duplicate ID
	dup := project
	dup.Name = "Other Name"
	if err := db.CreateProject(ctx, dup); err == nil {
		t.Error("expected error for duplicate project ID")
	}
	// Duplicate Name
	project2 := proxy.Project{
		ID:        "other-id",
		Name:      project.Name,
		APIKey:    "key2",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if err := db.CreateProject(ctx, project2); err == nil {
		t.Error("expected error for duplicate project Name")
	}
	// ListProjects on empty DB
	db2, cleanup2 := testDB(t)
	defer cleanup2()
	projects, err := db2.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects failed: %v", err)
	}
	if len(projects) != 0 {
		t.Errorf("expected 0 projects, got %d", len(projects))
	}
	// Delete non-existent project
	if err := db.DeleteProject(ctx, "nope"); err != ErrProjectNotFound {
		t.Errorf("expected ErrProjectNotFound, got %v", err)
	}
}

func TestListProjects_Multiple(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		p := proxy.Project{
			ID:        "id-" + strconv.Itoa(i),
			Name:      "Project-" + strconv.Itoa(i),
			APIKey:    "key",
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
		}
		if err := db.CreateProject(ctx, p); err != nil {
			t.Fatalf("Failed to create project: %v", err)
		}
	}
	projects, err := db.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects failed: %v", err)
	}
	if len(projects) != 5 {
		t.Errorf("expected 5 projects, got %d", len(projects))
	}
}

func TestDeleteProject_InvalidInput(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.DeleteProject(ctx, ""); err == nil {
		t.Error("expected error for empty ID in DeleteProject")
	}
}

func TestListProjects_Empty(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	projects, err := db.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects failed: %v", err)
	}
	if len(projects) != 0 {
		t.Errorf("expected 0 projects, got %d", len(projects))
	}
}

func TestDeleteProject_EmptyID(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.DeleteProject(ctx, ""); err == nil {
		t.Error("expected error for empty ID in DeleteProject")
	}
}

func TestListProjects_LongNames(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	longName := make([]byte, 300)
	for i := range longName {
		longName[i] = 'a'
	}
	p := proxy.Project{ID: "long", Name: string(longName), APIKey: "key", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	_ = db.CreateProject(ctx, p)
	projects, err := db.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects failed: %v", err)
	}
	found := false
	for _, proj := range projects {
		if proj.ID == "long" {
			found = true
		}
	}
	if !found {
		t.Error("expected to find project with long name")
	}
}

func TestGetAPIKeyForProject(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()

	// Insert a project
	project := proxy.Project{
		ID:        "pid",
		Name:      "test",
		APIKey:    "sk-test-key",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if err := db.CreateProject(ctx, project); err != nil {
		t.Fatalf("failed to create project: %v", err)
	}

	// Happy path
	key, err := db.GetAPIKeyForProject(ctx, "pid")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if key != "sk-test-key" {
		t.Errorf("expected key 'sk-test-key', got '%s'", key)
	}

	// Error path: non-existent project
	_, err = db.GetAPIKeyForProject(ctx, "does-not-exist")
	if err == nil {
		t.Error("expected error for non-existent project")
	}
}

func TestGetProjectActive(t *testing.T) {
	// Create a test database
	db, cleanup := testDB(t)
	defer cleanup()

	ctx := context.Background()

	// Create a test project
	project := proxy.Project{
		ID:        "test-project-id",
		Name:      "test-project",
		APIKey:    "test-api-key",
		IsActive:  true,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	// Insert the project
	err := db.CreateProject(ctx, project)
	require.NoError(t, err)

	tests := []struct {
		name           string
		projectID      string
		expectedActive bool
		expectedError  bool
	}{
		{
			name:           "active project",
			projectID:      "test-project-id",
			expectedActive: true,
			expectedError:  false,
		},
		{
			name:           "nonexistent project",
			projectID:      "nonexistent-id",
			expectedActive: false,
			expectedError:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isActive, err := db.GetProjectActive(ctx, tt.projectID)
			if tt.expectedError {
				require.Error(t, err)
				require.Equal(t, ErrProjectNotFound, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, tt.expectedActive, isActive)
			}
		})
	}

	// Test with inactive project
	t.Run("inactive project", func(t *testing.T) {
		// Update project to be inactive
		err := db.UpdateProject(ctx, project.ID, proxy.ProjectUpdate{IsActive: new(false)})
		require.NoError(t, err)

		isActive, err := db.GetProjectActive(ctx, "test-project-id")
		require.NoError(t, err)
		require.False(t, isActive)
	})
}

func TestGetAPIKeyForProject_ClosedDB(t *testing.T) {
	db, cleanup := testDB(t)
	cleanup()
	ctx := context.Background()
	_, err := db.GetAPIKeyForProject(ctx, "test-id")
	if err == nil {
		t.Error("expected error for GetAPIKeyForProject on closed DB")
	}
}

func TestGetProjectActive_ClosedDB(t *testing.T) {
	db, cleanup := testDB(t)
	cleanup()
	ctx := context.Background()
	_, err := db.GetProjectActive(ctx, "test-id")
	if err == nil {
		t.Error("expected error for GetProjectActive on closed DB")
	}
}

// A new field of proxy.Project makes this test fail until CreateProject, GetProjectByID and ListProjects store and read it.
func TestProject_StoresEveryField(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	want := proxy.Project{
		ID:            "p",
		Name:          "name",
		APIKey:        "key",
		IsActive:      true,
		DeactivatedAt: new(now.Add(time.Hour)),
		CreatedAt:     now.Add(2 * time.Hour),
		UpdatedAt:     now.Add(3 * time.Hour),
	}
	fields := reflect.ValueOf(want)
	for i := range fields.NumField() {
		require.False(t, fields.Field(i).IsZero(), "give the field %s a value", fields.Type().Field(i).Name)
	}
	require.NoError(t, db.CreateProject(ctx, want))

	got, err := db.GetProjectByID(ctx, want.ID)
	require.NoError(t, err)
	require.Equal(t, want, got)
	list, err := db.ListProjects(ctx)
	require.NoError(t, err)
	require.Equal(t, []proxy.Project{want}, list)

	// Two swapped names in projectColumns cancel each other out in the write and the read.
	var rows int
	require.NoError(t, db.QueryRowContextRebound(ctx, `SELECT COUNT(*) FROM projects WHERE id = ? AND name = ? AND api_key = ?
		AND is_active = ? AND deactivated_at = ? AND created_at = ? AND updated_at = ?`,
		want.ID, want.Name, want.APIKey, want.IsActive, want.DeactivatedAt, want.CreatedAt, want.UpdatedAt).Scan(&rows))
	require.Equal(t, 1, rows, "each value is in its own column")
}

func TestUpdateProject_ChangesOnlyGivenFields(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	checkProjectUpdate(t, db)
}

// checkProjectUpdate runs on SQLite and PostgreSQL.
func checkProjectUpdate(t *testing.T, db *DB) {
	t.Helper()
	ctx := context.Background()
	id := uuid.NewString()
	now := time.Now().UTC().Truncate(time.Second)
	want := proxy.Project{ID: id, Name: "name-" + id, APIKey: "key", IsActive: true, CreatedAt: now, UpdatedAt: now}
	require.NoError(t, db.CreateProject(ctx, want))

	update := func(u proxy.ProjectUpdate) proxy.Project {
		t.Helper()
		require.NoError(t, db.UpdateProject(ctx, id, u))
		got, err := db.GetProjectByID(ctx, id)
		require.NoError(t, err)
		require.True(t, got.UpdatedAt.After(now))
		require.Equal(t, want.Name, got.Name)
		require.Equal(t, want.APIKey, got.APIKey)
		require.Equal(t, want.IsActive, got.IsActive)
		require.Equal(t, want.IsActive, got.DeactivatedAt == nil)
		require.True(t, want.CreatedAt.Equal(got.CreatedAt))
		return got
	}

	update(proxy.ProjectUpdate{})
	want.Name = "new-" + id
	update(proxy.ProjectUpdate{Name: &want.Name})
	want.IsActive = false
	deactivated := update(proxy.ProjectUpdate{IsActive: new(false)}).DeactivatedAt
	require.Equal(t, deactivated, update(proxy.ProjectUpdate{IsActive: new(false)}).DeactivatedAt, "a second deactivation keeps the first time")
	want.APIKey = "new-key"
	require.Equal(t, deactivated, update(proxy.ProjectUpdate{APIKey: &want.APIKey}).DeactivatedAt)
	want.IsActive = true
	update(proxy.ProjectUpdate{IsActive: new(true)})

	require.ErrorIs(t, db.UpdateProject(ctx, uuid.NewString(), proxy.ProjectUpdate{IsActive: new(false)}), ErrProjectNotFound)
}
