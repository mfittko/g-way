package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mfittko/gway/internal/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// storeErrorTokenStore answers each lookup with data or readErr, and each increment with incrementErr.
type storeErrorTokenStore struct {
	token.TokenStore
	data                  token.TokenData
	readErr, incrementErr error
	wait                  bool // wait for the end of the request, as a database that hangs
}

func (s storeErrorTokenStore) GetTokenByToken(ctx context.Context, _ string) (token.TokenData, error) {
	if s.wait {
		<-ctx.Done()
		return token.TokenData{}, ctx.Err()
	}
	return s.data, s.readErr
}

func (s storeErrorTokenStore) IncrementTokenUsage(context.Context, string) error {
	return s.incrementErr
}

func TestStoreErrors_TokenCheck(t *testing.T) {
	const (
		good        = "Bearer sk-" + validTokenMarker
		unavailable = `{"error":"Service temporarily unavailable","code":"service_unavailable"}`
	)
	outage := errors.New("failed to connect to `user=gway database=gway`: 10.1.2.3:5432 (db.internal): connection refused")
	past, limit := time.Now().Add(-time.Hour), 1
	active := token.TokenData{ProjectID: "project-1", IsActive: true}

	tests := []struct {
		name          string
		authorization string
		store         storeErrorTokenStore
		clientLeaves  bool
		wantStatus    int
		wantBody      string
	}{
		{"no header", "", storeErrorTokenStore{}, false, 401,
			`{"error":"Invalid token","code":"invalid_token","description":"missing or invalid authorization header"}`},
		{"wrong length", "Bearer sk-short", storeErrorTokenStore{readErr: outage}, false, 401,
			`{"error":"Invalid token","code":"invalid_token","description":"invalid token format: invalid token format"}`},
		{"wrong characters", "Bearer sk-!!!!!!!!!!!!!!!!!!!!!!", storeErrorTokenStore{readErr: outage}, false, 401,
			`{"error":"Invalid token","code":"invalid_token","description":"invalid token format: token decoding failed: failed to decode token: illegal base64 data at input byte 0"}`},
		{"unknown", good, storeErrorTokenStore{readErr: token.ErrTokenNotFound}, false, 401,
			`{"error":"Token not found","code":"token_not_found"}`},
		{"inactive", good, storeErrorTokenStore{}, false, 401,
			`{"error":"Token is inactive","code":"token_inactive"}`},
		{"expired", good, storeErrorTokenStore{data: token.TokenData{IsActive: true, ExpiresAt: &past}}, false, 401,
			`{"error":"Token has expired","code":"token_expired"}`},
		{"over the limit", good, storeErrorTokenStore{data: token.TokenData{IsActive: true, RequestCount: 1, MaxRequests: &limit}}, false, 429,
			`{"error":"Rate limit exceeded","code":"rate_limit_exceeded"}`},
		{"read fails", good, storeErrorTokenStore{readErr: outage}, false, 503, unavailable},
		{"count fails", good, storeErrorTokenStore{data: active, incrementErr: outage}, false, 503, unavailable},
		{"database hangs", good, storeErrorTokenStore{wait: true}, false, 503, unavailable},
		{"client leaves", good, storeErrorTokenStore{wait: true}, true, 408,
			`{"error":"Request canceled","code":"canceled"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zapcore.ErrorLevel)
			projects := new(MockProjectStore)
			projects.On("GetAPIKeyForProject", mock.Anything, "project-1").Return("key", nil)
			p, err := NewTransparentProxyWithLogger(ProxyConfig{
				TargetBaseURL:    "http://provider.invalid",
				AllowedEndpoints: []string{"/v1/models"},
				AllowedMethods:   []string{http.MethodGet},
				RequestTimeout:   50 * time.Millisecond,
			}, token.NewValidator(tt.store), projects, zap.New(core))
			require.NoError(t, err)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.clientLeaves {
				cancel()
			}
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/models", nil)
			if tt.authorization != "" {
				r.Header.Set("Authorization", tt.authorization)
			}
			w := httptest.NewRecorder()
			p.Handler().ServeHTTP(w, r)

			assert.Equal(t, tt.wantStatus, w.Code)
			assert.JSONEq(t, tt.wantBody, w.Body.String())
			if tt.wantStatus == 503 {
				cause := "db.internal"
				if tt.store.wait {
					cause = "context canceled"
				}
				assert.Contains(t, renderLogs(t, logs), cause)
			}
		})
	}
}

func TestStoreErrors_ProjectCheckIsLogged(t *testing.T) {
	core, logs := observer.New(zapcore.ErrorLevel)
	store := new(MockProjectStore)
	store.On("GetProjectActive", mock.Anything, "project-1").Return(false, errors.New("outage"))
	p, err := NewTransparentProxyWithLogger(ProxyConfig{
		TargetBaseURL:        "http://provider.invalid",
		AllowedEndpoints:     []string{"/v1/models"},
		AllowedMethods:       []string{http.MethodGet},
		EnforceProjectActive: true,
	}, token.NewValidator(storeErrorTokenStore{data: token.TokenData{ProjectID: "project-1", IsActive: true}}), store, zap.New(core))
	require.NoError(t, err)

	r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	r.Header.Set("Authorization", "Bearer sk-"+validTokenMarker)
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, r)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.NotContains(t, w.Body.String(), "outage")
	require.Equal(t, 1, logs.Len())
	fields := logs.All()[0].ContextMap()
	assert.Equal(t, "project-1", fields["project_id"])
	assert.Equal(t, "outage", fields["error"])
	assert.NotEmpty(t, fields["request_id"])
}
