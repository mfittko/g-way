package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sofatutor/llm-proxy/internal/audit"
	"github.com/sofatutor/llm-proxy/internal/config"
	"github.com/sofatutor/llm-proxy/internal/database"
	"github.com/sofatutor/llm-proxy/internal/proxy"
	"github.com/sofatutor/llm-proxy/internal/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testEnrollmentKey     = "test-enrollment-key"
	testEnrollmentProject = "enrollment-project"
)

// enrollTokenStore records every token passed to CreateToken and can fail the write.
type enrollTokenStore struct {
	token.TokenStore
	createErr error
	attempted []token.TokenData
}

func (s *enrollTokenStore) CreateToken(ctx context.Context, td token.TokenData) error {
	s.attempted = append(s.attempted, td)
	if s.createErr != nil {
		return s.createErr
	}
	return s.TokenStore.CreateToken(ctx, td)
}

// failingBody fails the test when the handler reads the request body.
type failingBody struct{ t *testing.T }

func (b failingBody) Read([]byte) (int, error) {
	b.t.Error("the enrollment handler read the request body")
	return 0, io.EOF
}

type enrollEnv struct {
	t      *testing.T
	server *Server
	store  *enrollTokenStore
	cfg    *config.Config
}

func newEnrollEnv(t *testing.T, mutate func(*config.Config)) *enrollEnv {
	t.Helper()
	dir := t.TempDir()
	db, err := database.New(database.Config{Path: filepath.Join(dir, "enroll.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	for id, active := range map[string]bool{testEnrollmentProject: true, "inactive-project": false} {
		require.NoError(t, db.CreateProject(context.Background(), proxy.Project{
			ID: id, Name: id, APIKey: "provider-key", IsActive: active,
			CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}))
	}

	cfg := &config.Config{
		ListenAddr:                     ":0",
		RequestTimeout:                 10 * time.Second,
		ManagementToken:                "test-management-token",
		LogLevel:                       "debug",
		LogFormat:                      "json",
		LogFile:                        filepath.Join(dir, "server.log"),
		AuditEnabled:                   true,
		AuditLogFile:                   filepath.Join(dir, "audit.log"),
		EventBusBackend:                "in-memory",
		ObservabilityBufferSize:        10,
		EnrollmentKey:                  testEnrollmentKey,
		EnrollmentProjectID:            testEnrollmentProject,
		EnrollmentTokenDurationMinutes: 90,
		EnrollmentTokenMaxRequests:     7,
		EnrollmentMaxPerHour:           5,
	}
	if mutate != nil {
		mutate(cfg)
	}
	store := &enrollTokenStore{TokenStore: database.NewDBTokenStoreAdapter(db)}
	srv, err := New(cfg, store, db)
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.auditLogger.Close() })
	return &enrollEnv{t: t, server: srv, store: store, cfg: cfg}
}

// enroll sends POST /enroll through the registered routes. An empty authorization sends no header.
func (e *enrollEnv) enroll(authorization string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/enroll", failingBody{e.t})
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	w := httptest.NewRecorder()
	e.server.server.Handler.ServeHTTP(w, req)
	return w
}

func (e *enrollEnv) storedTokens() []token.TokenData {
	e.t.Helper()
	tokens, err := e.store.ListTokens(context.Background())
	require.NoError(e.t, err)
	return tokens
}

func TestEnroll_RouteAbsentWithoutKey(t *testing.T) {
	env := newEnrollEnv(t, func(cfg *config.Config) { cfg.EnrollmentKey = "" })

	for _, authorization := range []string{"", "Bearer ", "Bearer " + testEnrollmentKey} {
		assert.Equal(t, http.StatusNotFound, env.enroll(authorization).Code)
	}
	assert.Empty(t, env.store.attempted)
}

