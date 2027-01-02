package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/mfittko/gway/internal/config"
	"github.com/mfittko/gway/internal/version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewServer_Success(t *testing.T) {
	// Create a temporary template directory for testing
	tmpDir := t.TempDir()
	templateDir := filepath.Join(tmpDir, "templates")
	err := os.MkdirAll(templateDir, 0755)
	require.NoError(t, err)

	// Create subdirectories and templates to avoid template loading errors
	subDirs := []string{"projects", "tokens", "audit"}
	for _, subDir := range subDirs {
		err = os.MkdirAll(filepath.Join(templateDir, subDir), 0755)
		require.NoError(t, err)
		err = os.WriteFile(filepath.Join(templateDir, subDir, "test.html"), []byte(`<html><body>{{.}}</body></html>`), 0644)
		require.NoError(t, err)
	}

	// Create minimal template files to avoid template loading errors
	err = os.WriteFile(filepath.Join(templateDir, "base.html"), []byte(`<html><body>{{.}}</body></html>`), 0644)
	require.NoError(t, err)

	cfg := &config.Config{
		LogLevel:     "info",
		LogFormat:    "json",
		LogFile:      "",
		AuditEnabled: false,
		AdminUI: config.AdminUIConfig{
			ListenAddr:      ":8081",
			ManagementToken: "test-token",
			APIBaseURL:      "http://localhost:8080",
			TemplateDir:     templateDir,
		},
	}

	server, err := NewServer(cfg)
	require.NoError(t, err)
	assert.NotNil(t, server)
	assert.NotNil(t, server.engine)
	assert.NotNil(t, server.apiClient)
	assert.NotNil(t, server.logger)
	assert.NotNil(t, server.auditLogger)
	assert.Equal(t, cfg.AdminUI.ListenAddr, server.server.Addr)
}

func TestNewServer_NoManagementToken(t *testing.T) {
	// Create a temporary template directory for testing
	tmpDir := t.TempDir()
	templateDir := filepath.Join(tmpDir, "templates")
	err := os.MkdirAll(templateDir, 0755)
	require.NoError(t, err)

	// Create subdirectories and templates to avoid template loading errors
	subDirs := []string{"projects", "tokens", "audit"}
	for _, subDir := range subDirs {
		err = os.MkdirAll(filepath.Join(templateDir, subDir), 0755)
		require.NoError(t, err)
		err = os.WriteFile(filepath.Join(templateDir, subDir, "test.html"), []byte(`<html><body>{{.}}</body></html>`), 0644)
		require.NoError(t, err)
	}

	// Create minimal template files to avoid template loading errors
	err = os.WriteFile(filepath.Join(templateDir, "base.html"), []byte(`<html><body>{{.}}</body></html>`), 0644)
	require.NoError(t, err)

	cfg := &config.Config{
		LogLevel:     "info",
		LogFormat:    "text",
		LogFile:      "",
		AuditEnabled: false,
		AdminUI: config.AdminUIConfig{
			ListenAddr:      ":8081",
			ManagementToken: "", // No token
			APIBaseURL:      "http://localhost:8080",
			TemplateDir:     templateDir,
		},
	}

	server, err := NewServer(cfg)
	require.NoError(t, err)
	assert.NotNil(t, server)
	assert.Nil(t, server.apiClient) // Should be nil when no token
}

func TestNewServer_AuditEnabled(t *testing.T) {
	// Create temporary directory for audit log
	tempDir := t.TempDir()
	auditFile := filepath.Join(tempDir, "audit.log")
	templateDir := filepath.Join(tempDir, "templates")
	err := os.MkdirAll(templateDir, 0755)
	require.NoError(t, err)

	// Create subdirectories and templates to avoid template loading errors
	subDirs := []string{"projects", "tokens", "audit"}
	for _, subDir := range subDirs {
		err = os.MkdirAll(filepath.Join(templateDir, subDir), 0755)
		require.NoError(t, err)
		err = os.WriteFile(filepath.Join(templateDir, subDir, "test.html"), []byte(`<html><body>{{.}}</body></html>`), 0644)
		require.NoError(t, err)
	}

	// Create minimal template files to avoid template loading errors
	err = os.WriteFile(filepath.Join(templateDir, "base.html"), []byte(`<html><body>{{.}}</body></html>`), 0644)
	require.NoError(t, err)

	cfg := &config.Config{
		LogLevel:       "debug", // Test debug mode
		LogFormat:      "json",
		LogFile:        "",
		AuditEnabled:   true,
		AuditLogFile:   auditFile,
		AuditCreateDir: true,
		AdminUI: config.AdminUIConfig{
			ListenAddr:      ":8081",
			ManagementToken: "test-token",
			APIBaseURL:      "http://localhost:8080",
			TemplateDir:     templateDir,
		},
	}

	server, err := NewServer(cfg)
	require.NoError(t, err)
	assert.NotNil(t, server)
	assert.NotNil(t, server.auditLogger)
}

func TestNewServer_AuditLoggerError(t *testing.T) {
	tmpDir := t.TempDir()
	templateDir := filepath.Join(tmpDir, "templates")
	err := os.MkdirAll(templateDir, 0755)
	require.NoError(t, err)

	// Create subdirectories and templates to avoid template loading errors
	subDirs := []string{"projects", "tokens", "audit"}
	for _, subDir := range subDirs {
		err = os.MkdirAll(filepath.Join(templateDir, subDir), 0755)
		require.NoError(t, err)
		err = os.WriteFile(filepath.Join(templateDir, subDir, "test.html"), []byte(`<html><body>{{.}}</body></html>`), 0644)
		require.NoError(t, err)
	}

	// Create minimal template files to avoid template loading errors
	err = os.WriteFile(filepath.Join(templateDir, "base.html"), []byte(`<html><body>{{.}}</body></html>`), 0644)
	require.NoError(t, err)

	cfg := &config.Config{
		LogLevel:       "info",
		LogFormat:      "json",
		LogFile:        "",
		AuditEnabled:   true,
		AuditLogFile:   "/invalid/path/audit.log", // Invalid path
		AuditCreateDir: false,
		AdminUI: config.AdminUIConfig{
			ListenAddr:      ":8081",
			ManagementToken: "test-token",
			APIBaseURL:      "http://localhost:8080",
			TemplateDir:     templateDir,
		},
	}

	server, err := NewServer(cfg)
	assert.Error(t, err)
	assert.Nil(t, server)
	assert.Contains(t, err.Error(), "failed to initialize admin audit logger")
}

// testTemplateDir returns the absolute path to the test template directory, robust to CWD.
func testTemplateDir() string {
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		panic("cannot get current filename")
	}
	// filename is .../internal/admin/server_test.go
	// testdata is .../internal/admin/testdata
	return filepath.Join(filepath.Dir(filename), "testdata")
}

// createTestTemplate creates a template file with the given relative path and content,
// and registers a cleanup to remove it after the test.
func createTestTemplate(t *testing.T, relPath string, content string) string {
	t.Helper()
	fullPath := filepath.Join(testTemplateDir(), relPath)
	dir := filepath.Dir(fullPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("failed to create dir %s: %v", dir, err)
	}
	if err := os.WriteFile(fullPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write file %s: %v", fullPath, err)
	}
	t.Cleanup(func() {
		if err := os.Remove(fullPath); err != nil {
			t.Errorf("failed to remove %s: %v", fullPath, err)
		}
	})
	return fullPath
}

func TestNewServer_Minimal(t *testing.T) {
	createTestTemplate(t, "base.html", "<html><body>base</body></html>")
	createTestTemplate(t, "tokens/dummy.html", "<html><body>dummy</body></html>")

	cfg := &config.Config{
		AdminUI: config.AdminUIConfig{
			APIBaseURL:      "http://localhost:1234",
			ManagementToken: "token",
			ListenAddr:      ":0",
			TemplateDir:     testTemplateDir(),
		},
		LogLevel: "info",
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	if srv == nil {
		t.Fatal("NewServer() returned nil")
	}
	if srv.config != cfg {
		t.Error("Server config not set correctly")
	}
	if srv.engine == nil {
		t.Error("Server engine not set")
	}
	if srv.server == nil {
		t.Error("Server http.Server not set")
	}
}

func TestServer_Shutdown_NoServer(t *testing.T) {
	s := &Server{}
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("Shutdown panicked: %v", r)
		}
	}()
	_ = s.Shutdown(context.Background())
	// Accept both nil and non-nil error, but must not panic
}

// --- Coverage for HTTP Handlers ---

// mockAPIClient implements APIClientInterface for handler tests
// Only implements methods needed for handler coverage

type mockAPIClient struct {
	DashboardData         *DashboardData
	DashboardErr          error
	LastCreateMaxRequests *int
	LastUpdateIsActive    *bool
	LastUpdateMaxRequests *int
}

func (m *mockAPIClient) GetDashboardData(ctx context.Context) (*DashboardData, error) {
	return m.DashboardData, m.DashboardErr
}

func (m *mockAPIClient) GetProjects(ctx context.Context, page, pageSize int) ([]Project, *Pagination, error) {
	if m.DashboardErr != nil {
		return nil, nil, m.DashboardErr
	}
	return []Project{{ID: "1", Name: "Test Project"}}, &Pagination{Page: page, PageSize: pageSize, TotalItems: 1, TotalPages: 1, HasNext: false, HasPrev: false}, nil
}

func (m *mockAPIClient) GetTokens(ctx context.Context, projectID string, page, pageSize int) ([]Token, *Pagination, error) {
	if m.DashboardErr != nil {
		return nil, nil, m.DashboardErr
	}
	return []Token{{ProjectID: "1", IsActive: true}}, &Pagination{Page: page, PageSize: pageSize, TotalItems: 1, TotalPages: 1, HasNext: false, HasPrev: false}, nil
}

func (m *mockAPIClient) CreateToken(ctx context.Context, projectID string, durationMinutes int, maxRequests *int) (*TokenCreateResponse, error) {
	if m.DashboardErr != nil {
		return nil, m.DashboardErr
	}
	m.LastCreateMaxRequests = maxRequests
	return &TokenCreateResponse{Token: "tok-1234", ExpiresAt: time.Now().Add(time.Duration(durationMinutes) * time.Minute)}, nil
}

func (m *mockAPIClient) GetProject(ctx context.Context, id string) (*Project, error) {
	if m.DashboardErr != nil {
		return nil, m.DashboardErr
	}
	return &Project{ID: id, Name: "Test Project"}, nil
}

func (m *mockAPIClient) UpdateProject(ctx context.Context, id, name, apiKey string, isActive *bool) (*Project, error) {
	if m.DashboardErr != nil {
		return nil, m.DashboardErr
	}
	m.LastUpdateIsActive = isActive
	project := &Project{ID: id, Name: name, APIKey: apiKey}
	if isActive != nil {
		project.IsActive = *isActive
	}
	return project, nil
}

func (m *mockAPIClient) DeleteProject(ctx context.Context, id string) error {
	return m.DashboardErr
}

func (m *mockAPIClient) CreateProject(ctx context.Context, name, apiKey string) (*Project, error) {
	if m.DashboardErr != nil {
		return nil, m.DashboardErr
	}
	return &Project{ID: "new-id", Name: name, APIKey: apiKey}, nil
}

// Implement audit methods to satisfy APIClientInterface
func (m *mockAPIClient) GetAuditEvents(ctx context.Context, filters map[string]string, page, pageSize int) ([]AuditEvent, *Pagination, error) {
	if m.DashboardErr != nil {
		return nil, nil, m.DashboardErr
	}
	return []AuditEvent{{ID: "evt-1", Outcome: "success"}}, &Pagination{Page: page, PageSize: pageSize, TotalItems: 1, TotalPages: 1}, nil
}

