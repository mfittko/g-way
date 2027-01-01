package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mfittko/gway/internal/proxy"
)

var (
	// ErrProjectNotFound is returned when a project is not found.
	ErrProjectNotFound = errors.New("project not found")
	// ErrProjectExists is returned when a project already exists.
	ErrProjectExists = errors.New("project already exists")
)

// projectColumns lists the columns of a project in the order of CreateProject and scanProject.
const projectColumns = "id, name, api_key, is_active, deactivated_at, created_at, updated_at"

// CreateProject stores a new project.
func (d *DB) CreateProject(ctx context.Context, p proxy.Project) error {
	query := "INSERT INTO projects (" + projectColumns + ") VALUES (?, ?, ?, ?, ?, ?, ?)"

	_, err := d.ExecContextRebound(ctx, query,
		p.ID, p.Name, p.APIKey, p.IsActive, p.DeactivatedAt, p.CreatedAt, p.UpdatedAt)
	if err != nil {
		return fmt.Errorf("failed to create project: %w", err)
	}

	return nil
}

// scanProject reads the projectColumns of one row.
func scanProject(row interface{ Scan(dest ...any) error }) (proxy.Project, error) {
	var p proxy.Project
	err := row.Scan(&p.ID, &p.Name, &p.APIKey, &p.IsActive, &p.DeactivatedAt, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

// ListProjects retrieves all projects, sorted by name.
func (d *DB) ListProjects(ctx context.Context) ([]proxy.Project, error) {
	rows, err := d.QueryContextRebound(ctx, "SELECT "+projectColumns+" FROM projects ORDER BY name ASC")
	if err != nil {
		return nil, fmt.Errorf("failed to list projects: %w", err)
	}
	defer func() {
		_ = rows.Close()
	}()

	var projects []proxy.Project
	for rows.Next() {
		project, err := scanProject(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan project: %w", err)
		}
		projects = append(projects, project)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating projects: %w", err)
	}

	return projects, nil
}

// GetProjectByID retrieves a project by ID.
func (d *DB) GetProjectByID(ctx context.Context, id string) (proxy.Project, error) {
	project, err := scanProject(d.QueryRowContextRebound(ctx, "SELECT "+projectColumns+" FROM projects WHERE id = ?", id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return proxy.Project{}, ErrProjectNotFound
		}
		return proxy.Project{}, fmt.Errorf("failed to get project: %w", err)
	}

	return project, nil
}

// UpdateProject writes only the given fields of the project and updated_at in one statement.
// Deactivation stores the time in deactivated_at if it is empty, and activation clears it.
func (d *DB) UpdateProject(ctx context.Context, id string, update proxy.ProjectUpdate) error {
	now := time.Now().UTC()
	set := []string{"updated_at = ?"}
	args := []any{now}
	if update.Name != nil {
		set = append(set, "name = ?")
		args = append(args, *update.Name)
	}
	if update.APIKey != nil {
		set = append(set, "api_key = ?")
		args = append(args, *update.APIKey)
	}
	if update.IsActive != nil {
		set = append(set, "is_active = ?")
		args = append(args, *update.IsActive)
		if *update.IsActive {
			set = append(set, "deactivated_at = NULL")
		} else {
			set = append(set, "deactivated_at = COALESCE(deactivated_at, ?)")
			args = append(args, now)
		}
	}

	query := "UPDATE projects SET " + strings.Join(set, ", ") + " WHERE id = ?"
	result, err := d.ExecContextRebound(ctx, query, append(args, id)...)
	if err != nil {
		return fmt.Errorf("failed to update project: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrProjectNotFound
	}

	return nil
}

// DeleteProject deletes a project.
func (d *DB) DeleteProject(ctx context.Context, projectID string) error {
	query := `
	DELETE FROM projects
	WHERE id = ?
	`

	result, err := d.ExecContextRebound(ctx, query, projectID)
	if err != nil {
		return fmt.Errorf("failed to delete project: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrProjectNotFound
	}

	return nil
}

// GetAPIKeyForProject retrieves the API key for a project by ID
func (d *DB) GetAPIKeyForProject(ctx context.Context, projectID string) (string, error) {
	query := `SELECT api_key FROM projects WHERE id = ?`
	var apiKey string
	err := d.QueryRowContextRebound(ctx, query, projectID).Scan(&apiKey)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrProjectNotFound
		}
		return "", fmt.Errorf("failed to get API key for project: %w", err)
	}
	return apiKey, nil
}

// GetProjectActive retrieves the active status for a project by ID
func (d *DB) GetProjectActive(ctx context.Context, projectID string) (bool, error) {
	query := `SELECT is_active FROM projects WHERE id = ?`
	var isActive bool
	err := d.QueryRowContextRebound(ctx, query, projectID).Scan(&isActive)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrProjectNotFound
		}
		return false, fmt.Errorf("failed to get project active status: %w", err)
	}
	return isActive, nil
}
