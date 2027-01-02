// Package admin provides the HTTP server for the Admin UI.
// This package implements a separate web interface for managing
// projects and tokens via the Management API.
package admin

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/mfittko/gway/internal/audit"
	"github.com/mfittko/gway/internal/config"
	"github.com/mfittko/gway/internal/logging"
	"github.com/mfittko/gway/internal/obfuscate"
	"github.com/mfittko/gway/internal/utils"
	"github.com/mfittko/gway/internal/version"
	"go.uber.org/zap"
)

// sessionCookie names the cookie that holds only the session ID.
const sessionCookie = "llmproxy_session"

// session is the server-side state of one login.
type session struct {
	token   string
	expires time.Time
	notice  *atomic.Pointer[string] // result message that the next page shows once
	sent    *sync.Map               // IDs of the sent forms for a new token
}

// errInvalidToken says that the Management API refused the management token.
var errInvalidToken = errors.New("invalid management token")

// APIClientInterface abstracts the API client for testability
//go:generate mockgen -destination=mock_api_client.go -package=admin . APIClientInterface
// Only the methods needed by handlers are included

type APIClientInterface interface {
	GetDashboardData(ctx context.Context) (*DashboardData, error)
	GetProjects(ctx context.Context, page, pageSize int) ([]Project, *Pagination, error)
	GetTokens(ctx context.Context, projectID string, page, pageSize int) ([]Token, *Pagination, error)
	CreateToken(ctx context.Context, projectID string, durationMinutes int, maxRequests *int) (*TokenCreateResponse, error)
	GetProject(ctx context.Context, projectID string) (*Project, error)
	UpdateProject(ctx context.Context, projectID string, name string, openAIAPIKey string, isActive *bool) (*Project, error)
	DeleteProject(ctx context.Context, projectID string) error
	CreateProject(ctx context.Context, name string, openAIAPIKey string) (*Project, error)
	GetAuditEvents(ctx context.Context, filters map[string]string, page, pageSize int) ([]AuditEvent, *Pagination, error)
	GetAuditEvent(ctx context.Context, id string) (*AuditEvent, error)
	GetToken(ctx context.Context, tokenID string) (*Token, error)
	UpdateToken(ctx context.Context, tokenID string, isActive *bool, maxRequests *int) (*Token, error)
	RevokeToken(ctx context.Context, tokenID string) error
	RevokeProjectTokens(ctx context.Context, projectID string) error
}

// Server represents the Admin UI HTTP server.
// It provides a web interface for managing projects and tokens
// by communicating with the Management API.
type Server struct {
	server    *http.Server
	config    *config.Config
	engine    *gin.Engine
	apiClient *APIClient
	logger    *zap.Logger

	assetVersion string

	// sessions maps a random session ID to its session. A restart ends all sessions.
	sessions sync.Map

	// For testability: allow injection of token validation logic
	ValidateTokenWithAPI func(context.Context, string) error

	// Audit logger for admin actions
	auditLogger *audit.Logger

	// pageTimeout limits all API calls of one page together. It is below the WriteTimeout, so that the user still gets an error page.
	pageTimeout time.Duration
}

// NewServer creates a new Admin UI server with the provided configuration.
// It initializes the Gin engine, sets up routes, and configures the HTTP server.
func NewServer(cfg *config.Config) (*Server, error) {
	// Initialize logger
	logger, err := logging.NewLogger(cfg.LogLevel, cfg.LogFormat, cfg.LogFile)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize admin server logger: %w", err)
	}

	// Set Gin mode based on log level
	if cfg.LogLevel == "debug" {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}

	engine := gin.New()

	// Add middleware
	engine.Use(gin.Logger())
	engine.Use(gin.Recovery())
	engine.Use(forwardBrowser)

	// Create API client for communicating with Management API
	// Note: API client will be updated when user logs in
	var apiClient *APIClient
	if cfg.AdminUI.ManagementToken != "" {
		apiClient = NewAPIClient(cfg.AdminUI.APIBaseURL, cfg.AdminUI.ManagementToken)
	}

	// Initialize audit logger
	var auditLogger *audit.Logger
	if cfg.AuditEnabled && cfg.AuditLogFile != "" {
		auditConfig := audit.LoggerConfig{
			FilePath:  cfg.AuditLogFile,
			CreateDir: cfg.AuditCreateDir,
		}
		var err error
		auditLogger, err = audit.NewLogger(auditConfig)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize admin audit logger: %w", err)
		}
	} else {
		auditLogger = audit.NewNullLogger()
	}

	s := &Server{
		config:       cfg,
		engine:       engine,
		apiClient:    apiClient,
		logger:       logger,
		assetVersion: strconv.FormatInt(time.Now().Unix(), 10),
		auditLogger:  auditLogger,
		pageTimeout:  30 * time.Second,
		server: &http.Server{
			Addr:         cfg.AdminUI.ListenAddr,
			Handler:      http.NewCrossOriginProtection().Handler(utils.ResolveClientIP(http.MaxBytesHandler(engine, 1<<20), cfg.TrustedProxies)),
			ReadTimeout:  30 * time.Second,
			WriteTimeout: 35 * time.Second,
			IdleTimeout:  60 * time.Second,
		},
	}

	// Setup routes
	s.setupRoutes()

	return s, nil
}

// forwardBrowser puts the data of the browser into the request context. The API client sends it to the Management API for the audit events.
func forwardBrowser(c *gin.Context) {
	ctx := context.WithValue(c.Request.Context(), ctxKeyForwardedUA, c.Request.UserAgent())
	ctx = context.WithValue(ctx, ctxKeyForwardedReferer, c.Request.Referer())
	ctx = context.WithValue(ctx, ctxKeyForwardedIP, utils.ClientIP(c.Request))
	c.Request = c.Request.WithContext(ctx)
}