func TestEnroll_OtherMethodsAnswer404(t *testing.T) {
	env := newEnrollEnv(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/enroll", nil)
	req.Header.Set("Authorization", "Bearer "+testEnrollmentKey)
	w := httptest.NewRecorder()

	env.server.server.Handler.ServeHTTP(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Empty(t, env.store.attempted)
}

func TestEnroll_CreatesValidStoredToken(t *testing.T) {
	env := newEnrollEnv(t, nil)

	w := env.enroll("Bearer " + testEnrollmentKey)

	require.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var body struct {
		ID          string    `json:"id"`
		Token       string    `json:"token"`
		ExpiresAt   time.Time `json:"expires_at"`
		MaxRequests int       `json:"max_requests"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))

	projectID, err := token.NewValidator(env.store).ValidateToken(context.Background(), body.Token)
	require.NoError(t, err)
	assert.Equal(t, testEnrollmentProject, projectID)

	stored, err := env.store.GetTokenByToken(context.Background(), body.Token)
	require.NoError(t, err)
	assert.Equal(t, stored.ID, body.ID)
	assert.Equal(t, testEnrollmentProject, stored.ProjectID)
	require.NotNil(t, stored.MaxRequests)
	assert.Equal(t, 7, *stored.MaxRequests)
	assert.Equal(t, 7, body.MaxRequests)
	require.NotNil(t, stored.ExpiresAt)
	assert.WithinDuration(t, time.Now().Add(90*time.Minute), *stored.ExpiresAt, time.Minute)
	assert.WithinDuration(t, *stored.ExpiresAt, body.ExpiresAt, time.Second)
}

func TestEnroll_WrongKeyTakesNothingFromLimit(t *testing.T) {
	env := newEnrollEnv(t, func(cfg *config.Config) { cfg.EnrollmentMaxPerHour = 1 })

	for _, authorization := range []string{
		"",
		"Bearer",
		"Bearer ",
		"Bearer wrong-key",
		"Bearer " + testEnrollmentKey + "x",
		"Bearer " + testEnrollmentKey[:len(testEnrollmentKey)-1],
		"Basic " + testEnrollmentKey,
		testEnrollmentKey,
		"Bearer " + env.cfg.ManagementToken,
	} {
		w := env.enroll(authorization)
		assert.Equal(t, http.StatusUnauthorized, w.Code, "authorization %q", authorization)
		assert.Empty(t, w.Header().Get("Cache-Control"))
	}
	assert.Empty(t, env.store.attempted)

	assert.Equal(t, http.StatusCreated, env.enroll("Bearer "+testEnrollmentKey).Code)
}

func TestEnroll_InactiveProjectTakesFromLimit(t *testing.T) {
	env := newEnrollEnv(t, func(cfg *config.Config) {
		cfg.EnrollmentProjectID = "inactive-project"
		cfg.EnrollmentMaxPerHour = 1
	})

	w := env.enroll("Bearer " + testEnrollmentKey)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Empty(t, w.Header().Get("Cache-Control"))
	assert.Empty(t, env.storedTokens())

	assert.Equal(t, http.StatusTooManyRequests, env.enroll("Bearer "+testEnrollmentKey).Code)
}

func TestEnroll_LimitAdmitsExactlyN(t *testing.T) {
	const limit = 3
	env := newEnrollEnv(t, func(cfg *config.Config) { cfg.EnrollmentMaxPerHour = limit })

	for range limit {
		assert.Equal(t, http.StatusCreated, env.enroll("Bearer "+testEnrollmentKey).Code)
	}
	assert.Equal(t, http.StatusTooManyRequests, env.enroll("Bearer "+testEnrollmentKey).Code)
	assert.Len(t, env.storedTokens(), limit)

	rate, capacity, exists := env.server.enrollLimiter.GetLimit(enrollLimitKey)
	assert.True(t, exists)
	assert.Equal(t, limit, capacity)
	assert.InDelta(t, limit, rate*3600, 1e-9)
}

func TestEnroll_AuditEventsAndSecrets(t *testing.T) {
	tests := []struct {
		name       string
		projectID  string
		key        string
		createErr  error
		exhausted  bool // enroll once before the tested request, with a limit of 1
		wantStatus int
		wantResult audit.ResultType // empty: the tested request writes no event
	}{
		{name: "created", projectID: testEnrollmentProject, key: testEnrollmentKey, wantStatus: http.StatusCreated, wantResult: audit.ResultSuccess},
		{name: "wrong key", projectID: testEnrollmentProject, key: "wrong-enrollment-key", wantStatus: http.StatusUnauthorized},
		{name: "inactive project", projectID: "inactive-project", key: testEnrollmentKey, wantStatus: http.StatusForbidden, wantResult: audit.ResultFailure},
		{name: "unknown project", projectID: "unknown-project", key: testEnrollmentKey, wantStatus: http.StatusNotFound, wantResult: audit.ResultFailure},
		{name: "limit exceeded", projectID: testEnrollmentProject, key: testEnrollmentKey, exhausted: true, wantStatus: http.StatusTooManyRequests},
		{name: "store failure", projectID: testEnrollmentProject, key: testEnrollmentKey, createErr: errors.New("disk full"), wantStatus: http.StatusInternalServerError, wantResult: audit.ResultFailure},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newEnrollEnv(t, func(cfg *config.Config) {
				cfg.EnrollmentProjectID = tt.projectID
				cfg.EnrollmentMaxPerHour = 1
			})
			env.store.createErr = tt.createErr
			if tt.exhausted {
				require.Equal(t, http.StatusCreated, env.enroll("Bearer "+tt.key).Code)
			}
			before := readAuditEvents(t, env.cfg.AuditLogFile)

			w := env.enroll("Bearer " + tt.key)

			require.Equal(t, tt.wantStatus, w.Code)
			events := readAuditEvents(t, env.cfg.AuditLogFile)[len(before):]
			if tt.wantResult == "" {
				assert.Empty(t, events)
			} else {
				require.Len(t, events, 1)
				assert.Equal(t, audit.ActionTokenCreate, events[0].Action)
				assert.Equal(t, audit.ActorEnrollment, events[0].Actor)
				assert.Equal(t, tt.wantResult, events[0].Result)
				assert.Equal(t, tt.projectID, events[0].ProjectID)
			}

			outputs := map[string][]byte{}
			outputs["audit log"], _ = os.ReadFile(env.cfg.AuditLogFile)
			serverLog, err := os.ReadFile(env.cfg.LogFile)
			require.NoError(t, err)
			require.Contains(t, string(serverLog), "/enroll", "the server log was not captured")
			outputs["server log"] = serverLog
			if tt.wantStatus != http.StatusCreated {
				outputs["error body"] = w.Body.Bytes()
			}

			secrets := []string{tt.key, testEnrollmentKey}
			for _, key := range secrets[:2] {
				digest := sha256.Sum256([]byte(key))
				secrets = append(secrets, hex.EncodeToString(digest[:]))
			}
			for _, td := range env.store.attempted {
				secrets = append(secrets, td.Token)
			}
			for source, output := range outputs {
				for _, secret := range secrets {
					assert.False(t, bytes.Contains(output, []byte(secret)), "%s contains a secret", source)
				}
			}
		})
	}
}

func TestManageTokens_KeepsStatusAndHeaders(t *testing.T) {
	env := newEnrollEnv(t, nil)
	req := httptest.NewRequest(http.MethodPost, "/manage/tokens",
		bytes.NewBufferString(`{"project_id":"`+testEnrollmentProject+`","duration_minutes":60}`))
	req.Header.Set("Authorization", "Bearer "+env.cfg.ManagementToken)
	w := httptest.NewRecorder()

	env.server.server.Handler.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, w.Header().Get("Cache-Control"))
	assert.NotContains(t, w.Body.String(), "max_requests")
	events := readAuditEvents(t, env.cfg.AuditLogFile)
	require.Len(t, events, 1)
	assert.Equal(t, audit.ActorManagement, events[0].Actor)
}

func readAuditEvents(t *testing.T, path string) []audit.Event {
	t.Helper()
	file, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = file.Close() }()

	var events []audit.Event
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var event audit.Event
		require.NoError(t, json.Unmarshal(scanner.Bytes(), &event))
		events = append(events, event)
	}
	require.NoError(t, scanner.Err())
	return events
}