func (m *mockAPIClient) GetAuditEvent(ctx context.Context, id string) (*AuditEvent, error) {
	if m.DashboardErr != nil {
		return nil, m.DashboardErr
	}
	return &AuditEvent{ID: id, Outcome: "success"}, nil
}

// Implement new token methods
func (m *mockAPIClient) GetToken(ctx context.Context, tokenID string) (*Token, error) {
	if m.DashboardErr != nil {
		return nil, m.DashboardErr
	}
	return &Token{ID: tokenID, ProjectID: "1", IsActive: true}, nil
}

func (m *mockAPIClient) UpdateToken(ctx context.Context, tokenID string, isActive *bool, maxRequests *int) (*Token, error) {
	if m.DashboardErr != nil {
		return nil, m.DashboardErr
	}
	m.LastUpdateIsActive = isActive
	m.LastUpdateMaxRequests = maxRequests
	token := &Token{ID: tokenID, ProjectID: "1", IsActive: true}
	if isActive != nil {
		token.IsActive = *isActive
	}
	if maxRequests != nil {
		token.MaxRequests = maxRequests
	}
	return token, nil
}

func (m *mockAPIClient) RevokeToken(ctx context.Context, tokenID string) error {
	return m.DashboardErr
}

func (m *mockAPIClient) RevokeProjectTokens(ctx context.Context, projectID string) error {
	return m.DashboardErr
}

var _ APIClientInterface = (*mockAPIClient)(nil) // Ensure interface compliance

// capturingAuditClient records the filters passed to GetAuditEvents for assertions
type capturingAuditClient struct {
	mockAPIClient
	lastFilters map[string]string
}

func (m *capturingAuditClient) GetAuditEvents(ctx context.Context, filters map[string]string, page, pageSize int) ([]AuditEvent, *Pagination, error) {
	m.lastFilters = filters
	if m.DashboardErr != nil {
		return nil, nil, m.DashboardErr
	}
	return []AuditEvent{{ID: "evt-1", Outcome: "success"}}, &Pagination{Page: page, PageSize: pageSize, TotalItems: 1, TotalPages: 1}, nil
}

func TestServer_HandleDashboard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dashboardFile := createTestTemplate(t, "dashboard.html", "<html><body>dashboard</body></html>")

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(dashboardFile)

	s.engine.GET("/dashboard", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardData: &DashboardData{TotalProjects: 1, TotalTokens: 2, ActiveTokens: 1, ExpiredTokens: 0, TotalRequests: 10, RequestsToday: 5, RequestsThisWeek: 7}}
		c.Set("apiClient", client)
		s.handleDashboard(c)
	})

	req, _ := http.NewRequest("GET", "/dashboard", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestServer_HandleDashboard_Error(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dashboardFile := createTestTemplate(t, "dashboard.html", "<html><body>dashboard</body></html>")

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(dashboardFile)

	s.engine.GET("/dashboard", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: errFake}
		c.Set("apiClient", client)
		s.handleDashboard(c)
	})

	req, _ := http.NewRequest("GET", "/dashboard", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 for dashboard error, got %d", w.Code)
	}
}

func TestServer_HandleProjectsList(t *testing.T) {
	gin.SetMode(gin.TestMode)
	projectsFile := createTestTemplate(t, "projects/list.html", "<html><body>projects</body></html>")

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(projectsFile)

	s.engine.GET("/projects", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleProjectsList(c)
	})

	req, _ := http.NewRequest("GET", "/projects", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestServer_HandleProjectsList_Error(t *testing.T) {
	gin.SetMode(gin.TestMode)
	projectsFile := createTestTemplate(t, "projects/list.html", "<html><body>projects</body></html>")

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(projectsFile)

	s.engine.GET("/projects", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: errFake}
		c.Set("apiClient", client)
		s.handleProjectsList(c)
	})

	req, _ := http.NewRequest("GET", "/projects", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 for projects list error, got %d", w.Code)
	}
}

func TestServer_HandleTokensList(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokensFile := filepath.Join(testTemplateDir(), "tokens", "list.html")
	_ = os.WriteFile(tokensFile, []byte("<html><body>tokens</body></html>"), 0644)
	defer func() {
		err := os.Remove(tokensFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", tokensFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "tokens", "list.html"))

	s.engine.GET("/tokens", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleTokensList(c)
	})

	req, _ := http.NewRequest("GET", "/tokens", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestServer_HandleTokensList_Error(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokensFile := filepath.Join(testTemplateDir(), "tokens", "list.html")
	_ = os.WriteFile(tokensFile, []byte("<html><body>tokens</body></html>"), 0644)
	defer func() {
		err := os.Remove(tokensFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", tokensFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "tokens", "list.html"))

	s.engine.GET("/tokens", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: errFake}
		c.Set("apiClient", client)
		s.handleTokensList(c)
	})

	req, _ := http.NewRequest("GET", "/tokens", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 for tokens list error, got %d", w.Code)
	}
}

type projectsErrorClient struct{ mockAPIClient }

func (p *projectsErrorClient) GetProjects(ctx context.Context, page, pageSize int) ([]Project, *Pagination, error) {
	return nil, nil, errFake
}

func TestServer_HandleTokensList_ProjectsFetchError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokensFile := filepath.Join(testTemplateDir(), "tokens", "list.html")
	_ = os.WriteFile(tokensFile, []byte("<html><body>tokens</body></html>"), 0644)
	defer func() { _ = os.Remove(tokensFile) }()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "tokens", "list.html"))

	s.engine.GET("/tokens", func(c *gin.Context) {
		// tokens succeed, projects fail
		var client APIClientInterface = &projectsErrorClient{}
		c.Set("apiClient", client)
		s.handleTokensList(c)
	})

	req, _ := http.NewRequest("GET", "/tokens", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 when projects fetch fails, got %d", w.Code)
	}
}