// Start starts the Admin UI server.
// This method blocks until the server is shut down or an error occurs.
func (s *Server) Start() error {
	return s.server.ListenAndServe()
}

// Shutdown gracefully shuts down the server without interrupting active connections.
func (s *Server) Shutdown(ctx context.Context) error {
	if s.server == nil {
		return nil
	}
	return s.server.Shutdown(ctx)
}

// setupRoutes configures all the routes for the Admin UI
func (s *Server) setupRoutes() {
	// Serve static files (CSS, JS, images)
	s.engine.Static("/static", "./web/static")

	// Load HTML templates with custom functions using glob patterns
	s.engine.SetFuncMap(s.templateFuncs())
	td := s.config.AdminUI.TemplateDir

	// Load all templates - both root level and subdirectories
	templGlob := template.Must(template.New("").Funcs(s.templateFuncs()).ParseGlob(filepath.Join(td, "*.html")))
	templGlob = template.Must(templGlob.ParseGlob(filepath.Join(td, "*/*.html")))
	s.engine.SetHTMLTemplate(templGlob)

	// Authentication routes (no middleware)
	auth := s.engine.Group("/auth")
	{
		auth.GET("/login", s.handleLoginForm)
		auth.POST("/login", s.handleLogin)
		auth.POST("/logout", s.handleLogout)
	}

	// Root route - redirect to dashboard
	s.engine.GET("/", func(c *gin.Context) {
		c.Redirect(http.StatusMovedPermanently, "/dashboard")
	})

	// Protected routes with authentication middleware
	protected := s.engine.Group("/")
	protected.Use(s.authMiddleware())
	{
		// Dashboard
		protected.GET("/dashboard", s.handleDashboard)

		// Projects routes
		projects := protected.Group("/projects")
		{
			projects.GET("", s.handleProjectsList)
			projects.GET("/new", s.handleProjectsNew)
			projects.POST("", s.handleProjectsCreate)
			projects.GET("/:id", s.handleProjectsShow)
			projects.GET("/:id/edit", s.handleProjectsEdit)
			// HTML forms submit via POST with _method override; Gin matches routes before middleware,
			// so provide POST fallback routes that dispatch to the correct handlers.
			projects.POST("/:id", s.handleProjectsPostOverride)
			projects.PUT("/:id", s.handleProjectsUpdate)
			projects.DELETE("/:id", s.handleProjectsDelete)
			projects.POST("/:id/revoke-tokens", s.handleProjectsBulkRevoke)
		}

		// Tokens routes
		tokens := protected.Group("/tokens")
		{
			tokens.GET("", s.handleTokensList)
			tokens.GET("/new", s.handleTokensNew)
			tokens.POST("", s.handleTokensCreate)
			tokens.GET("/:token", s.handleTokensShow)
			tokens.GET("/:token/edit", s.handleTokensEdit)
			// POST fallback for HTML forms with _method override
			tokens.POST("/:token", s.handleTokensPostOverride)
			tokens.PUT("/:token", s.handleTokensUpdate)
			tokens.DELETE("/:token", s.handleTokensRevoke)
		}

		// Audit routes
		audit := protected.Group("/audit")
		{
			audit.GET("", s.handleAuditList)
			audit.GET("/:id", s.handleAuditShow)
		}
	}

	// Health check
	s.engine.GET("/health", func(c *gin.Context) {
		adminHealth := gin.H{
			"status":    "ok",
			"timestamp": time.Now(),
			"service":   "admin-ui",
			"version":   version.Version,
		}

		backendURL := s.config.AdminUI.APIBaseURL
		if backendURL == "" {
			backendURL = "http://localhost:8080"
		}
		if !strings.HasSuffix(backendURL, "/health") {
			backendURL = strings.TrimRight(backendURL, "/") + "/health"
		}
		client := &http.Client{Timeout: 2 * time.Second}
		backendHealth := gin.H{
			"status": "down",
			"error":  "Backend unavailable",
		}
		if resp, err := client.Get(backendURL); err == nil && resp.StatusCode == 200 {
			var backendData map[string]interface{}
			if err := json.NewDecoder(resp.Body).Decode(&backendData); err == nil {
				backendHealth = backendData
			}
			err := resp.Body.Close()
			if err != nil {
				s.logger.Warn("failed to close backend health response body", zap.Error(err))
			}
		}
		c.JSON(http.StatusOK, gin.H{
			"admin":   adminHealth,
			"backend": backendHealth,
		})
	})
}

// Dashboard handlers
func (s *Server) handleDashboard(c *gin.Context) {
	// Get API client from context
	apiClientIface := c.MustGet("apiClient").(APIClientInterface)

	// Get dashboard data from Management API with forwarded browser metadata
	ctx := c.Request.Context()
	dashboardData, err := apiClientIface.GetDashboardData(ctx)
	if err != nil {
		c.HTML(http.StatusInternalServerError, "error.html", gin.H{
			"error": fmt.Sprintf("Failed to load dashboard data: %v", err),
		})
		return
	}

	c.HTML(http.StatusOK, "dashboard.html", gin.H{
		"title":  "Dashboard",
		"active": "dashboard",
		"data":   dashboardData,
	})
}

// Project handlers
func (s *Server) handleProjectsList(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	page := getPageFromQuery(c, 1)
	pageSize := getPageSizeFromQuery(c, 10)

	ctx := c.Request.Context()
	projects, pagination, err := apiClient.GetProjects(ctx, page, pageSize)
	if err != nil {
		c.HTML(http.StatusInternalServerError, "error.html", gin.H{
			"error": fmt.Sprintf("Failed to load projects: %v", err),
		})
		return
	}

	c.HTML(http.StatusOK, "projects/list.html", gin.H{
		"title":      "Projects",
		"active":     "projects",
		"projects":   projects,
		"pagination": pagination,
		"query":      c.Request.URL.Query(),
	})
}

