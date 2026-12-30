package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sofatutor/llm-proxy/internal/audit"
	"github.com/sofatutor/llm-proxy/internal/eventbus"
	"github.com/sofatutor/llm-proxy/internal/middleware"
	"github.com/sofatutor/llm-proxy/internal/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// Invented values. The second letter makes every piece of four characters belong to one marker only.
const (
	validTokenMarker     = "QVA1QVB2QVC3QVD4QVE5QV"
	unknownTokenMarker   = "QHA1QHB2QHC3QHD4QHE5QH"
	exhaustedTokenMarker = "QMA1QMB2QMC3QMD4QME5QM"
	noPrefixMarker       = "QWA1QWB2QWC3QWD4QWE5QW"
	providerKeyMarker    = "QKA1QKB2QKC3QKD4QKE5QK"
	apiKeyHeaderMarker   = "QXA1QXB2QXC3QXD4QXE5QX"
	cookieMarker         = "QZA1QZB2QZC3QZD4QZE5QZ"
	unknownHeaderMarker  = "QUA1QUB2QUC3QUD4QUE5QU"
	queryMarker          = "QRA1QRB2QRC3QRD4QRE5QR"
	promptMarker         = "QPA1QPB2QPC3QPD4QPE5QP"
	answerMarker         = "QNA1QNB2QNC3QND4QNE5QN"
)

type logSecretsTokenStore struct {
	token.TokenStore
}

func (logSecretsTokenStore) GetTokenByToken(_ context.Context, tok string) (token.TokenData, error) {
	limit := 1
	switch tok {
	case token.TokenPrefix + validTokenMarker:
		return token.TokenData{Token: tok, ProjectID: "project-1", IsActive: true}, nil
	case token.TokenPrefix + exhaustedTokenMarker:
		return token.TokenData{Token: tok, ProjectID: "project-1", IsActive: true, RequestCount: limit, MaxRequests: &limit}, nil
	}
	return token.TokenData{}, token.ErrTokenNotFound
}

func (logSecretsTokenStore) IncrementTokenUsage(context.Context, string) error { return nil }

// newLogSecretsHandler builds the handler as the server does, with a debug log that the test can read.
func newLogSecretsHandler(t *testing.T, upstreamURL string) (http.Handler, *observer.ObservedLogs) {
	t.Helper()
	store := new(MockProjectStore)
	store.On("GetProjectActive", mock.Anything, "project-1").Return(true, nil)
	store.On("GetAPIKeyForProject", mock.Anything, "project-1").Return("sk-"+providerKeyMarker, nil)
	bus := eventbus.NewInMemoryEventBus(10)
	t.Cleanup(bus.Stop)
	core, logs := observer.New(zapcore.DebugLevel)

	p, err := NewTransparentProxyWithAudit(ProxyConfig{
		TargetBaseURL:        upstreamURL,
		AllowedEndpoints:     []string{"/v1/chat/completions"},
		AllowedMethods:       []string{http.MethodPost},
		EnforceProjectActive: true,
		HTTPCacheEnabled:     true,
	}, token.NewValidator(logSecretsTokenStore{}), store, zap.New(core), audit.NewNullLogger(),
		middleware.ObservabilityConfig{Enabled: true, EventBus: bus})
	require.NoError(t, err)
	return p.Handler(), logs
}

// renderLogs returns the messages and all fields of all entries as text.
func renderLogs(t *testing.T, logs *observer.ObservedLogs) string {
	t.Helper()
	encoder := zapcore.NewJSONEncoder(zap.NewDevelopmentEncoderConfig())
	var out strings.Builder
	for _, entry := range logs.All() {
		line, err := encoder.EncodeEntry(entry.Entry, entry.Context)
		require.NoError(t, err)
		out.WriteString(line.String())
	}
	return out.String()
}

// assertNoPartLogged fails if the log contains four consecutive characters of the secret, from any position.
func assertNoPartLogged(t *testing.T, log, name, secret string) {
	t.Helper()
	for i := 0; i+4 <= len(secret); i++ {
		if strings.Contains(log, secret[i:i+4]) {
			t.Errorf("log contains %q of the %s:\n%s", secret[i:i+4], name, log)
			return
		}
	}
}