func TestServer_HandleTokensNew(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokensFile := filepath.Join(testTemplateDir(), "tokens", "new.html")
	_ = os.WriteFile(tokensFile, []byte("<html><body>tokens new</body></html>"), 0644)
	defer func() {
		err := os.Remove(tokensFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", tokensFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "tokens", "*.html"))

	s.engine.GET("/tokens/new", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleTokensNew(c)
	})

	req, _ := http.NewRequest("GET", "/tokens/new", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestServer_HandleTokensCreate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokensFile := filepath.Join(testTemplateDir(), "tokens", "new.html")
	_ = os.WriteFile(tokensFile, []byte("<html><body>tokens new</body></html>"), 0644)
	defer func() {
		err := os.Remove(tokensFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", tokensFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "tokens", "*.html"))

	client := &mockAPIClient{}
	s.engine.POST("/tokens", func(c *gin.Context) {
		c.Set("apiClient", client)
		s.handleTokensCreate(c)
	})

	form := strings.NewReader("project_id=1&duration_minutes=1440&max_requests=25")
	req, _ := http.NewRequest("POST", "/tokens", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}

	if client.LastCreateMaxRequests == nil || *client.LastCreateMaxRequests != 25 {
		t.Fatalf("expected max_requests to be forwarded, got %v", client.LastCreateMaxRequests)
	}
}

func TestServer_HandleTokensCreate_AllowsBlankMaxRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokensFile := filepath.Join(testTemplateDir(), "tokens", "new.html")
	_ = os.WriteFile(tokensFile, []byte("<html><body>tokens new</body></html>"), 0644)
	defer func() {
		if err := os.Remove(tokensFile); err != nil {
			t.Errorf("failed to remove %s: %v", tokensFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "tokens", "*.html"))

	client := &mockAPIClient{}
	s.engine.POST("/tokens", func(c *gin.Context) {
		c.Set("apiClient", client)
		s.handleTokensCreate(c)
	})

	form := strings.NewReader("project_id=1&duration_minutes=1440&max_requests=")
	req, _ := http.NewRequest("POST", "/tokens", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if client.LastCreateMaxRequests != nil {
		t.Fatalf("expected max_requests to be omitted (nil), got %v", client.LastCreateMaxRequests)
	}
}

func TestServer_HandleTokensCreate_Errors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokensFile := filepath.Join(testTemplateDir(), "tokens", "new.html")
	_ = os.WriteFile(tokensFile, []byte("<html><body>tokens new</body></html>"), 0644)
	defer func() {
		err := os.Remove(tokensFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", tokensFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "tokens", "*.html"))

	s.engine.POST("/tokens", func(c *gin.Context) {
		client := &mockAPIClient{DashboardErr: errFake}
		c.Set("apiClient", client)
		s.handleTokensCreate(c)
	})

	form := strings.NewReader("") // missing fields
	req, _ := http.NewRequest("POST", "/tokens", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing fields, got %d", w.Code)
	}
}

func TestServer_HandleTokensCreate_APIError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokensFile := filepath.Join(testTemplateDir(), "tokens", "new.html")
	_ = os.WriteFile(tokensFile, []byte("<html><body>tokens new</body></html>"), 0644)
	defer func() {
		if err := os.Remove(tokensFile); err != nil {
			t.Errorf("failed to remove %s: %v", tokensFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "tokens", "*.html"))

	// Bind succeeds, but API returns error → expect 500 branch
	s.engine.POST("/tokens", func(c *gin.Context) {
		client := &mockAPIClient{DashboardErr: errFake}
		c.Set("apiClient", client)
		s.handleTokensCreate(c)
	})

	form := strings.NewReader("project_id=1&duration_minutes=60")
	req, _ := http.NewRequest("POST", "/tokens", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 for API error after valid bind, got %d", w.Code)
	}
}

func TestServer_HandleProjectsShow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	projectsShowFile := filepath.Join(testTemplateDir(), "projects-show.html")
	_ = os.WriteFile(projectsShowFile, []byte("<html><body>projects show</body></html>"), 0644)
	defer func() {
		err := os.Remove(projectsShowFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", projectsShowFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "projects-show.html"))

	s.engine.GET("/projects/:id", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleProjectsShow(c)
	})

	req, _ := http.NewRequest("GET", "/projects/1", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestServer_HandleProjectsEdit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	projectsEditFile := filepath.Join(testTemplateDir(), "projects-edit.html")
	_ = os.WriteFile(projectsEditFile, []byte("<html><body>projects edit</body></html>"), 0644)
	defer func() {
		err := os.Remove(projectsEditFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", projectsEditFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "projects-edit.html"))

	s.engine.GET("/projects/:id/edit", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleProjectsEdit(c)
	})

	req, _ := http.NewRequest("GET", "/projects/1/edit", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestServer_HandleProjectsUpdate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	projectsEditFile := filepath.Join(testTemplateDir(), "projects-edit.html")
	_ = os.WriteFile(projectsEditFile, []byte("<html><body>projects edit</body></html>"), 0644)
	defer func() {
		err := os.Remove(projectsEditFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", projectsEditFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "projects-edit.html"))

	s.engine.PUT("/projects/:id", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleProjectsUpdate(c)
	})

	form := strings.NewReader("name=Updated+Project&api_key=key-1234")
	req, _ := http.NewRequest("PUT", "/projects/1", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusSeeOther {
		t.Errorf("expected 303, got %d", w.Code)
	}
}

func TestServer_HandleProjectsUpdate_Errors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	projectsEditFile := filepath.Join(testTemplateDir(), "projects-edit.html")
	_ = os.WriteFile(projectsEditFile, []byte("<html><body>projects edit</body></html>"), 0644)
	defer func() {
		err := os.Remove(projectsEditFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", projectsEditFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "projects-edit.html"))

	s.engine.PUT("/projects/:id", func(c *gin.Context) {
		client := &mockAPIClient{DashboardErr: errFake}
		c.Set("apiClient", client)
		s.handleProjectsUpdate(c)
	})

	form := strings.NewReader("") // missing fields
	req, _ := http.NewRequest("PUT", "/projects/1", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing fields, got %d", w.Code)
	}

	form2 := strings.NewReader("name=Updated&api_key=key-1234")
	req2, _ := http.NewRequest("PUT", "/projects/1", form2)
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w2 := httptest.NewRecorder()
	s.engine.ServeHTTP(w2, req2)
	if w2.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 for API error, got %d", w2.Code)
	}
}

func TestServer_HandleProjectsDelete(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.DELETE("/projects/:id", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleProjectsDelete(c)
	})

	req, _ := http.NewRequest("DELETE", "/projects/1", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusSeeOther {
		t.Errorf("expected 303, got %d", w.Code)
	}
}

func TestServer_HandleProjectsDelete_Errors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})

	s.engine.DELETE("/projects/:id", func(c *gin.Context) {
		client := &mockAPIClient{DashboardErr: errFake}
		c.Set("apiClient", client)
		s.handleProjectsDelete(c)
	})

	req, _ := http.NewRequest("DELETE", "/projects/1", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 for API error, got %d", w.Code)
	}
}

func TestServer_HandleTokensShow(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Create temporary template directory
	tmpDir := t.TempDir()
	templateDir := filepath.Join(tmpDir, "templates")
	err := os.MkdirAll(templateDir, 0755)
	require.NoError(t, err)

	// Create error.html template
	errorTemplate := `<html><body>Error: {{.error}}</body></html>`
	err = os.WriteFile(filepath.Join(templateDir, "error.html"), []byte(errorTemplate), 0644)
	require.NoError(t, err)

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(templateDir, "*.html"))

	// Mock API client that returns an error to trigger error handling
	mockClient := &mockAPIClient{DashboardErr: fmt.Errorf("token not found")}

	s.engine.GET("/tokens/:token", func(c *gin.Context) {
		c.Set("apiClient", mockClient)
		s.handleTokensShow(c)
	})

	req, _ := http.NewRequest("GET", "/tokens/abc123", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	// Should return 500 Internal Server Error since GetToken failed
	if w.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", w.Code)
	}
}

func TestServer_HandleProjectsNew(t *testing.T) {
	gin.SetMode(gin.TestMode)
	projectsNewFile := filepath.Join(testTemplateDir(), "projects-new.html")
	_ = os.WriteFile(projectsNewFile, []byte("<html><body>projects new</body></html>"), 0644)
	defer func() {
		err := os.Remove(projectsNewFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", projectsNewFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "projects-new.html"))

	s.engine.GET("/projects/new", func(c *gin.Context) {
		s.handleProjectsNew(c)
	})

	req, _ := http.NewRequest("GET", "/projects/new", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestServer_HandleProjectsCreate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	projectsNewFile := filepath.Join(testTemplateDir(), "projects-new.html")
	_ = os.WriteFile(projectsNewFile, []byte("<html><body>projects new</body></html>"), 0644)
	defer func() {
		err := os.Remove(projectsNewFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", projectsNewFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "projects-new.html"))

	s.engine.POST("/projects", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleProjectsCreate(c)
	})

	form := strings.NewReader("name=New+Project&api_key=key-1234")
	req, _ := http.NewRequest("POST", "/projects", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusSeeOther {
		t.Errorf("expected 303, got %d", w.Code)
	}
}

func TestServer_HandleProjectsCreate_APIError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	projectsNewFile := filepath.Join(testTemplateDir(), "projects-new.html")
	_ = os.WriteFile(projectsNewFile, []byte("<html><body>projects new</body></html>"), 0644)
	defer func() {
		err := os.Remove(projectsNewFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", projectsNewFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "projects-new.html"))

	s.engine.POST("/projects", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: errFake}
		c.Set("apiClient", client)
		s.handleProjectsCreate(c)
	})

	form := strings.NewReader("name=Test+Project&api_key=key-1234")
	req, _ := http.NewRequest("POST", "/projects", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 for API error, got %d", w.Code)
	}
}

func TestServer_HandleProjectsShow_NotFound(t *testing.T) {
	gin.SetMode(gin.TestMode)
	projectsShowFile := filepath.Join(testTemplateDir(), "projects-show.html")
	_ = os.WriteFile(projectsShowFile, []byte("<html><body>projects show</body></html>"), 0644)
	defer func() {
		err := os.Remove(projectsShowFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", projectsShowFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "projects-show.html"))

	s.engine.GET("/projects/:id", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: errors.New("API error (404): not found")}
		c.Set("apiClient", client)
		s.handleProjectsShow(c)
	})

	req, _ := http.NewRequest("GET", "/projects/1", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404 for not found, got %d", w.Code)
	}
}

func TestServer_HandleProjectsEdit_NotFound(t *testing.T) {
	gin.SetMode(gin.TestMode)
	projectsEditFile := filepath.Join(testTemplateDir(), "projects-edit.html")
	_ = os.WriteFile(projectsEditFile, []byte("<html><body>projects edit</body></html>"), 0644)
	defer func() {
		err := os.Remove(projectsEditFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", projectsEditFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "projects-edit.html"))

	s.engine.GET("/projects/:id/edit", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: errors.New("API error (404): not found")}
		c.Set("apiClient", client)
		s.handleProjectsEdit(c)
	})

	req, _ := http.NewRequest("GET", "/projects/1/edit", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404 for not found, got %d", w.Code)
	}
}

func TestServer_HandleProjectsNew_Error(t *testing.T) {
	// This handler does not have an error branch in the current implementation
	// so this test is a placeholder for future error handling
}

func TestServer_HandleTokensNew_Error(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokensFile := filepath.Join(testTemplateDir(), "tokens", "new.html")
	_ = os.WriteFile(tokensFile, []byte("<html><body>tokens new</body></html>"), 0644)
	defer func() {
		err := os.Remove(tokensFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", tokensFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "tokens", "new.html"))

	s.engine.GET("/tokens/new", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: errFake}
		c.Set("apiClient", client)
		s.handleTokensNew(c)
	})

	req, _ := http.NewRequest("GET", "/tokens/new", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 for API error, got %d", w.Code)
	}
}

func TestServer_HandleTokensShow_Success(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// Prepare templates
	tokensDir := filepath.Join(testTemplateDir(), "tokens")
	_ = os.MkdirAll(tokensDir, 0755)
	showTpl := filepath.Join(tokensDir, "show.html")
	if err := os.WriteFile(showTpl, []byte("<html><body>show</body></html>"), 0644); err != nil {
		t.Fatalf("write show.html: %v", err)
	}
	defer func() { _ = os.Remove(showTpl) }()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "tokens", "*.html"))

	s.engine.GET("/tokens/:token", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleTokensShow(c)
	})

	w := httptest.NewRecorder()
	r, _ := http.NewRequest("GET", "/tokens/tok-1", nil)
	s.engine.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestServer_HandleProjectsPostOverride(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// error.html template for bad request branches
	errTpl := filepath.Join(testTemplateDir(), "error.html")
	if err := os.WriteFile(errTpl, []byte("<html><body>error</body></html>"), 0644); err != nil {
		t.Fatalf("write error.html: %v", err)
	}
	defer func() { _ = os.Remove(errTpl) }()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "*.html"))

	// Wire POST route to post-override handler
	s.engine.POST("/projects/:id", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleProjectsPostOverride(c)
	})

	// 1) PUT override → delegates to update → 303
	form := strings.NewReader("_method=PUT&name=Proj&api_key=sk-test")
	w := httptest.NewRecorder()
	r, _ := http.NewRequest("POST", "/projects/p1", form)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s.engine.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("projects POST override PUT expected 303, got %d", w.Code)
	}

	// 2) DELETE override → delegates to delete → 303
	form2 := strings.NewReader("_method=DELETE")
	w2 := httptest.NewRecorder()
	r2, _ := http.NewRequest("POST", "/projects/p1", form2)
	r2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s.engine.ServeHTTP(w2, r2)
	if w2.Code != http.StatusSeeOther {
		t.Fatalf("projects POST override DELETE expected 303, got %d", w2.Code)
	}

	// 3) Unsupported override → 400
	form3 := strings.NewReader("_method=PATCH")
	w3 := httptest.NewRecorder()
	r3, _ := http.NewRequest("POST", "/projects/p1", form3)
	r3.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s.engine.ServeHTTP(w3, r3)
	if w3.Code != http.StatusBadRequest {
		t.Fatalf("projects POST override unsupported expected 400, got %d", w3.Code)
	}
}

func TestServer_HandleTokensPostOverride(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// error.html template for bad request branches
	errTpl := filepath.Join(testTemplateDir(), "error.html")
	if err := os.WriteFile(errTpl, []byte("<html><body>error</body></html>"), 0644); err != nil {
		t.Fatalf("write error.html: %v", err)
	}
	defer func() { _ = os.Remove(errTpl) }()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "*.html"))

	// Wire POST route to post-override handler
	s.engine.POST("/tokens/:token", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleTokensPostOverride(c)
	})

	// 1) PUT override → delegates to update → 303
	form := strings.NewReader("_method=PUT&is_active=true&max_requests=10")
	w := httptest.NewRecorder()
	r, _ := http.NewRequest("POST", "/tokens/tok-1", form)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s.engine.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("tokens POST override PUT expected 303, got %d", w.Code)
	}

	// 2) DELETE override → delegates to revoke → 303
	form2 := strings.NewReader("_method=DELETE")
	w2 := httptest.NewRecorder()
	r2, _ := http.NewRequest("POST", "/tokens/tok-2", form2)
	r2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s.engine.ServeHTTP(w2, r2)
	if w2.Code != http.StatusSeeOther {
		t.Fatalf("tokens POST override DELETE expected 303, got %d", w2.Code)
	}

	// 3) Unsupported override → 400
	form3 := strings.NewReader("_method=PATCH")
	w3 := httptest.NewRecorder()
	r3, _ := http.NewRequest("POST", "/tokens/tok-3", form3)
	r3.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s.engine.ServeHTTP(w3, r3)
	if w3.Code != http.StatusBadRequest {
		t.Fatalf("tokens POST override unsupported expected 400, got %d", w3.Code)
	}
}

func TestServer_HandleTokensShow_NotFoundBranch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	errTpl := filepath.Join(testTemplateDir(), "error.html")
	_ = os.WriteFile(errTpl, []byte("<html><body>error</body></html>"), 0644)
	defer func() { _ = os.Remove(errTpl) }()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "*.html"))

	s.engine.GET("/tokens/:token", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: errors.New("API error (404): not found")}
		c.Set("apiClient", client)
		s.handleTokensShow(c)
	})

	w := httptest.NewRecorder()
	r, _ := http.NewRequest("GET", "/tokens/missing", nil)
	s.engine.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}
}

func TestServer_HandleProjectsBulkRevoke_NotFound(t *testing.T) {
	gin.SetMode(gin.TestMode)
	errTpl := filepath.Join(testTemplateDir(), "error.html")
	_ = os.WriteFile(errTpl, []byte("<html><body>error</body></html>"), 0644)
	defer func() { _ = os.Remove(errTpl) }()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "*.html"))

	s.engine.POST("/projects/:id/revoke-tokens", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: errors.New("API error (404): not found")}
		c.Set("apiClient", client)
		s.handleProjectsBulkRevoke(c)
	})

	w := httptest.NewRecorder()
	r, _ := http.NewRequest("POST", "/projects/missing/revoke-tokens", nil)
	s.engine.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}
}