func (s *Server) handleProjectsNew(c *gin.Context) {
	c.HTML(http.StatusOK, "projects/new.html", gin.H{
		"title":  "Create Project",
		"active": "projects",
	})
}

func (s *Server) handleProjectsCreate(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	var req struct {
		Name   string `form:"name" binding:"required"`
		APIKey string `form:"api_key" binding:"required"`
	}

	if err := c.ShouldBind(&req); err != nil {
		c.HTML(http.StatusBadRequest, "projects/new.html", gin.H{
			"title":  "Create Project",
			"active": "projects",
			"error":  "Please fill in all required fields",
		})
		return
	}

	ctx := c.Request.Context()
	project, err := apiClient.CreateProject(ctx, req.Name, req.APIKey)
	if err != nil {
		c.HTML(http.StatusInternalServerError, "projects/new.html", gin.H{
			"title":  "Create Project",
			"active": "projects",
			"error":  fmt.Sprintf("Failed to create project: %v", err),
		})
		return
	}

	redirectWithNotice(c, fmt.Sprintf("/projects/%s", project.ID), fmt.Sprintf("Project %s is created.", project.Name))
}

func (s *Server) handleProjectsShow(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	id := c.Param("id")

	ctx := c.Request.Context()
	project, err := apiClient.GetProject(ctx, id)
	if err != nil {
		if isNotFound(err) {
			c.HTML(http.StatusNotFound, "error.html", gin.H{
				"error": "Project not found",
			})
		} else {
			c.HTML(http.StatusInternalServerError, "error.html", gin.H{
				"error":   "Failed to load project",
				"details": err.Error(),
			})
		}
		return
	}

	c.HTML(http.StatusOK, "projects/show.html", gin.H{
		"title":   "Project Details",
		"success": takeNotice(c),
		"active":  "projects",
		"project": project,
	})
}

func (s *Server) handleProjectsEdit(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	id := c.Param("id")

	ctx := c.Request.Context()
	project, err := apiClient.GetProject(ctx, id)
	if err != nil {
		if isNotFound(err) {
			c.HTML(http.StatusNotFound, "error.html", gin.H{
				"error": "Project not found",
			})
		} else {
			c.HTML(http.StatusInternalServerError, "error.html", gin.H{
				"error":   "Failed to load project",
				"details": err.Error(),
			})
		}
		return
	}

	c.Header("Cache-Control", "no-store") // After "Back", the browser must not mix its old switch with was_active.
	c.HTML(http.StatusOK, "projects/edit.html", gin.H{
		"title":   "Edit Project",
		"active":  "projects",
		"project": project,
	})
}

func (s *Server) handleProjectsUpdate(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	id := c.Param("id")

	var req struct {
		Name      string `form:"name" binding:"required"`
		APIKey    string `form:"api_key"` // Optional - empty means keep existing
		IsActive  *bool  `form:"is_active"`
		WasActive *bool  `form:"was_active"` // Status that the edit page showed.
	}

	if err := c.ShouldBind(&req); err != nil {
		c.HTML(http.StatusBadRequest, "error.html", gin.H{
			"error": "Invalid form data",
		})
		return
	}

	// Send the status only if the user changed the box, so that saving an old page
	// does not undo a deactivation.
	isActive := parseBoolFormField(c, "is_active")
	isActivePtr := &isActive
	if req.WasActive != nil && *req.WasActive == isActive {
		isActivePtr = nil
	}

	ctx := c.Request.Context()
	project, err := apiClient.UpdateProject(ctx, id, req.Name, req.APIKey, isActivePtr)
	if err != nil {
		c.HTML(http.StatusInternalServerError, "error.html", gin.H{
			"error": fmt.Sprintf("Failed to update project: %v", err),
		})
		return
	}

	redirectWithNotice(c, fmt.Sprintf("/projects/%s", project.ID), fmt.Sprintf("Project %s is saved.", project.Name))
}

// handleProjectsPostOverride routes POST requests with _method overrides to the appropriate handler.
// It ensures form submissions to /projects/:id work even though Gin resolves routes before middleware.
func (s *Server) handleProjectsPostOverride(c *gin.Context) {
	// Parse form to access _method
	if err := c.Request.ParseForm(); err != nil {
		c.HTML(http.StatusBadRequest, "error.html", gin.H{
			"error": "Failed to parse form data",
		})
		return
	}

	method := c.PostForm("_method")
	switch strings.ToUpper(method) {
	case http.MethodPut:
		s.handleProjectsUpdate(c)
		return
	case http.MethodDelete:
		s.handleProjectsDelete(c)
		return
	default:
		// No override provided; treat as bad request
		c.HTML(http.StatusBadRequest, "error.html", gin.H{
			"error": "Unsupported method override for project action",
		})
		return
	}
}

// parseBoolFormField returns the boolean value of a form field that may submit
// both a hidden "false" and a checkbox "true". The last value wins.
func parseBoolFormField(c *gin.Context, name string) bool {
	vals := c.PostFormArray(name)
	if len(vals) == 0 {
		return false
	}
	return strings.EqualFold(vals[len(vals)-1], "true")
}

func (s *Server) handleProjectsDelete(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	id := c.Param("id")

	ctx := c.Request.Context()
	err := apiClient.DeleteProject(ctx, id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"error": fmt.Sprintf("Failed to delete project: %v", err),
		})
		return
	}

	c.Redirect(http.StatusSeeOther, "/projects")
}