func TestProxyLogs_ContainNoSecrets(t *testing.T) {
	tests := []struct {
		name       string
		credential string // the part of the Authorization value that must stay out of the log
		bearer     string
		cacheOptIn bool
		wantStatus int
		wantEntry  string
	}{
		{"successful request", validTokenMarker, "sk-" + validTokenMarker, false, http.StatusOK, "Proxying request"},
		{"rejected sk- token", unknownTokenMarker, "sk-" + unknownTokenMarker, false, http.StatusUnauthorized, "Validation error"},
		{"rejected value without prefix", noPrefixMarker, noPrefixMarker, false, http.StatusUnauthorized, "Validation error"},
		{"successful cache opt-in", validTokenMarker, "sk-" + validTokenMarker, true, http.StatusOK, "Proxying request"},
		{"rejected cache opt-in", noPrefixMarker, noPrefixMarker, true, http.StatusUnauthorized, "Validation error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var received *http.Request
			var receivedBody []byte
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received = r
				receivedBody, _ = io.ReadAll(r.Body)
				_, _ = io.WriteString(w, `{"answer":"`+answerMarker+`"}`)
			}))
			defer upstream.Close()
			handler, logs := newLogSecretsHandler(t, upstream.URL)

			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?key="+queryMarker,
				strings.NewReader(`{"prompt":"`+promptMarker+`"}`))
			req.Header.Set("Authorization", "Bearer "+tt.bearer)
			req.Header.Set("X-Api-Key", apiKeyHeaderMarker)
			req.Header.Set("Cookie", "session="+cookieMarker)
			req.Header.Set("X-Unknown", unknownHeaderMarker)
			if tt.cacheOptIn {
				req.Header.Set("Cache-Control", "public, max-age=60")
			}
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			require.Equal(t, tt.wantStatus, rr.Code)
			if tt.wantStatus == http.StatusOK {
				// The secrets went through the proxy, so their absence in the log means something.
				require.NotNil(t, received)
				require.Equal(t, "Bearer sk-"+providerKeyMarker, received.Header.Get("Authorization"))
				require.Equal(t, queryMarker, received.URL.Query().Get("key"))
				require.Contains(t, string(receivedBody), promptMarker)
				require.Contains(t, rr.Body.String(), answerMarker)
			} else {
				require.Nil(t, received)
			}
			require.Equal(t, 1, logs.FilterMessage(tt.wantEntry).Len())

			log := renderLogs(t, logs)
			for name, secret := range map[string]string{
				"provider key":         providerKeyMarker,
				"Authorization header": tt.credential,
				"X-Api-Key header":     apiKeyHeaderMarker,
				"Cookie header":        cookieMarker,
				"unknown header":       unknownHeaderMarker,
				"query string":         queryMarker,
				"prompt":               promptMarker,
				"answer":               answerMarker,
			} {
				assertNoPartLogged(t, log, name, secret)
			}
		})
	}
}

func TestProxyResponses_HaveOneRequestID(t *testing.T) {
	tests := []struct {
		name        string
		bearer      string
		cacheOptIn  bool
		upstreamIDs []string
		wantStatus  int
		wantEntry   string
	}{
		{"unknown token", "sk-" + unknownTokenMarker, false, nil, http.StatusUnauthorized, "Validation error"},
		{"unknown token with cache opt-in", "sk-" + unknownTokenMarker, true, nil, http.StatusUnauthorized, "Validation error"},
		{"rate limited token", "sk-" + exhaustedTokenMarker, false, nil, http.StatusTooManyRequests, "Validation error"},
		{"success", "sk-" + validTokenMarker, false, nil, http.StatusOK, "Proxying request"},
		{"success with IDs of the upstream", "sk-" + validTokenMarker, false, []string{"upstream-1", "upstream-2"}, http.StatusOK, "Proxying request"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for _, id := range tt.upstreamIDs {
					w.Header().Add("X-Request-ID", id)
				}
				_, _ = io.WriteString(w, `{}`)
			}))
			defer upstream.Close()
			handler, logs := newLogSecretsHandler(t, upstream.URL)

			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{}`))
			req.Header.Set("Authorization", "Bearer "+tt.bearer)
			if tt.cacheOptIn {
				req.Header.Set("Cache-Control", "public, max-age=60")
			}
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			require.Equal(t, tt.wantStatus, rr.Code)
			entries := logs.FilterMessage(tt.wantEntry).All()
			require.Len(t, entries, 1)
			requestID := entries[0].ContextMap()["request_id"]
			require.NotEmpty(t, requestID)
			ids := rr.Result().Header.Values("X-Request-ID")
			require.Len(t, ids, 1)
			assert.Equal(t, requestID, ids[0])
		})
	}
}

func TestNewTransparentProxy_MalformedRedisURLIsNotLogged(t *testing.T) {
	const passwordMarker = "QSA1QSB2QSC3QSD4QSE5QS"
	core, logs := observer.New(zapcore.DebugLevel)
	p, err := NewTransparentProxyWithLogger(ProxyConfig{
		TargetBaseURL:    "http://127.0.0.1",
		HTTPCacheEnabled: true,
		RedisCacheURL:    "redis://cacheuser:" + passwordMarker + "@cachehost.invalid:notaport/0",
	}, &MockTokenValidator{}, &MockProjectStore{}, zap.New(core))
	require.NoError(t, err)

	warnings := logs.FilterLevelExact(zapcore.WarnLevel).All()
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0].Message, "REDIS_CACHE_URL")
	log := renderLogs(t, logs)
	assertNoPartLogged(t, log, "Redis password", passwordMarker)
	for _, part := range []string{"redis://", "cacheuser", "cachehost", "notaport"} {
		assert.NotContains(t, log, part)
	}
	assert.IsType(t, &inMemoryCache{}, p.cache)
}