func TestServer_HandleTokensUpdate_BadRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// Need an error.html template for 400 path
	errTpl := filepath.Join(testTemplateDir(), "error.html")
	if err := os.WriteFile(errTpl, []byte("<html><body>error</body></html>"), 0644); err != nil {
		t.Fatalf("write error.html: %v", err)
	}
	defer func() { _ = os.Remove(errTpl) }()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "*.html"))
	s.engine.PUT("/tokens/:token", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleTokensUpdate(c)
	})

	// Invalid max_requests causes ShouldBind to fail → 400
	form := strings.NewReader("max_requests=notanumber")
	w := httptest.NewRecorder()
	r, _ := http.NewRequest("PUT", "/tokens/tok-1", form)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s.engine.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestServer_HandleTokensUpdate_AllowsEmptyMaxRequests_Unlimited(t *testing.T) {
	gin.SetMode(gin.TestMode)
	errTpl := filepath.Join(testTemplateDir(), "error.html")
	if err := os.WriteFile(errTpl, []byte("<html><body>error</body></html>"), 0644); err != nil {
		t.Fatalf("write error.html: %v", err)
	}
	defer func() { _ = os.Remove(errTpl) }()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "*.html"))

	client := &mockAPIClient{}
	s.engine.PUT("/tokens/:token", func(c *gin.Context) {
		c.Set("apiClient", client)
		s.handleTokensUpdate(c)
	})

	form := strings.NewReader("max_requests=")
	w := httptest.NewRecorder()
	r, _ := http.NewRequest("PUT", "/tokens/tok-1", form)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s.engine.ServeHTTP(w, r)

	if w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d", w.Code)
	}
	if client.LastUpdateMaxRequests == nil || *client.LastUpdateMaxRequests != 0 {
		t.Fatalf("expected max_requests=0 sentinel for unlimited, got %v", client.LastUpdateMaxRequests)
	}
}

func TestServer_TokenEditForm_SendsOnlyChangedStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tests := []struct {
		name, form string
		want       *bool
	}{
		{"unchanged checked box", "was_active=true&is_active=true", nil},
		{"unchanged clear box", "was_active=false", nil},
		{"cleared box", "was_active=true", new(false)},
		{"checked box", "was_active=false&is_active=true", new(true)},
		{"Reactivate button without was_active", "is_active=true", new(true)},
		{"no was_active and no box", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &mockAPIClient{}
			s := &Server{engine: gin.New()}
			s.engine.POST("/tokens/:token", func(c *gin.Context) {
				c.Set("apiClient", APIClientInterface(client))
				s.handleTokensPostOverride(c)
			})
			r := httptest.NewRequest(http.MethodPost, "/tokens/tok-1", strings.NewReader("_method=PUT&max_requests=7&"+tt.form))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			s.engine.ServeHTTP(w, r)

			if w.Code != http.StatusSeeOther {
				t.Fatalf("expected 303, got %d", w.Code)
			}
			assert.Equal(t, tt.want, client.LastUpdateIsActive)
			assert.Equal(t, new(7), client.LastUpdateMaxRequests)
		})
	}
}

func TestServer_TokenUpdate_SendsOnlyChangedLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name, form, want string // want is the body of the PATCH request, empty for no request.
	}{
		{"Reactivate button", "is_active=true", `{"is_active":true}`},
		{"unchanged limit and changed status", "was_active=true&was_max_requests=10&max_requests=10", `{"is_active":false}`},
		{"unchanged empty limit and changed status", "was_active=true&was_max_requests=&max_requests=", `{"is_active":false}`},
		{"changed limit", "was_active=false&was_max_requests=10&max_requests=20", `{"max_requests":20}`},
		{"cleared limit", "was_active=false&was_max_requests=10&max_requests=", `{"max_requests":0}`},
		{"new limit", "was_active=false&was_max_requests=&max_requests=5", `{"max_requests":5}`},
		{"no change", "was_active=false&was_max_requests=10&max_requests=10", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				got += strings.TrimSpace(string(body))
				_, _ = w.Write([]byte("{}"))
			}))
			defer api.Close()
			s := &Server{engine: gin.New()}
			s.engine.POST("/tokens/:token", func(c *gin.Context) {
				c.Set("apiClient", APIClientInterface(NewAPIClient(api.URL, "management-token")))
				s.handleTokensPostOverride(c)
			})
			r := httptest.NewRequest(http.MethodPost, "/tokens/tok-1", strings.NewReader("_method=PUT&"+tt.form))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			s.engine.ServeHTTP(w, r)

			assert.Equal(t, http.StatusSeeOther, w.Code)
			assert.Equal(t, "/tokens/tok-1", w.Header().Get("Location"))
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestServer_ProjectEditForm_SendsOnlyChangedStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name, form string
		want       *bool
	}{
		{"unchanged checked box", "was_active=true&is_active=false&is_active=true", nil},
		{"unchanged clear box", "was_active=false&is_active=false", nil},
		{"cleared box", "was_active=true&is_active=false", new(false)},
		{"checked box", "was_active=false&is_active=false&is_active=true", new(true)},
		{"form without was_active", "is_active=false", new(false)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := &mockAPIClient{}
			s := &Server{engine: gin.New()}
			s.engine.POST("/projects/:id", func(c *gin.Context) {
				c.Set("apiClient", APIClientInterface(client))
				s.handleProjectsPostOverride(c)
			})
			r := httptest.NewRequest(http.MethodPost, "/projects/1", strings.NewReader("_method=PUT&name=new&"+tt.form))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			s.engine.ServeHTTP(w, r)

			assert.Equal(t, http.StatusSeeOther, w.Code)
			assert.Equal(t, tt.want, client.LastUpdateIsActive)
		})
	}
}

func TestServer_TokenAndProjectHandlers_MissingParams(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// error.html template for 400s
	errTpl := filepath.Join(testTemplateDir(), "error.html")
	if err := os.WriteFile(errTpl, []byte("<html><body>error</body></html>"), 0644); err != nil {
		t.Fatalf("write error.html: %v", err)
	}
	defer func() { _ = os.Remove(errTpl) }()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "*.html"))

	s.engine.GET("/tokens/:token", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		// Simulate missing param by overriding param in context (empty)
		c.Params = []gin.Param{{Key: "token", Value: ""}}
		s.handleTokensShow(c)
	})
	s.engine.GET("/tokens/:token/edit", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		// Simulate missing param by overriding param in context (empty)
		c.Params = []gin.Param{{Key: "token", Value: ""}}
		s.handleTokensEdit(c)
	})
	s.engine.PUT("/tokens/:token", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		c.Params = []gin.Param{{Key: "token", Value: ""}}
		s.handleTokensUpdate(c)
	})
	s.engine.DELETE("/tokens/:token", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		c.Params = []gin.Param{{Key: "token", Value: ""}}
		s.handleTokensRevoke(c)
	})
	s.engine.POST("/projects/:id/revoke-tokens", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		c.Params = []gin.Param{{Key: "id", Value: ""}}
		s.handleProjectsBulkRevoke(c)
	})

	// show missing token
	w0 := httptest.NewRecorder()
	r0, _ := http.NewRequest("GET", "/tokens/any", nil)
	s.engine.ServeHTTP(w0, r0)
	if w0.Code != http.StatusBadRequest {
		t.Fatalf("show missing token expected 400, got %d", w0.Code)
	}

	// edit missing token
	w := httptest.NewRecorder()
	r, _ := http.NewRequest("GET", "/tokens/any/edit", nil)
	s.engine.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("edit missing token expected 400, got %d", w.Code)
	}

	// update missing token
	w2 := httptest.NewRecorder()
	form := strings.NewReader("")
	r2, _ := http.NewRequest("PUT", "/tokens/any", form)
	r2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s.engine.ServeHTTP(w2, r2)
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("update missing token expected 400, got %d", w2.Code)
	}

	// revoke missing token
	w3 := httptest.NewRecorder()
	r3, _ := http.NewRequest("DELETE", "/tokens/any", nil)
	s.engine.ServeHTTP(w3, r3)
	if w3.Code != http.StatusBadRequest {
		t.Fatalf("revoke missing token expected 400, got %d", w3.Code)
	}

	// bulk revoke missing project id
	w4 := httptest.NewRecorder()
	r4, _ := http.NewRequest("POST", "/projects/any/revoke-tokens", nil)
	s.engine.ServeHTTP(w4, r4)
	if w4.Code != http.StatusBadRequest {
		t.Fatalf("bulk revoke missing project expected 400, got %d", w4.Code)
	}
}

func TestServer_HandleAuditList(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// minimal templates
	_ = os.MkdirAll(filepath.Join(testTemplateDir(), "audit"), 0755)
	_ = os.WriteFile(filepath.Join(testTemplateDir(), "audit", "list.html"), []byte("<html><body>audit list</body></html>"), 0644)
	t.Cleanup(func() { _ = os.Remove(filepath.Join(testTemplateDir(), "audit", "list.html")) })

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "audit", "*.html"))

	var capClient *capturingAuditClient
	s.engine.GET("/audit", func(c *gin.Context) {
		capClient = &capturingAuditClient{}
		var client APIClientInterface = capClient
		c.Set("apiClient", client)
		s.handleAuditList(c)
	})

	req, _ := http.NewRequest("GET", "/audit", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	// With search param: ensure it is forwarded to API client
	req2, _ := http.NewRequest("GET", "/audit?search=req-123", nil)
	w2 := httptest.NewRecorder()
	s.engine.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200 with search, got %d", w2.Code)
	}
	if capClient == nil || capClient.lastFilters == nil || capClient.lastFilters["search"] != "req-123" {
		t.Fatalf("expected search filter to be forwarded, got %#v", capClient)
	}
}

func TestServer_HandleAuditList_Error(t *testing.T) {
	gin.SetMode(gin.TestMode)
	_ = os.MkdirAll(filepath.Join(testTemplateDir(), "audit"), 0755)
	_ = os.WriteFile(filepath.Join(testTemplateDir(), "audit", "list.html"), []byte("<html><body>audit list</body></html>"), 0644)
	t.Cleanup(func() { _ = os.Remove(filepath.Join(testTemplateDir(), "audit", "list.html")) })

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "audit", "*.html"))

	s.engine.GET("/audit", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: errFake}
		c.Set("apiClient", client)
		s.handleAuditList(c)
	})

	req, _ := http.NewRequest("GET", "/audit", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", w.Code)
	}
}

func TestServer_HandleAuditList_WithFilters(t *testing.T) {
	gin.SetMode(gin.TestMode)
	_ = os.MkdirAll(filepath.Join(testTemplateDir(), "audit"), 0755)
	_ = os.WriteFile(filepath.Join(testTemplateDir(), "audit", "list.html"), []byte("<html><body>audit list</body></html>"), 0644)
	t.Cleanup(func() { _ = os.Remove(filepath.Join(testTemplateDir(), "audit", "list.html")) })

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "audit", "*.html"))

	cap := &capturingAuditClient{}
	s.engine.GET("/audit", func(c *gin.Context) {
		c.Set("apiClient", APIClientInterface(cap))
		s.handleAuditList(c)
	})

	// Build a query exercising most filters
	req, _ := http.NewRequest("GET", "/audit?action=proxy_request&outcome=success&project_id=p1&actor=alice&client_ip=1.2.3.4&request_id=req-1&method=GET&path=/v1/chat&search=foo&start_time=2024-01-01T00:00:00Z&end_time=2024-01-02T00:00:00Z&page=2&page_size=10", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if cap.lastFilters == nil || cap.lastFilters["action"] != "proxy_request" || cap.lastFilters["outcome"] != "success" || cap.lastFilters["project_id"] != "p1" || cap.lastFilters["search"] != "foo" {
		t.Fatalf("filters not forwarded as expected: %#v", cap.lastFilters)
	}
}