// Token handlers
func (s *Server) handleTokensList(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	page := getPageFromQuery(c, 1)
	pageSize := getPageSizeFromQuery(c, 10)
	projectID := c.Query("project_id")

	ctx := c.Request.Context()
	tokens, pagination, err := apiClient.GetTokens(ctx, projectID, page, pageSize)
	if err != nil {
		c.HTML(http.StatusInternalServerError, "error.html", gin.H{
			"error": fmt.Sprintf("Failed to load tokens: %v", err),
		})
		return
	}

	// Fetch all projects to create a lookup map for project names
	projects, _, err := apiClient.GetProjects(ctx, 1, 1000) // Get up to 1000 projects
	if err != nil {
		c.HTML(http.StatusInternalServerError, "error.html", gin.H{
			"error": fmt.Sprintf("Failed to load projects: %v", err),
		})
		return
	}

	// Create project ID to name lookup map
	projectNames := make(map[string]string)
	for _, project := range projects {
		projectNames[project.ID] = project.Name
	}

	c.HTML(http.StatusOK, "tokens/list.html", gin.H{
		"title":        "Tokens",
		"success":      takeNotice(c),
		"active":       "tokens",
		"tokens":       tokens,
		"pagination":   pagination,
		"query":        c.Request.URL.Query(),
		"projectId":    projectID,
		"projectNames": projectNames,
		"now":          time.Now(),
		"currentTime":  time.Now(),
	})
}

func (s *Server) handleTokensNew(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	ctx := c.Request.Context()
	projects, _, err := apiClient.GetProjects(ctx, 1, 100)
	if err != nil {
		c.HTML(http.StatusInternalServerError, "error.html", gin.H{
			"error": fmt.Sprintf("Failed to load projects: %v", err),
		})
		return
	}

	c.HTML(http.StatusOK, "tokens/new.html", gin.H{
		"title":    "Generate Token",
		"active":   "tokens",
		"projects": projects,
	})
}

func (s *Server) handleTokensCreate(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	var req struct {
		ProjectID       string `form:"project_id" binding:"required"`
		DurationMinutes int    `form:"duration_minutes" binding:"required,min=1,max=525600"`
		MaxRequests     string `form:"max_requests"`
		FormID          string `form:"form_id"`
	}

	if err := c.ShouldBind(&req); err != nil {
		// forward context as well for consistency in audit logs
		projCtx := c.Request.Context()
		projects, _, _ := apiClient.GetProjects(projCtx, 1, 100)
		c.HTML(http.StatusBadRequest, "tokens/new.html", gin.H{
			"title":            "Generate Token",
			"active":           "tokens",
			"projects":         projects,
			"project_id":       c.PostForm("project_id"),
			"duration_minutes": c.PostForm("duration_minutes"),
			"max_requests":     c.PostForm("max_requests"),
			"error":            "Please fill in all required fields correctly",
		})
		return
	}

	ctx := c.Request.Context()
	renderNewTokenFormError := func(status int, message string) {
		projects, _, _ := apiClient.GetProjects(ctx, 1, 100)
		c.HTML(status, "tokens/new.html", gin.H{
			"title":            "Generate Token",
			"active":           "tokens",
			"projects":         projects,
			"project_id":       req.ProjectID,
			"duration_minutes": req.DurationMinutes,
			"max_requests":     req.MaxRequests,
			"error":            message,
		})
	}
	var maxRequests *int
	if strings.TrimSpace(req.MaxRequests) != "" {
		parsedMaxRequests, err := strconv.Atoi(strings.TrimSpace(req.MaxRequests))
		if err != nil || parsedMaxRequests < 0 {
			renderNewTokenFormError(http.StatusBadRequest, "Please fill in all required fields correctly")
			return
		}
		// 0 means unlimited; omit from payload.
		if parsedMaxRequests > 0 {
			maxRequests = &parsedMaxRequests
		}
	}

	if sent, _ := c.Value("sent").(*sync.Map); sent != nil && req.FormID != "" { // without JavaScript, the form has no ID
		if _, repeated := sent.LoadOrStore(req.FormID, true); repeated { // a reload sends the same form again
			redirectWithNotice(c, "/tokens", "This form was already sent and is not sent again. If a token was created and you did not copy its value, revoke it and generate a new one.")
			return
		}
	}

	token, err := apiClient.CreateToken(ctx, req.ProjectID, req.DurationMinutes, maxRequests)
	if err != nil {
		// forward context as well for consistency in audit logs
		projCtx := ctx
		projects, _, _ := apiClient.GetProjects(projCtx, 1, 100)
		c.HTML(http.StatusInternalServerError, "tokens/new.html", gin.H{
			"title":    "Generate Token",
			"active":   "tokens",
			"projects": projects,
			"error":    fmt.Sprintf("Failed to create token: %v", err),
		})
		return
	}

	c.Header("Cache-Control", "no-store") // the page holds the token
	c.HTML(http.StatusOK, "tokens/created.html", gin.H{
		"title":    "Token Created",
		"active":   "tokens",
		"token":    token,
		"proxyURL": strings.TrimRight(s.config.AdminUI.ProxyURL, "/"),
	})
}

func (s *Server) handleTokensShow(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	tokenID := c.Param("token")
	if tokenID == "" {
		c.HTML(http.StatusBadRequest, "error.html", gin.H{
			"error": "Token ID is required",
		})
		return
	}

	ctx := c.Request.Context()

	token, err := apiClient.GetToken(ctx, tokenID)
	if err != nil {
		if isNotFound(err) {
			c.HTML(http.StatusNotFound, "error.html", gin.H{
				"error": "Token not found",
			})
		} else {
			c.HTML(http.StatusInternalServerError, "error.html", gin.H{
				"error":   "Failed to load token",
				"details": err.Error(),
			})
		}
		return
	}

	// Get project for the token
	project, err := apiClient.GetProject(ctx, token.ProjectID)
	if err != nil {
		c.HTML(http.StatusInternalServerError, "error.html", gin.H{
			"error":   "Failed to load project",
			"details": err.Error(),
		})
		return
	}

	c.HTML(http.StatusOK, "tokens/show.html", gin.H{
		"title":       "Token Details",
		"success":     takeNotice(c),
		"active":      "tokens",
		"token":       token,
		"project":     project,
		"now":         time.Now(),
		"currentTime": time.Now(),
	})
}

// Helper functions
func getPageFromQuery(c *gin.Context, defaultValue int) int {
	if page := c.Query("page"); page != "" {
		if p, err := parsePositiveInt(page); err == nil && p > 0 {
			return p
		}
	}
	return defaultValue
}

func getPageSizeFromQuery(c *gin.Context, defaultValue int) int {
	if size := c.Query("size"); size != "" {
		if s, err := parsePositiveInt(size); err == nil && s > 0 && s <= 100 {
			return s
		}
	}
	return defaultValue
}

func parsePositiveInt(s string) (int, error) {
	var result int
	if _, err := fmt.Sscanf(s, "%d", &result); err != nil {
		return 0, err
	}
	return result, nil
}

// templateFuncs returns custom template functions for HTML templates
func (s *Server) templateFuncs() template.FuncMap {
	return template.FuncMap{
		"stringOr": func(value any, fallback string) string {
			// Safely dereference optional strings for templates
			switch v := value.(type) {
			case *string:
				if v != nil && *v != "" {
					return *v
				}
			case string:
				if v != "" {
					return v
				}
			}
			return fallback
		},
		"add": func(a, b int) int {
			return a + b
		},
		"sub": func(a, b int) int {
			return a - b
		},
		"safeSub": func(a, b int) int {
			// Returns max(0, a-b) to prevent negative values in templates
			if a < b {
				return 0
			}
			return a - b
		},
		"formatMaxRequests": func(max *int) string {
			if max == nil {
				return "∞"
			}
			if *max <= 0 {
				return "∞"
			}
			return strconv.Itoa(*max)
		},
		"inc": func(a int) int {
			return a + 1
		},
		"dec": func(a int) int {
			return a - 1
		},
		"seq": func(start, end int) []int {
			if start > end {
				return []int{}
			}
			seq := make([]int, end-start+1)
			for i := range seq {
				seq[i] = start + i
			}
			return seq
		},
		"now": func() time.Time {
			return time.Now()
		},
		"assetVersion": func() string {
			return s.assetVersion
		},
		"eq": func(a, b any) bool {
			return a == b
		},
		"ne": func(a, b any) bool {
			return a != b
		},
		"lt": func(a, b any) bool {
			switch v := a.(type) {
			case int:
				if b2, ok := b.(int); ok {
					return v < b2
				}
			case int64:
				if b2, ok := b.(int64); ok {
					return v < b2
				}
			case time.Time:
				if b2, ok := b.(time.Time); ok {
					return v.Before(b2)
				}
			}
			return false
		},
		"gt": func(a, b any) bool {
			switch v := a.(type) {
			case int:
				if b2, ok := b.(int); ok {
					return v > b2
				}
			case int64:
				if b2, ok := b.(int64); ok {
					return v > b2
				}
			case time.Time:
				if b2, ok := b.(time.Time); ok {
					return v.After(b2)
				}
			}
			return false
		},
		"le": func(a, b any) bool {
			switch v := a.(type) {
			case int:
				if b2, ok := b.(int); ok {
					return v <= b2
				}
			case int64:
				if b2, ok := b.(int64); ok {
					return v <= b2
				}
			case time.Time:
				if b2, ok := b.(time.Time); ok {
					return v.Before(b2) || v.Equal(b2)
				}
			}
			return false
		},
		"ge": func(a, b any) bool {
			switch v := a.(type) {
			case int:
				if b2, ok := b.(int); ok {
					return v >= b2
				}
			case int64:
				if b2, ok := b.(int64); ok {
					return v >= b2
				}
			case time.Time:
				if b2, ok := b.(time.Time); ok {
					return v.After(b2) || v.Equal(b2)
				}
			}
			return false
		},
		"and": func(a, b bool) bool {
			return a && b
		},
		"or": func(a, b bool) bool {
			return a || b
		},
		"not": func(a bool) bool {
			return !a
		},
		"obfuscateAPIKey": func(apiKey string) string { return obfuscate.ObfuscateTokenGeneric(apiKey) },
		"obfuscateToken":  func(token string) string { return obfuscate.ObfuscateTokenSimple(token) },
		"pageRange": func(current, total int) []int {
			// Show up to 7 page numbers around current page
			start := current - 3
			end := current + 3

			if start < 1 {
				start = 1
			}
			if end > total {
				end = total
			}

			// Adjust if we have fewer than 7 pages to show
			if end-start < 6 && total > 6 {
				if start == 1 {
					end = start + 6
					if end > total {
						end = total
					}
				} else if end == total {
					start = end - 6
					if start < 1 {
						start = 1
					}
				}
			}

			pages := make([]int, 0, end-start+1)
			for i := start; i <= end; i++ {
				pages = append(pages, i)
			}
			return pages
		},
		// pageURL keeps the filters and the page size of the current list and changes only the page.
		"pageURL": func(query url.Values, page int) string {
			query.Set("page", strconv.Itoa(page))
			return "?" + query.Encode()
		},
		"dict": func(values ...interface{}) map[string]interface{} {
			if len(values)%2 != 0 {
				return nil
			}
			dict := make(map[string]interface{}, len(values)/2)
			for i := 0; i < len(values); i += 2 {
				key, ok := values[i].(string)
				if !ok {
					return nil
				}
				dict[key] = values[i+1]
			}
			return dict
		},
		"formatRFC3339UTC": func(t time.Time) string {
			return t.UTC().Format(time.RFC3339Nano)
		},
		"formatRFC3339UTCPtr": func(t *time.Time) string {
			if t == nil {
				return ""
			}
			return t.UTC().Format(time.RFC3339Nano)
		},
	}
}