func TestServer_HandleAuditShow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	_ = os.MkdirAll(filepath.Join(testTemplateDir(), "audit"), 0755)
	_ = os.WriteFile(filepath.Join(testTemplateDir(), "audit", "show.html"), []byte("<html><body>audit show</body></html>"), 0644)
	t.Cleanup(func() { _ = os.Remove(filepath.Join(testTemplateDir(), "audit", "show.html")) })

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "audit", "*.html"))

	s.engine.GET("/audit/:id", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleAuditShow(c)
	})

	req, _ := http.NewRequest("GET", "/audit/evt-1", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestServer_HandleAuditShow_Error(t *testing.T) {
	gin.SetMode(gin.TestMode)
	_ = os.MkdirAll(filepath.Join(testTemplateDir(), "audit"), 0755)
	_ = os.WriteFile(filepath.Join(testTemplateDir(), "audit", "show.html"), []byte("<html><body>audit show</body></html>"), 0644)
	t.Cleanup(func() { _ = os.Remove(filepath.Join(testTemplateDir(), "audit", "show.html")) })

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "audit", "*.html"))

	s.engine.GET("/audit/:id", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: errors.New("not found")}
		c.Set("apiClient", client)
		s.handleAuditShow(c)
	})

	req, _ := http.NewRequest("GET", "/audit/missing", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}
}

func Test_parsePositiveInt(t *testing.T) {
	tests := []struct {
		input   string
		want    int
		wantErr bool
	}{
		{"42", 42, false},
		{"0", 0, false},
		{"-1", -1, false}, // negative returns -1, not 0
		{"abc", 0, true},
		{"", 0, true},
	}
	for _, tt := range tests {
		got, err := parsePositiveInt(tt.input)
		if (err != nil) != tt.wantErr {
			t.Errorf("parsePositiveInt(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
		}
		if got != tt.want {
			t.Errorf("parsePositiveInt(%q) = %d, want %d", tt.input, got, tt.want)
		}
	}
}

func Test_getPageFromQuery_and_getPageSizeFromQuery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tests := []struct {
		query       string
		pageKey     string
		pageSizeKey string
		wantPage    int
		wantSize    int
	}{
		{"page=3&size=20", "page", "size", 3, 20},
		{"page=abc&size=xyz", "page", "size", 1, 10},
		{"page=0&size=0", "page", "size", 1, 10},
		{"", "page", "size", 1, 10},
		{"page=5", "page", "size", 5, 10},
		{"size=50", "page", "size", 1, 50},
		{"size=200", "page", "size", 1, 10}, // size > 100 capped
	}
	for _, tt := range tests {
		r, _ := http.NewRequest("GET", "/?"+tt.query, nil)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = r
		page := getPageFromQuery(c, 1)
		size := getPageSizeFromQuery(c, 10)
		if page != tt.wantPage {
			t.Errorf("getPageFromQuery(%q) = %d, want %d", tt.query, page, tt.wantPage)
		}
		if size != tt.wantSize {
			t.Errorf("getPageSizeFromQuery(%q) = %d, want %d", tt.query, size, tt.wantSize)
		}
	}
}

func TestServer_templateFuncs(t *testing.T) {
	s := &Server{}
	funcs := s.templateFuncs()

	if got := funcs["add"].(func(int, int) int)(2, 3); got != 5 {
		t.Errorf("add(2,3) = %d, want 5", got)
	}
	if got := funcs["sub"].(func(int, int) int)(5, 3); got != 2 {
		t.Errorf("sub(5,3) = %d, want 2", got)
	}
	if got := funcs["inc"].(func(int) int)(7); got != 8 {
		t.Errorf("inc(7) = %d, want 8", got)
	}
	if got := funcs["dec"].(func(int) int)(7); got != 6 {
		t.Errorf("dec(7) = %d, want 6", got)
	}
	seq := funcs["seq"].(func(int, int) []int)(2, 4)
	if len(seq) != 3 || seq[0] != 2 || seq[2] != 4 {
		t.Errorf("seq(2,4) = %v, want [2 3 4]", seq)
	}
	if now := funcs["now"].(func() time.Time)(); now.IsZero() {
		t.Error("now() returned zero time")
	}
	if !funcs["eq"].(func(any, any) bool)(1, 1) {
		t.Error("eq(1,1) = false, want true")
	}
	if funcs["ne"].(func(any, any) bool)(1, 1) {
		t.Error("ne(1,1) = true, want false")
	}
	if !funcs["lt"].(func(any, any) bool)(1, 2) {
		t.Error("lt(1,2) = false, want true")
	}
	if !funcs["gt"].(func(any, any) bool)(2, 1) {
		t.Error("gt(2,1) = false, want true")
	}
	if !funcs["le"].(func(any, any) bool)(2, 2) {
		t.Error("le(2,2) = false, want true")
	}
	if !funcs["ge"].(func(any, any) bool)(2, 2) {
		t.Error("ge(2,2) = false, want true")
	}
	if !funcs["and"].(func(bool, bool) bool)(true, true) {
		t.Error("and(true,true) = false, want true")
	}
	if funcs["or"].(func(bool, bool) bool)(false, false) {
		t.Error("or(false,false) = true, want false")
	}
	if !funcs["not"].(func(bool) bool)(false) {
		t.Error("not(false) = false, want true")
	}
	if got := funcs["formatMaxRequests"].(func(*int) string)(nil); got != "∞" {
		t.Errorf("formatMaxRequests(nil) = %q, want ∞", got)
	}
	max := 100
	if got := funcs["formatMaxRequests"].(func(*int) string)(&max); got != "100" {
		t.Errorf("formatMaxRequests(100) = %q, want 100", got)
	}
	zero := 0
	if got := funcs["formatMaxRequests"].(func(*int) string)(&zero); got != "∞" {
		t.Errorf("formatMaxRequests(0) = %q, want ∞", got)
	}
	if got := funcs["obfuscateAPIKey"].(func(string) string)("sk-1234567890abcdef"); !strings.HasPrefix(got, "sk-1234") {
		t.Errorf("obfuscateAPIKey() = %q, want prefix sk-1234", got)
	}
	if got := funcs["obfuscateToken"].(func(string) string)("tok-12345678"); !strings.HasPrefix(got, "tok-") {
		t.Errorf("obfuscateToken() = %q, want prefix tok-", got)
	}
}

func Test_getFormFieldNames(t *testing.T) {
	form := map[string][]string{
		"field1": {"value1"},
		"field2": {"value2"},
		"Field3": {"true"},
	}
	fields := getFormFieldNames(form)
	if len(fields) != 3 {
		t.Errorf("expected 3 fields, got %d", len(fields))
	}
	found := map[string]bool{"field1": false, "field2": false, "Field3": false}
	for _, f := range fields {
		if _, ok := found[f]; ok {
			found[f] = true
		}
	}
	for k, v := range found {
		if !v {
			t.Errorf("missing field name: %s", k)
		}
	}
}

func TestServer_HandleLoginForm(t *testing.T) {
	gin.SetMode(gin.TestMode)
	loginFile := filepath.Join(testTemplateDir(), "login.html")
	_ = os.WriteFile(loginFile, []byte("<html><body>login</body></html>"), 0644)
	defer func() {
		err := os.Remove(loginFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", loginFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "login.html"))

	s.engine.GET("/auth/login", func(c *gin.Context) {
		s.handleLoginForm(c)
	})

	req, _ := http.NewRequest("GET", "/auth/login", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestServer_HandleLogout(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})

	s.engine.POST("/auth/logout", func(c *gin.Context) {
		s.handleLogout(c)
	})

	req, _ := http.NewRequest("POST", "/auth/logout", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusSeeOther {
		t.Errorf("expected 303, got %d", w.Code)
	}
}

func TestServer_HandleLogin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	loginFile := filepath.Join(testTemplateDir(), "login.html")
	_ = os.WriteFile(loginFile, []byte("<html><body>login</body></html>"), 0644)
	defer func() {
		err := os.Remove(loginFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", loginFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "login.html"))

	// Inject ValidateTokenWithAPI for test
	s.ValidateTokenWithAPI = func(_ context.Context, token string) bool {
		return token == "valid-token"
	}

	s.engine.POST("/auth/login", func(c *gin.Context) {
		s.handleLogin(c)
	})

	// Valid login
	form := strings.NewReader("management_token=valid-token")
	req, _ := http.NewRequest("POST", "/auth/login", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther {
		t.Errorf("expected 303 for valid login, got %d", w.Code)
	}

	// Valid login with trailing newline (common copy/paste issue)
	formTrim := strings.NewReader("management_token=valid-token%0A")
	reqTrim, _ := http.NewRequest("POST", "/auth/login", formTrim)
	reqTrim.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	wTrim := httptest.NewRecorder()
	s.engine.ServeHTTP(wTrim, reqTrim)
	if wTrim.Code != http.StatusSeeOther {
		t.Errorf("expected 303 for valid login with trailing newline, got %d", wTrim.Code)
	}

	// Missing token
	form2 := strings.NewReader("")
	req2, _ := http.NewRequest("POST", "/auth/login", form2)
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w2 := httptest.NewRecorder()
	s.engine.ServeHTTP(w2, req2)
	if w2.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing token, got %d", w2.Code)
	}

	// Invalid token
	form3 := strings.NewReader("management_token=invalid-token")
	req3, _ := http.NewRequest("POST", "/auth/login", form3)
	req3.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w3 := httptest.NewRecorder()
	s.engine.ServeHTTP(w3, req3)
	if w3.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 for invalid token, got %d", w3.Code)
	}
}

var errFake = &fakeError{"simulated API error"}

type fakeError struct{ msg string }

func (e *fakeError) Error() string { return e.msg }

func TestNewServer_ErrorCases(t *testing.T) {
	// Ensure at least one HTML file exists for the glob in root and subdir
	baseFile := filepath.Join(testTemplateDir(), "base.html")
	_ = os.WriteFile(baseFile, []byte("<html><body>base</body></html>"), 0644)
	defer func() {
		err := os.Remove(baseFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", baseFile, err)
		}
	}()
	tokensDir := filepath.Join(testTemplateDir(), "tokens")
	if err := os.MkdirAll(tokensDir, 0755); err != nil {
		t.Fatalf("failed to create dir %s: %v", tokensDir, err)
	}
	dummySubFile := filepath.Join(tokensDir, "new.html")
	_ = os.WriteFile(dummySubFile, []byte("<html><body>dummy</body></html>"), 0644)
	defer func() {
		err := os.Remove(dummySubFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", dummySubFile, err)
		}
	}()

	cfg := &config.Config{
		AdminUI: config.AdminUIConfig{
			APIBaseURL:      "http://localhost:1234",
			ManagementToken: "token",
			ListenAddr:      "",
			TemplateDir:     testTemplateDir(),
		},
		LogLevel: "info",
	}
	_, err := NewServer(cfg)
	if err != nil {
		t.Errorf("NewServer() with empty ListenAddr should not error, got %v", err)
	}

	cfg2 := &config.Config{
		AdminUI: config.AdminUIConfig{
			APIBaseURL:      "http://localhost:1234",
			ManagementToken: "",
			ListenAddr:      ":0",
			TemplateDir:     testTemplateDir(),
		},
		LogLevel: "info",
	}
	_, err2 := NewServer(cfg2)
	if err2 != nil {
		t.Errorf("NewServer() with empty ManagementToken should not error, got %v", err2)
	}
}

func TestServer_Start_Error(t *testing.T) {
	// Ensure at least one HTML file exists for the glob in root and subdir
	baseFile := filepath.Join(testTemplateDir(), "base.html")
	_ = os.WriteFile(baseFile, []byte("<html><body>base</body></html>"), 0644)
	defer func() {
		err := os.Remove(baseFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", baseFile, err)
		}
	}()
	tokensDir := filepath.Join(testTemplateDir(), "tokens")
	if err := os.MkdirAll(tokensDir, 0755); err != nil {
		t.Fatalf("failed to create dir %s: %v", tokensDir, err)
	}
	dummySubFile := filepath.Join(tokensDir, "new.html")
	_ = os.WriteFile(dummySubFile, []byte("<html><body>dummy</body></html>"), 0644)
	defer func() {
		err := os.Remove(dummySubFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", dummySubFile, err)
		}
	}()

	// Start with invalid address to force error
	cfg := &config.Config{
		AdminUI: config.AdminUIConfig{
			APIBaseURL:      "http://localhost:1234",
			ManagementToken: "token",
			ListenAddr:      "invalid:address",
			TemplateDir:     testTemplateDir(),
		},
		LogLevel: "info",
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	// Start should return error immediately
	err = srv.Start()
	if err == nil {
		t.Error("Start() with invalid address should return error")
	}
}

func TestServer_setupRoutes_Coverage(t *testing.T) {
	// Ensure at least one HTML file exists for the glob in root and subdir
	baseFile := filepath.Join(testTemplateDir(), "base.html")
	_ = os.WriteFile(baseFile, []byte("<html><body>base</body></html>"), 0644)
	defer func() {
		err := os.Remove(baseFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", baseFile, err)
		}
	}()
	tokensDir := filepath.Join(testTemplateDir(), "tokens")
	if err := os.MkdirAll(tokensDir, 0755); err != nil {
		t.Fatalf("failed to create dir %s: %v", tokensDir, err)
	}
	dummySubFile := filepath.Join(tokensDir, "new.html")
	_ = os.WriteFile(dummySubFile, []byte("<html><body>dummy</body></html>"), 0644)
	defer func() {
		err := os.Remove(dummySubFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", dummySubFile, err)
		}
	}()

	cfg := &config.Config{
		AdminUI: config.AdminUIConfig{
			APIBaseURL:      "http://localhost:1234",
			ManagementToken: "token",
			ListenAddr:      ":0",
			TemplateDir:     testTemplateDir(),
		},
		LogLevel: "info",
	}
	// Use a fresh gin.Engine to avoid double route registration
	srv := &Server{
		config: cfg,
		engine: gin.New(),
	}
	srv.setupRoutes()
}

func TestServer_Start_Coverage(t *testing.T) {
	// Ensure at least one HTML file exists for the glob in root and subdir
	baseFile := filepath.Join(testTemplateDir(), "base.html")
	_ = os.WriteFile(baseFile, []byte("<html><body>base</body></html>"), 0644)
	defer func() {
		err := os.Remove(baseFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", baseFile, err)
		}
	}()
	tokensDir := filepath.Join(testTemplateDir(), "tokens")
	if err := os.MkdirAll(tokensDir, 0755); err != nil {
		t.Fatalf("failed to create dir %s: %v", tokensDir, err)
	}
	dummySubFile := filepath.Join(tokensDir, "new.html")
	_ = os.WriteFile(dummySubFile, []byte("<html><body>dummy</body></html>"), 0644)
	defer func() {
		err := os.Remove(dummySubFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", dummySubFile, err)
		}
	}()

	cfg := &config.Config{
		AdminUI: config.AdminUIConfig{
			APIBaseURL:      "http://localhost:1234",
			ManagementToken: "token",
			ListenAddr:      ":0",
			TemplateDir:     testTemplateDir(),
		},
		LogLevel: "info",
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}

	// Start server in goroutine and immediately shut it down
	go func() {
		// This will block, so we run it in a goroutine
		err := srv.Start()
		_ = err // ignore error for coverage
	}()

	// Give it a moment to start
	time.Sleep(100 * time.Millisecond)

	// Shut it down
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown() error = %v", err)
	}
}

func TestServer_authMiddleware_NoSession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{engine: gin.New(), config: &config.Config{AdminUI: config.AdminUIConfig{APIBaseURL: "http://localhost:1234", TemplateDir: "internal/admin/testdata"}}}
	s.engine.Use(s.authMiddleware())
	s.engine.GET("/protected", func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})

	req, _ := http.NewRequest("GET", "/protected", nil)
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther {
		t.Errorf("expected 303 redirect for missing session, got %d", w.Code)
	}
}

func TestServer_authMiddleware_WithSession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{AdminUI: config.AdminUIConfig{APIBaseURL: "http://localhost:1234", TemplateDir: "internal/admin/testdata"}}
	s := &Server{engine: gin.New(), config: cfg}

	s.sessions.Store("known-id", session{token: "test-token", expires: time.Now().Add(time.Hour)})

	// Add protected route group with auth middleware
	protected := s.engine.Group("/")
	protected.Use(s.authMiddleware())
	protected.GET("/protected", func(c *gin.Context) {
		client, exists := c.Get("apiClient")
		if !exists || client == nil {
			c.String(http.StatusInternalServerError, "apiClient not set")
			return
		}
		c.String(http.StatusOK, "ok")
	})

	w := httptest.NewRecorder()
	r, _ := http.NewRequest("GET", "/protected", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "known-id"})
	s.engine.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200 for valid session, got %d. Response: %s", w.Code, w.Body.String())
	}
}