// Authentication handlers

func (s *Server) handleLoginForm(c *gin.Context) {
	c.HTML(http.StatusOK, "login.html", gin.H{
		"title": "Sign In",
	})
}

func (s *Server) handleLogin(c *gin.Context) {
	logger := s.logger
	if logger == nil {
		logger = zap.NewNop()
	}
	var req struct {
		ManagementToken string `form:"management_token" binding:"required"`
		RememberMe      bool   `form:"remember_me"`
	}

	if err := c.Request.ParseForm(); err == nil {
		// Only log field presence, not values
		logger.Debug("raw POST form fields", zap.Strings("fields", getFormFieldNames(c.Request.PostForm)))
	}

	if err := c.ShouldBind(&req); err != nil {
		logger.Warn("ShouldBind error", zap.Error(err))
		c.HTML(http.StatusBadRequest, "login.html", gin.H{
			"title": "Sign In",
			"error": "Please enter your management token",
		})
		return
	}

	req.ManagementToken = strings.TrimSpace(req.ManagementToken)

	logger.Info("login attempt", zap.Bool("remember_me", req.RememberMe))

	// Use injected or default token validation
	validate := s.ValidateTokenWithAPI
	if validate == nil {
		validate = s.validateTokenWithAPI
	}
	if err := validate(c.Request.Context(), req.ManagementToken); err != nil {
		logger.Error("token validation failed", zap.Error(withoutAddress(err)))
		status, message := http.StatusInternalServerError, "The Management API does not answer correctly, so the token was not checked. Check that the Management API runs, then try again."
		if errors.Is(err, errInvalidToken) {
			status, message = http.StatusUnauthorized, "Invalid management token. Please check your token and try again."
		}
		c.HTML(status, "login.html", gin.H{
			"title": "Sign In",
			"error": message,
		})
		return
	}

	// The new cookie replaces this one in the browser, so no logout could end its session.
	if id, err := c.Cookie(sessionCookie); err == nil {
		s.sessions.Delete(id)
	}

	now := time.Now()
	s.sessions.Range(func(id, entry any) bool {
		if !now.Before(entry.(session).expires) {
			s.sessions.Delete(id)
		}
		return true
	})

	ttl, maxAge := 24*time.Hour, 0
	if req.RememberMe {
		ttl = 30 * 24 * time.Hour
		maxAge = int(ttl.Seconds())
	}
	id := rand.Text()
	s.sessions.Store(id, session{token: req.ManagementToken, expires: now.Add(ttl), notice: new(atomic.Pointer[string]), sent: new(sync.Map)})
	setSessionCookie(c, id, maxAge)

	logger.Info("session saved", zap.Bool("remember_me", req.RememberMe))

	// Redirect to dashboard
	c.Redirect(http.StatusSeeOther, "/dashboard")
}

func (s *Server) handleLogout(c *gin.Context) {
	if id, err := c.Cookie(sessionCookie); err == nil {
		s.sessions.Delete(id)
	}
	setSessionCookie(c, "", -1)
	c.Redirect(http.StatusSeeOther, "/auth/login")
}

// setSessionCookie sets the session cookie. Login and logout share it, because
// a browser drops the cookie only when the attributes are acceptable to it.
func setSessionCookie(c *gin.Context, id string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     sessionCookie,
		Value:    id,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   strings.HasPrefix(c.GetHeader("X-Forwarded-Proto"), "https"),
	})
}

// authMiddleware checks for valid session
func (s *Server) authMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		id, _ := c.Cookie(sessionCookie) // a missing cookie gives "", which is no session ID
		entry, _ := s.sessions.Load(id)
		sess, ok := entry.(session)
		if !ok || !time.Now().Before(sess.expires) {
			c.Redirect(http.StatusSeeOther, "/auth/login")
			c.Abort()
			return
		}

		// Optionally, validate token again or cache validation
		apiClient := NewAPIClient(s.config.AdminUI.APIBaseURL, sess.token)
		c.Set("apiClient", apiClient)
		c.Set("notice", sess.notice)
		c.Set("sent", sess.sent)
		ctx, cancel := context.WithTimeout(c.Request.Context(), s.pageTimeout)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// redirectWithNotice opens another page that shows the result of an action.
// The text names the record, because the page of another tab can show it first.
func redirectWithNotice(c *gin.Context, location, text string) {
	if notice, _ := c.Value("notice").(*atomic.Pointer[string]); notice != nil {
		notice.Store(&text)
	}
	c.Redirect(http.StatusSeeOther, location)
}

// takeNotice returns the result message of the session and removes it.
func takeNotice(c *gin.Context) string {
	if notice, _ := c.Value("notice").(*atomic.Pointer[string]); notice != nil {
		if text := notice.Swap(nil); text != nil {
			return *text
		}
	}
	return ""
}

// validateTokenWithAPI validates a token against the Management API.
// It returns errInvalidToken only if the API refuses the token.
func (s *Server) validateTokenWithAPI(ctx context.Context, token string) error {
	// Create a HTTP client to validate the token
	client := &http.Client{Timeout: 10 * time.Second}

	// Try to access a simple management endpoint with the token
	req, err := NewAPIClient(s.config.AdminUI.APIBaseURL, token).newRequest(ctx, "GET", "/manage/projects", nil)
	if err != nil {
		return err
	}

	// Make the request
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			s.logger.Warn("Error closing response body", zap.Error(err))
		}
	}()

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		// A page of another server must not count as a checked token.
		return json.NewDecoder(resp.Body).Decode(new(any))
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return errInvalidToken
	default:
		return fmt.Errorf("status %d", resp.StatusCode)
	}
}

// getFormFieldNames returns a slice of form field names for logging
func getFormFieldNames(form map[string][]string) []string {
	fields := make([]string, 0, len(form))
	for k := range form {
		fields = append(fields, k)
	}
	return fields
}

// Audit handlers
func (s *Server) handleAuditList(c *gin.Context) {
	// Get API client from context
	apiClientIface := c.MustGet("apiClient").(APIClientInterface)

	// Parse query parameters for filtering
	filters := make(map[string]string)
	query := c.Request.URL.Query()

	// Filter parameters
	if action := query.Get("action"); action != "" {
		filters["action"] = action
	}
	if outcome := query.Get("outcome"); outcome != "" {
		filters["outcome"] = outcome
	}
	if projectID := query.Get("project_id"); projectID != "" {
		filters["project_id"] = projectID
	}
	if actor := query.Get("actor"); actor != "" {
		filters["actor"] = actor
	}
	if clientIP := query.Get("client_ip"); clientIP != "" {
		filters["client_ip"] = clientIP
	}
	if requestID := query.Get("request_id"); requestID != "" {
		filters["request_id"] = requestID
	}
	if method := query.Get("method"); method != "" {
		filters["method"] = method
	}
	if path := query.Get("path"); path != "" {
		filters["path"] = path
	}
	if search := query.Get("search"); search != "" {
		filters["search"] = search
	}
	if startTime := query.Get("start_time"); startTime != "" {
		filters["start_time"] = startTime
	}
	if endTime := query.Get("end_time"); endTime != "" {
		filters["end_time"] = endTime
	}

	// Parse pagination
	page := 1
	if pageStr := query.Get("page"); pageStr != "" {
		if p, err := strconv.Atoi(pageStr); err == nil && p > 0 {
			page = p
		}
	}
	pageSize := 20
	if pageSizeStr := query.Get("page_size"); pageSizeStr != "" {
		if ps, err := strconv.Atoi(pageSizeStr); err == nil && ps > 0 && ps <= 100 {
			pageSize = ps
		}
	}

	// Get audit events with forwarded browser metadata
	ctx := c.Request.Context()

	events, pagination, err := apiClientIface.GetAuditEvents(ctx, filters, page, pageSize)
	if err != nil {
		log.Printf("Failed to get audit events: %v", err)
		c.HTML(http.StatusInternalServerError, "error.html", gin.H{
			"error":   "Failed to load audit events",
			"details": err.Error(),
		})
		return
	}

	c.HTML(http.StatusOK, "audit/list.html", gin.H{
		"title":      "Audit Events",
		"active":     "audit",
		"events":     events,
		"pagination": pagination,
		"filters":    filters,
		"query":      query,
	})
}

func (s *Server) handleAuditShow(c *gin.Context) {
	// Get API client from context
	apiClientIface := c.MustGet("apiClient").(APIClientInterface)

	// Get audit event ID from URL
	id := c.Param("id")
	if id == "" {
		c.HTML(http.StatusBadRequest, "error.html", gin.H{
			"error":   "Invalid audit event ID",
			"details": "Audit event ID is required",
		})
		return
	}

	// Get audit event with forwarded browser metadata
	ctx := c.Request.Context()

	event, err := apiClientIface.GetAuditEvent(ctx, id)
	if err != nil {
		log.Printf("Failed to get audit event %s: %v", id, err)
		if strings.Contains(err.Error(), "not found") {
			c.HTML(http.StatusNotFound, "error.html", gin.H{
				"error": "Audit event not found",
			})
		} else {
			c.HTML(http.StatusInternalServerError, "error.html", gin.H{
				"error":   "Failed to load audit event",
				"details": err.Error(),
			})
		}
		return
	}

	c.HTML(http.StatusOK, "audit/show.html", gin.H{
		"title":  "Audit Event",
		"active": "audit",
		"event":  event,
	})
}

// Token edit/revoke handlers

func (s *Server) handleTokensEdit(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	tokenID := c.Param("token")
	if tokenID == "" {
		c.HTML(http.StatusBadRequest, "error.html", gin.H{
			"error": "Token ID is required",
		})
		return
	}

	ctx := c.Request.Context()

	token, err := apiClient.GetToken(ctx, tokenID)
	if err != nil {
		if isNotFound(err) {
			c.HTML(http.StatusNotFound, "error.html", gin.H{
				"error": "Token not found",
			})
		} else {
			c.HTML(http.StatusInternalServerError, "error.html", gin.H{
				"error":   "Failed to load token",
				"details": err.Error(),
			})
		}
		return
	}

	// Get project for the token
	project, err := apiClient.GetProject(ctx, token.ProjectID)
	if err != nil {
		c.HTML(http.StatusInternalServerError, "error.html", gin.H{
			"error":   "Failed to load project",
			"details": err.Error(),
		})
		return
	}

	c.Header("Cache-Control", "no-store") // After "Back", the browser must not mix its old switch with was_active.
	c.HTML(http.StatusOK, "tokens/edit.html", gin.H{
		"title":   "Edit Token",
		"active":  "tokens",
		"token":   token,
		"project": project,
		"tokenID": tokenID,
	})
}