const adminTestToken = "invented-management-token"

// newAdminTestServer returns an admin server with the real templates and the
// list of requests that reached its fake Management API.
func newAdminTestServer(t *testing.T) (*Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+adminTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"p1","token":"sk-invented"}`)
	}))
	t.Cleanup(api.Close)

	s, err := NewServer(&config.Config{
		LogLevel: "info",
		AdminUI: config.AdminUIConfig{
			APIBaseURL:      api.URL,
			ManagementToken: adminTestToken,
			ListenAddr:      ":0",
			TemplateDir:     filepath.Join("..", "..", "web", "templates"),
		},
	})
	require.NoError(t, err)
	return s, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), calls...)
	}
}

// adminRequest sends a request through the handler of the HTTP server.
func adminRequest(s *Server, method, path, form string, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://admin.test:8081"+path, strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	s.server.Handler.ServeHTTP(w, req)
	return w
}

func adminLogin(t *testing.T, s *Server, extraForm string, headers map[string]string) *http.Cookie {
	t.Helper()
	w := adminRequest(s, "POST", "/auth/login", "management_token="+adminTestToken+extraForm, nil, headers)
	require.Equal(t, http.StatusSeeOther, w.Code)
	require.Equal(t, "/dashboard", w.Header().Get("Location"))
	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	return cookies[0]
}

func requireSignedIn(t *testing.T, s *Server, cookie *http.Cookie) {
	t.Helper()
	require.Equal(t, http.StatusOK, adminRequest(s, "GET", "/projects/new", "", cookie, nil).Code)
}

func requireSignedOut(t *testing.T, s *Server, cookie *http.Cookie) {
	t.Helper()
	w := adminRequest(s, "GET", "/projects/new", "", cookie, nil)
	require.Equal(t, http.StatusSeeOther, w.Code)
	require.Equal(t, "/auth/login", w.Header().Get("Location"))
}

func TestSession_LogoutEndsOnlyItsOwnSession(t *testing.T) {
	s, _ := newAdminTestServer(t)
	first := adminLogin(t, s, "", nil)
	second := adminLogin(t, s, "", nil)
	require.NotEqual(t, first.Value, second.Value)
	require.NotContains(t, first.Value, adminTestToken)

	entry, ok := s.sessions.Load(first.Value)
	require.True(t, ok, "the cookie value is the ID of the session entry")
	require.Equal(t, adminTestToken, entry.(session).token)
	requireSignedIn(t, s, first)

	w := adminRequest(s, "GET", "/auth/logout", "", first, nil)
	require.Equal(t, http.StatusNotFound, w.Code)
	requireSignedIn(t, s, first)

	w = adminRequest(s, "POST", "/auth/logout", "", first, nil)
	require.Equal(t, http.StatusSeeOther, w.Code)
	require.Equal(t, "/auth/login", w.Header().Get("Location"))
	requireSignedOut(t, s, first)
	requireSignedIn(t, s, second)
}

func TestSession_SecondLoginEndsEarlierSession(t *testing.T) {
	s, _ := newAdminTestServer(t)
	first := adminLogin(t, s, "", nil)

	w := adminRequest(s, "POST", "/auth/login", "management_token=wrong-token", first, nil)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	requireSignedIn(t, s, first)

	w = adminRequest(s, "POST", "/auth/login", "management_token="+adminTestToken, first, nil)
	require.Equal(t, http.StatusSeeOther, w.Code)
	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	requireSignedOut(t, s, first)
	requireSignedIn(t, s, cookies[0])
}

func TestSession_CookieAttributes(t *testing.T) {
	for _, tt := range []struct {
		proto  string
		secure bool
	}{
		{"", false},
		{"http", false},
		{"https", true},
		{"https, http", true},
	} {
		t.Run("proto="+tt.proto, func(t *testing.T) {
			s, _ := newAdminTestServer(t)
			headers := map[string]string{}
			if tt.proto != "" {
				headers["X-Forwarded-Proto"] = tt.proto
			}
			login := adminLogin(t, s, "", headers)
			cookies := adminRequest(s, "POST", "/auth/logout", "", login, headers).Result().Cookies()
			require.Len(t, cookies, 1)
			logout := cookies[0]
			require.Empty(t, logout.Value)
			require.Negative(t, logout.MaxAge, "logout expires the cookie")
			for _, c := range []*http.Cookie{login, logout} {
				assert.Equal(t, "llmproxy_session", c.Name)
				assert.Equal(t, "/", c.Path)
				assert.True(t, c.HttpOnly)
				assert.Equal(t, http.SameSiteLaxMode, c.SameSite)
				assert.Equal(t, tt.secure, c.Secure)
			}
		})
	}
}

func TestSession_Expiry(t *testing.T) {
	s, _ := newAdminTestServer(t)
	s.sessions.Store("expired-id", session{token: adminTestToken, expires: time.Now().Add(-time.Second)})
	requireSignedOut(t, s, &http.Cookie{Name: sessionCookie, Value: "expired-id"})

	for _, tt := range []struct {
		form   string
		ttl    time.Duration
		maxAge int
	}{
		{"", 24 * time.Hour, 0},
		{"&remember_me=true", 30 * 24 * time.Hour, 2592000},
	} {
		cookie := adminLogin(t, s, tt.form, nil)
		assert.Equal(t, tt.maxAge, cookie.MaxAge)
		assert.True(t, cookie.Expires.IsZero())
		entry, ok := s.sessions.Load(cookie.Value)
		require.True(t, ok)
		assert.WithinDuration(t, time.Now().Add(tt.ttl), entry.(session).expires, time.Minute)
	}

	_, ok := s.sessions.Load("expired-id")
	require.False(t, ok, "a login removes expired sessions")
	count := 0
	s.sessions.Range(func(_, _ any) bool { count++; return true })
	require.Equal(t, 2, count, "a login keeps valid sessions")
}

func TestSession_UnknownIDLeadsToLogin(t *testing.T) {
	before, _ := newAdminTestServer(t)
	beforeRestart := adminLogin(t, before, "&remember_me=true", nil)

	for name, value := range map[string]string{
		"previous process": beforeRestart.Value,
		"older version":    "MTc2NzAwMDAwMHxpbnZlbnRlZC1vbGQtY29va2llfGludmVudGVk",
		"empty":            "",
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newAdminTestServer(t)
			requireSignedOut(t, s, &http.Cookie{Name: sessionCookie, Value: value})
			requireSignedIn(t, s, adminLogin(t, s, "", nil))
		})
	}
}

func TestCrossOriginProtection(t *testing.T) {
	const own = "http://admin.test:8081"
	origins := []struct {
		name    string
		headers map[string]string
		allowed bool
	}{
		{"cross-site", map[string]string{"Sec-Fetch-Site": "cross-site"}, false},
		{"same-site", map[string]string{"Sec-Fetch-Site": "same-site"}, false},
		{"foreign origin", map[string]string{"Origin": "http://evil.test"}, false},
		{"other port", map[string]string{"Origin": "http://admin.test:9999"}, false},
		{"null origin", map[string]string{"Origin": "null"}, false},
		{"own origin", map[string]string{"Origin": own}, true},
		{"own origin with same-origin", map[string]string{"Origin": own, "Sec-Fetch-Site": "same-origin"}, true},
		{"neither header", nil, true},
	}
	actions := []struct {
		path, form, apiCall string
	}{
		{"/auth/login", "management_token=" + adminTestToken, "GET /manage/projects"},
		{"/auth/logout", "", ""},
		{"/projects", "name=n&api_key=k", "POST /manage/projects"},
		{"/projects/p1", "_method=PUT&name=n", "PATCH /manage/projects/p1"},
		{"/projects/p1", "_method=DELETE", "DELETE /manage/projects/p1"},
		{"/projects/p1/revoke-tokens", "", "POST /manage/projects/p1/tokens/revoke"},
		{"/tokens", "project_id=p1&duration_minutes=5", "POST /manage/tokens"},
		{"/tokens/t1", "_method=PUT&is_active=true", "PATCH /manage/tokens/t1"},
		{"/tokens/t1", "_method=DELETE", "DELETE /manage/tokens/t1"},
	}
	for _, origin := range origins {
		for _, action := range actions {
			t.Run(origin.name+" "+action.path+" "+action.form, func(t *testing.T) {
				s, calls := newAdminTestServer(t)
				cookie := &http.Cookie{Name: sessionCookie, Value: "known-id"}
				s.sessions.Store("known-id", session{token: adminTestToken, expires: time.Now().Add(time.Hour)})

				w := adminRequest(s, "POST", action.path, action.form, cookie, origin.headers)

				if !origin.allowed {
					require.Equal(t, http.StatusForbidden, w.Code)
					require.Empty(t, calls())
					require.Empty(t, w.Result().Cookies())
					requireSignedIn(t, s, cookie)
					return
				}
				require.Less(t, w.Code, 400, w.Body.String())
				if action.apiCall != "" {
					require.Contains(t, calls(), action.apiCall)
				} else {
					requireSignedOut(t, s, cookie)
				}
			})
		}
	}
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestRequestBodyLimit(t *testing.T) {
	const limit = 1 << 20
	tests := []struct {
		name, path string
		signedIn   bool
		wantRead   int64
		wantCode   int
	}{
		{"unknown path", "/none", false, 0, http.StatusNotFound},
		{"missing session", "/projects", false, 0, http.StatusSeeOther},
		{"signed in", "/projects", true, limit + 1, http.StatusBadRequest},
		{"login", "/auth/login", false, limit + 1, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, calls := newAdminTestServer(t)
			uploads := t.TempDir()
			t.Setenv("TMPDIR", uploads)

			// 40 MiB is above the 32 MiB that a multipart parser keeps in memory.
			body := &countingReader{r: io.MultiReader(
				strings.NewReader("--b\r\nContent-Disposition: form-data; name=\"f\"; filename=\"f\"\r\n\r\n"),
				io.LimitReader(zeroReader{}, 40<<20),
				strings.NewReader("\r\n--b--\r\n"),
			)}
			req := httptest.NewRequest("POST", tt.path, body)
			req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
			if tt.signedIn {
				s.sessions.Store("known-id", session{token: adminTestToken, expires: time.Now().Add(time.Hour)})
				req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "known-id"})
			}
			w := httptest.NewRecorder()
			s.server.Handler.ServeHTTP(w, req)

			assert.Equal(t, tt.wantCode, w.Code)
			assert.Equal(t, tt.wantRead, body.n)
			assert.Empty(t, calls())
			files, err := os.ReadDir(uploads)
			require.NoError(t, err)
			assert.Empty(t, files)
		})
	}
}

func TestServer_validateTokenWithAPI(t *testing.T) {
	// Success case: returns 200
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/manage/projects" && r.Header.Get("Authorization") == "Bearer valid-token" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer ts.Close()

	s := &Server{config: &config.Config{AdminUI: config.AdminUIConfig{APIBaseURL: ts.URL}}}
	ok := s.validateTokenWithAPI(context.Background(), "valid-token")
	if !ok {
		t.Error("validateTokenWithAPI should return true for 200 OK")
	}

	// Error case: returns 401
	fail := s.validateTokenWithAPI(context.Background(), "bad-token")
	if fail {
		t.Error("validateTokenWithAPI should return false for non-2xx status")
	}

	// Error case: request creation fails (invalid URL)
	s2 := &Server{config: &config.Config{AdminUI: config.AdminUIConfig{APIBaseURL: "://bad-url"}}}
	if s2.validateTokenWithAPI(context.Background(), "any") {
		t.Error("validateTokenWithAPI should return false for request error")
	}
}

func TestServer_templateFuncs_EdgeCases(t *testing.T) {
	s := &Server{}
	funcs := s.templateFuncs()

	t.Run("add/sub/inc/dec/seq", func(t *testing.T) {
		_ = funcs["add"].(func(int, int) int)(0, 0)
		_ = funcs["sub"].(func(int, int) int)(0, 0)
		_ = funcs["inc"].(func(int) int)(0)
		_ = funcs["dec"].(func(int) int)(0)
		seq := funcs["seq"].(func(int, int) []int)(0, 0)
		if len(seq) != 1 || seq[0] != 0 {
			t.Errorf("seq(0,0) = %v, want [0]", seq)
		}
	})

	t.Run("now", func(t *testing.T) {
		_ = funcs["now"].(func() time.Time)()
	})

	t.Run("eq/ne/lt/gt/le/ge", func(t *testing.T) {
		eq := funcs["eq"].(func(any, any) bool)
		ne := funcs["ne"].(func(any, any) bool)
		lt := funcs["lt"].(func(any, any) bool)
		gt := funcs["gt"].(func(any, any) bool)
		le := funcs["le"].(func(any, any) bool)
		ge := funcs["ge"].(func(any, any) bool)
		if !eq(nil, nil) || eq(1, 2) {
			t.Error("eq failed")
		}
		if !ne(nil, 1) || !ne(1, nil) || ne(1, 1) {
			t.Error("ne failed")
		}
		if !lt(1, 2) || lt(2, 1) {
			t.Error("lt failed")
		}
		if !gt(2, 1) || gt(1, 2) {
			t.Error("gt failed")
		}
		if !le(2, 2) || !le(1, 2) || le(3, 2) {
			t.Error("le failed")
		}
		if !ge(2, 2) || !ge(3, 2) || ge(1, 2) {
			t.Error("ge failed")
		}
	})

	t.Run("and/or/not", func(t *testing.T) {
		and := funcs["and"].(func(bool, bool) bool)
		or := funcs["or"].(func(bool, bool) bool)
		not := funcs["not"].(func(bool) bool)
		if and(false, false) || and(true, false) || !and(true, true) {
			t.Error("and failed")
		}
		if !or(false, true) || !or(true, false) || or(false, false) == true {
			t.Error("or failed")
		}
		if not(true) || !not(false) {
			t.Error("not failed")
		}
	})

	t.Run("obfuscateAPIKey/obfuscateToken", func(t *testing.T) {
		_ = funcs["obfuscateAPIKey"].(func(string) string)("")
		_ = funcs["obfuscateToken"].(func(string) string)("")
	})
}

func TestServer_templateFuncs_MoreEdgeCases(t *testing.T) {
	s := &Server{}
	funcs := s.templateFuncs()

	t.Run("obfuscateAPIKey short", func(t *testing.T) {
		obf := funcs["obfuscateAPIKey"].(func(string) string)
		if got := obf("a"); got != "*" {
			t.Errorf("obfuscateAPIKey short: got %q, want *", got)
		}
		if got := obf(""); got != "" {
			t.Errorf("obfuscateAPIKey empty: got %q, want empty", got)
		}
	})

	t.Run("obfuscateToken short", func(t *testing.T) {
		obf := funcs["obfuscateToken"].(func(string) string)
		if got := obf("a"); got != "****" {
			t.Errorf("obfuscateToken short: got %q, want ****", got)
		}
		if got := obf(""); got != "****" {
			t.Errorf("obfuscateToken empty: got %q, want ****", got)
		}
	})

	t.Run("contains edge", func(t *testing.T) {
		contains := funcs["contains"].(func(string, string) bool)
		if contains("", "") != true {
			t.Error("contains empty strings should be true")
		}
		if contains("foo", "") != true {
			t.Error("contains any string, empty substr should be true")
		}
	})
}

func TestServer_templateFuncs_Int64AndTime(t *testing.T) {
	s := &Server{}
	funcs := s.templateFuncs()

	// int64 comparisons
	lt := funcs["lt"].(func(any, any) bool)
	gt := funcs["gt"].(func(any, any) bool)
	le := funcs["le"].(func(any, any) bool)
	ge := funcs["ge"].(func(any, any) bool)

	var a, b int64 = 1, 2
	if !lt(a, b) || lt(b, a) {
		t.Error("lt int64 failed")
	}
	if !gt(b, a) || gt(a, b) {
		t.Error("gt int64 failed")
	}
	if !le(a, b) || !le(a, a) || le(b, a) {
		t.Error("le int64 failed")
	}
	if !ge(b, a) || !ge(b, b) || ge(a, b) {
		t.Error("ge int64 failed")
	}

	// time.Time comparisons, including equality branches for le/ge
	t1 := time.Now()
	t2 := t1.Add(time.Second)
	if !lt(t1, t2) || lt(t2, t1) {
		t.Error("lt time failed")
	}
	if !gt(t2, t1) || gt(t1, t2) {
		t.Error("gt time failed")
	}
	if !le(t1, t2) || !le(t1, t1) || le(t2, t1) {
		t.Error("le time failed")
	}
	if !ge(t2, t1) || !ge(t2, t2) || ge(t1, t2) {
		t.Error("ge time failed")
	}
}

func TestServer_HandleLogin_RememberMe(t *testing.T) {
	gin.SetMode(gin.TestMode)
	loginFile := filepath.Join(testTemplateDir(), "login.html")
	_ = os.WriteFile(loginFile, []byte("<html><body>login</body></html>"), 0644)
	defer func() {
		if err := os.Remove(loginFile); err != nil {
			t.Errorf("failed to remove %s: %v", loginFile, err)
		}
	}()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "login.html"))
	s.ValidateTokenWithAPI = func(_ context.Context, token string) bool { return token == "valid-token" }

	s.engine.POST("/auth/login", func(c *gin.Context) { s.handleLogin(c) })

	form := strings.NewReader("management_token=valid-token&remember_me=true")
	req, _ := http.NewRequest("POST", "/auth/login", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.engine.ServeHTTP(w, req)

	if w.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect, got %d", w.Code)
	}
	// Ensure cookie reflects remember_me (Max-Age set to 30 days)
	cookies := w.Result().Header["Set-Cookie"]
	found := false
	for _, c := range cookies {
		if strings.Contains(c, "Max-Age=2592000") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected session cookie with Max-Age=2592000, got: %v", cookies)
	}
}

func TestAdminHealthEndpoint(t *testing.T) {
	// Ensure at least one HTML file exists for the glob in root and subdir
	baseFile := filepath.Join(testTemplateDir(), "base.html")
	_ = os.WriteFile(baseFile, []byte("<html><body>base</body></html>"), 0644)
	defer func() {
		err := os.Remove(baseFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", baseFile, err)
		}
	}()
	tokensDir := filepath.Join(testTemplateDir(), "tokens")
	if err := os.MkdirAll(tokensDir, 0755); err != nil {
		t.Fatalf("failed to create dir %s: %v", tokensDir, err)
	}
	dummySubFile := filepath.Join(tokensDir, "new.html")
	_ = os.WriteFile(dummySubFile, []byte("<html><body>dummy</body></html>"), 0644)
	defer func() {
		err := os.Remove(dummySubFile)
		if err != nil {
			t.Errorf("failed to remove %s: %v", dummySubFile, err)
		}
	}()

	old := version.Version
	t.Cleanup(func() { version.Version = old })
	version.Version = "9.8.7-test"

	// Start a fake backend health server
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte(`{"status":"ok","timestamp":"2024-01-01T00:00:00Z","version":"0.1.0"}`)); err != nil {
			t.Errorf("failed to write health response: %v", err)
		}
	}))
	defer backend.Close()

	cfg := &config.Config{
		AdminUI: config.AdminUIConfig{
			ListenAddr:      "127.0.0.1:0",
			TemplateDir:     testTemplateDir(),
			APIBaseURL:      backend.URL,
			ManagementToken: "test-token",
		},
	}
	server, err := NewServer(cfg)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/health", nil)
	server.engine.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]interface{}
	err = json.Unmarshal(w.Body.Bytes(), &resp)
	require.NoError(t, err)
	admin, ok := resp["admin"].(map[string]interface{})
	require.True(t, ok)
	backendStatus, ok := resp["backend"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "ok", admin["status"])
	assert.Equal(t, "9.8.7-test", admin["version"])
	assert.Equal(t, "ok", backendStatus["status"])
}

func TestServer_HandleTokensEdit_Update_Revoke_and_ProjectsBulkRevoke(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Prepare minimal templates
	tokensDir := filepath.Join(testTemplateDir(), "tokens")
	_ = os.MkdirAll(tokensDir, 0755)
	editTpl := filepath.Join(tokensDir, "edit.html")
	if err := os.WriteFile(editTpl, []byte("<html><body>edit</body></html>"), 0644); err != nil {
		t.Fatalf("write edit.html: %v", err)
	}
	defer func() { _ = os.Remove(editTpl) }()
	errTpl := filepath.Join(testTemplateDir(), "error.html")
	if err := os.WriteFile(errTpl, []byte("<html><body>error</body></html>"), 0644); err != nil {
		t.Fatalf("write error.html: %v", err)
	}
	defer func() { _ = os.Remove(errTpl) }()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "**/*.html"))

	// Success paths
	s.engine.GET("/tokens/:token/edit", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleTokensEdit(c)
	})
	s.engine.PUT("/tokens/:token", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleTokensUpdate(c)
	})
	s.engine.DELETE("/tokens/:token", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleTokensRevoke(c)
	})
	s.engine.POST("/projects/:id/revoke-tokens", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{}
		c.Set("apiClient", client)
		s.handleProjectsBulkRevoke(c)
	})

	// tokens edit
	w := httptest.NewRecorder()
	r, _ := http.NewRequest("GET", "/tokens/tok-1/edit", nil)
	s.engine.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("edit expected 200, got %d", w.Code)
	}

	// tokens update
	w2 := httptest.NewRecorder()
	form := strings.NewReader("is_active=true&max_requests=5")
	r2, _ := http.NewRequest("PUT", "/tokens/tok-2", form)
	r2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s.engine.ServeHTTP(w2, r2)
	if w2.Code != http.StatusSeeOther {
		t.Fatalf("update expected 303, got %d", w2.Code)
	}

	// tokens revoke
	w3 := httptest.NewRecorder()
	r3, _ := http.NewRequest("DELETE", "/tokens/tok-3", nil)
	s.engine.ServeHTTP(w3, r3)
	if w3.Code != http.StatusSeeOther {
		t.Fatalf("revoke expected 303, got %d", w3.Code)
	}

	// projects bulk revoke
	w4 := httptest.NewRecorder()
	r4, _ := http.NewRequest("POST", "/projects/p1/revoke-tokens", nil)
	s.engine.ServeHTTP(w4, r4)
	if w4.Code != http.StatusSeeOther {
		t.Fatalf("bulk revoke expected 303, got %d", w4.Code)
	}
}

func TestServer_TokenHandlers_ErrorBranches(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Prepare minimal templates
	tokensDir := filepath.Join(testTemplateDir(), "tokens")
	_ = os.MkdirAll(tokensDir, 0755)
	editTpl := filepath.Join(tokensDir, "edit.html")
	_ = os.WriteFile(editTpl, []byte("<html><body>edit</body></html>"), 0644)
	defer func() { _ = os.Remove(editTpl) }()
	errTpl := filepath.Join(testTemplateDir(), "error.html")
	_ = os.WriteFile(errTpl, []byte("<html><body>error</body></html>"), 0644)
	defer func() { _ = os.Remove(errTpl) }()

	s := &Server{engine: gin.New()}
	s.engine.SetFuncMap(template.FuncMap{})
	s.engine.LoadHTMLGlob(filepath.Join(testTemplateDir(), "**/*.html"))

	notFoundErr := errors.New("API error (404): not found")

	// Not found and generic errors
	s.engine.GET("/tokens/:token/edit", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: notFoundErr}
		c.Set("apiClient", client)
		s.handleTokensEdit(c)
	})
	s.engine.PUT("/tokens/:token", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: errFake}
		c.Set("apiClient", client)
		s.handleTokensUpdate(c)
	})
	s.engine.DELETE("/tokens/:token", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: notFoundErr}
		c.Set("apiClient", client)
		s.handleTokensRevoke(c)
	})
	s.engine.POST("/projects/:id/revoke-tokens", func(c *gin.Context) {
		var client APIClientInterface = &mockAPIClient{DashboardErr: errFake}
		c.Set("apiClient", client)
		s.handleProjectsBulkRevoke(c)
	})

	// edit not found
	w := httptest.NewRecorder()
	r, _ := http.NewRequest("GET", "/tokens/missing/edit", nil)
	s.engine.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("edit not found expected 404, got %d", w.Code)
	}

	// update internal error
	w2 := httptest.NewRecorder()
	form := strings.NewReader("is_active=true&max_requests=1")
	r2, _ := http.NewRequest("PUT", "/tokens/tok-err", form)
	r2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s.engine.ServeHTTP(w2, r2)
	if w2.Code != http.StatusInternalServerError {
		t.Fatalf("update error expected 500, got %d", w2.Code)
	}

	// revoke not found
	w3 := httptest.NewRecorder()
	r3, _ := http.NewRequest("DELETE", "/tokens/missing", nil)
	s.engine.ServeHTTP(w3, r3)
	if w3.Code != http.StatusNotFound {
		t.Fatalf("revoke not found expected 404, got %d", w3.Code)
	}

	// bulk revoke internal error
	w4 := httptest.NewRecorder()
	r4, _ := http.NewRequest("POST", "/projects/p-err/revoke-tokens", nil)
	s.engine.ServeHTTP(w4, r4)
	if w4.Code != http.StatusInternalServerError {
		t.Fatalf("bulk revoke error expected 500, got %d", w4.Code)
	}
}

func TestServer_templateFuncs_AllFuncs(t *testing.T) {
	s := &Server{}
	funcs := s.templateFuncs()

	t.Run("add/sub/inc/dec/seq", func(t *testing.T) {
		add := funcs["add"].(func(int, int) int)
		sub := funcs["sub"].(func(int, int) int)
		inc := funcs["inc"].(func(int) int)
		dec := funcs["dec"].(func(int) int)
		seq := funcs["seq"].(func(int, int) []int)
		if add(2, 3) != 5 {
			t.Error("add failed")
		}
		if sub(5, 2) != 3 {
			t.Error("sub failed")
		}
		if inc(7) != 8 {
			t.Error("inc failed")
		}
		if dec(7) != 6 {
			t.Error("dec failed")
		}
		if got := seq(2, 4); len(got) != 3 || got[0] != 2 || got[2] != 4 {
			t.Errorf("seq failed: %v", got)
		}
	})

	t.Run("now", func(t *testing.T) {
		now := funcs["now"].(func() time.Time)
		if time.Since(now()) > time.Second {
			t.Error("now not close to current time")
		}
	})

	t.Run("eq/ne/lt/gt/le/ge", func(t *testing.T) {
		eq := funcs["eq"].(func(any, any) bool)
		ne := funcs["ne"].(func(any, any) bool)
		lt := funcs["lt"].(func(any, any) bool)
		gt := funcs["gt"].(func(any, any) bool)
		le := funcs["le"].(func(any, any) bool)
		ge := funcs["ge"].(func(any, any) bool)
		if !eq(1, 1) || eq(1, 2) {
			t.Error("eq failed")
		}
		if !ne(1, 2) || ne(1, 1) {
			t.Error("ne failed")
		}
		if !lt(1, 2) || lt(2, 1) {
			t.Error("lt failed")
		}
		if !gt(2, 1) || gt(1, 2) {
			t.Error("gt failed")
		}
		if !le(2, 2) || !le(1, 2) || le(3, 2) {
			t.Error("le failed")
		}
		if !ge(2, 2) || !ge(3, 2) || ge(1, 2) {
			t.Error("ge failed")
		}
	})

	t.Run("and/or/not", func(t *testing.T) {
		and := funcs["and"].(func(bool, bool) bool)
		or := funcs["or"].(func(bool, bool) bool)
		not := funcs["not"].(func(bool) bool)
		if !and(true, true) || and(true, false) {
			t.Error("and failed")
		}
		if !or(true, false) || or(false, false) {
			t.Error("or failed")
		}
		if !not(false) || not(true) {
			t.Error("not failed")
		}
	})

	t.Run("obfuscateAPIKey", func(t *testing.T) {
		obf := funcs["obfuscateAPIKey"].(func(string) string)
		if obf("1234567890123456") != "12345678...3456" {
			t.Error("obfuscateAPIKey long failed")
		}
		if obf("abcd") != "****" {
			t.Error("obfuscateAPIKey short failed")
		}
		if obf("abcdefghij") != "ab********" {
			t.Error("obfuscateAPIKey med failed")
		}
	})

	t.Run("obfuscateToken", func(t *testing.T) {
		obf := funcs["obfuscateToken"].(func(string) string)
		if obf("1234567890abcdef") != "1234****cdef" {
			t.Error("obfuscateToken long failed")
		}
		if obf("1234567") != "****" {
			t.Error("obfuscateToken short failed")
		}
	})

	t.Run("contains", func(t *testing.T) {
		contains := funcs["contains"].(func(string, string) bool)
		if !contains("hello world", "world") {
			t.Error("contains failed")
		}
		if contains("hello", "bye") {
			t.Error("contains false positive")
		}
	})
}

func TestServer_templateFuncs_ObfuscationAndContains_Edges(t *testing.T) {
	// Ensure template dir has at least one root and one nested template, otherwise NewServer panics
	td := t.TempDir()
	if err := os.WriteFile(filepath.Join(td, "base.html"), []byte("{{define \"base\"}}ok{{end}}"), 0o644); err != nil {
		t.Fatalf("write base.html: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(td, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	if err := os.WriteFile(filepath.Join(td, "sub", "nested.html"), []byte("{{define \"nested\"}}ok{{end}}"), 0o644); err != nil {
		t.Fatalf("write nested.html: %v", err)
	}

	cfg := &config.Config{AdminUI: config.AdminUIConfig{TemplateDir: td}}
	s, err := NewServer(cfg)
	require.NoError(t, err)

	funcs := s.templateFuncs()

	// obfuscateAPIKey short (<=4) → all asterisks
	if got := funcs["obfuscateAPIKey"].(func(string) string)("abc"); got != "***" {
		t.Fatalf("obfuscateAPIKey short = %q, want ***", got)
	}
	// obfuscateToken short (<=8) → ****
	if got := funcs["obfuscateToken"].(func(string) string)("short"); got != "****" {
		t.Fatalf("obfuscateToken short = %q, want ****", got)
	}
	// contains
	if !funcs["contains"].(func(string, string) bool)("hello", "ell") {
		t.Fatalf("contains should be true for substring")
	}
}