func (s *Server) handleTokensUpdate(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	tokenID := c.Param("token")
	if tokenID == "" {
		c.HTML(http.StatusBadRequest, "error.html", gin.H{
			"error": "Token ID is required",
		})
		return
	}

	var req struct {
		IsActive    *bool  `form:"is_active"`
		WasActive   *bool  `form:"was_active"` // Status that the edit page showed.
		MaxRequests string `form:"max_requests"`
	}

	if err := c.ShouldBind(&req); err != nil {
		c.HTML(http.StatusBadRequest, "error.html", gin.H{
			"error":   "Invalid form data",
			"details": err.Error(),
		})
		return
	}

	// Send the status only if the user changed the box, so that saving an old page
	// does not undo a revocation.
	if req.WasActive != nil {
		req.IsActive = nil
		if checked := parseBoolFormField(c, "is_active"); checked != *req.WasActive {
			req.IsActive = &checked
		}
	}

	ctx := c.Request.Context()

	var maxRequests *int
	maxRequestsStr := strings.TrimSpace(req.MaxRequests)
	_, sent := c.GetPostForm("max_requests")
	shown, hasShown := c.GetPostForm("was_max_requests") // Limit that the edit page showed.
	switch {
	case !sent || hasShown && maxRequestsStr == shown:
		// Keep the stored limit: the Reactivate button sends no limit, and an old page can show an old one.
	case maxRequestsStr == "":
		// Empty input means "unset" (unlimited). We send 0 and let the management API
		// normalize it to nil.
		zero := 0
		maxRequests = &zero
	default:
		parsedMaxRequests, err := strconv.Atoi(maxRequestsStr)
		if err != nil || parsedMaxRequests < 0 {
			c.HTML(http.StatusBadRequest, "error.html", gin.H{
				"error":   "Invalid form data",
				"details": "The request limit must be a whole number of 0 or more.",
			})
			return
		}
		maxRequests = &parsedMaxRequests
	}

	if req.IsActive == nil && maxRequests == nil { // The Management API refuses an update without a field.
		redirectWithNotice(c, fmt.Sprintf("/tokens/%s", tokenID), fmt.Sprintf("Token %s has no change to save.", tokenID))
		return
	}

	token, err := apiClient.UpdateToken(ctx, tokenID, req.IsActive, maxRequests)
	if err != nil {
		if isNotFound(err) {
			c.HTML(http.StatusNotFound, "error.html", gin.H{
				"error": "Token not found",
			})
		} else {
			c.HTML(http.StatusInternalServerError, "error.html", gin.H{
				"error":   "Failed to update token",
				"details": err.Error(),
			})
		}
		return
	}

	result := "is saved"
	if req.IsActive != nil && *req.IsActive && (token.ExpiresAt == nil || token.ExpiresAt.After(time.Now())) {
		result = "is active again"
	}
	redirectWithNotice(c, fmt.Sprintf("/tokens/%s", tokenID), fmt.Sprintf("Token %s %s.", tokenID, result))
}

func (s *Server) handleTokensRevoke(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	tokenID := c.Param("token")
	if tokenID == "" {
		c.HTML(http.StatusBadRequest, "error.html", gin.H{
			"error": "Token ID is required",
		})
		return
	}

	ctx := c.Request.Context()

	err := apiClient.RevokeToken(ctx, tokenID)
	if err != nil {
		if isNotFound(err) {
			c.HTML(http.StatusNotFound, "error.html", gin.H{
				"error": "Token not found",
			})
		} else {
			c.HTML(http.StatusInternalServerError, "error.html", gin.H{
				"error":   "Failed to revoke token",
				"details": err.Error(),
			})
		}
		return
	}

	// The tokens list sends its own query, so the same filter and page open again.
	list := url.URL{Path: "/tokens", RawQuery: c.Request.URL.RawQuery}
	redirectWithNotice(c, list.String(), fmt.Sprintf("Token %s is revoked.", tokenID))
}

// handleTokensPostOverride routes POST requests with _method overrides for token actions.
func (s *Server) handleTokensPostOverride(c *gin.Context) {
	// Parse form to access _method
	if err := c.Request.ParseForm(); err != nil {
		c.HTML(http.StatusBadRequest, "error.html", gin.H{
			"error": "Failed to parse form data",
		})
		return
	}

	method := c.PostForm("_method")
	switch strings.ToUpper(method) {
	case http.MethodPut:
		s.handleTokensUpdate(c)
		return
	case http.MethodDelete:
		s.handleTokensRevoke(c)
		return
	default:
		c.HTML(http.StatusBadRequest, "error.html", gin.H{
			"error": "Unsupported method override for token action",
		})
		return
	}
}

// Project bulk revoke handler

func (s *Server) handleProjectsBulkRevoke(c *gin.Context) {
	// Get API client from context
	apiClient := c.MustGet("apiClient").(APIClientInterface)

	projectID := c.Param("id")
	if projectID == "" {
		c.HTML(http.StatusBadRequest, "error.html", gin.H{
			"error": "Project ID is required",
		})
		return
	}

	ctx := c.Request.Context()

	err := apiClient.RevokeProjectTokens(ctx, projectID)
	if err != nil {
		if isNotFound(err) {
			c.HTML(http.StatusNotFound, "error.html", gin.H{
				"error": "Project not found",
			})
		} else {
			c.HTML(http.StatusInternalServerError, "error.html", gin.H{
				"error":   "Failed to revoke project tokens",
				"details": err.Error(),
			})
		}
		return
	}

	redirectWithNotice(c, fmt.Sprintf("/projects/%s", projectID), fmt.Sprintf("All tokens of project %s are revoked.", projectID))
}
