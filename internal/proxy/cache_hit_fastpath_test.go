package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sofatutor/llm-proxy/internal/token"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestProxy_CacheHitAvoidsTrackingAndAPIKeyLookup(t *testing.T) {
	validator := &MockTokenValidator{}
	validator.On("ValidateToken", mock.Anything, "valid-token").Return("project-1", nil).Once()

	// Intentionally do NOT set expectations for ValidateTokenWithTracking.
	// If it is called, the mock will fail.

	store := &MockProjectStore{}
	// Intentionally do NOT set expectations for GetAPIKeyForProject.
	// A cache hit should not need upstream auth.

	cfg := ProxyConfig{
		TargetBaseURL:         "http://example.invalid",
		AllowedEndpoints:      []string{"/v1/test"},
		AllowedMethods:        []string{http.MethodGet},
		HTTPCacheEnabled:      true,
		HTTPCacheDefaultTTL:   60,
		EnforceProjectActive:  false,
		MaxIdleConns:          10,
		MaxIdleConnsPerHost:   10,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
	}

	p, err := NewTransparentProxyWithLogger(cfg, validator, store, zap.NewNop())
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "http://example.com/v1/test", nil)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer valid-token")

	key := CacheKeyFromRequest(req, "project-1")
	p.cache.Set(key, cachedResponse{
		statusCode: http.StatusOK,
		headers: http.Header{
			"Content-Type":  []string{"application/json"},
			"Cache-Control": []string{"public, max-age=60"},
		},
		body:      []byte(`{"ok":true}`),
		expiresAt: time.Now().Add(1 * time.Minute),
	})

	rr := httptest.NewRecorder()
	p.Handler().ServeHTTP(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, "llm-proxy; hit", rr.Header().Get("Cache-Status"))
	require.Equal(t, "hit", rr.Header().Get("X-PROXY-CACHE"))
	require.NotEmpty(t, rr.Header().Get("X-PROXY-CACHE-KEY"))
}

func TestProxy_POSTCacheHitAvoidsTracking(t *testing.T) {
	validator := &MockTokenValidator{}
	// Only expect ValidateToken (no tracking) to be called during cache hit.
	// The cache is manually pre-populated, so no actual upstream request occurs.
	validator.On("ValidateToken", mock.Anything, "valid-token").Return("project-1", nil).Once()

	// Intentionally do NOT set expectations for ValidateTokenWithTracking on cache hit.
	// If it is called during the cache hit, the mock will fail.

	store := &MockProjectStore{}
	// Intentionally do NOT set expectations for GetAPIKeyForProject during cache hit.

	cfg := ProxyConfig{
		TargetBaseURL:           "http://example.invalid",
		AllowedEndpoints:        []string{"/v1/chat/completions"},
		AllowedMethods:          []string{http.MethodPost},
		HTTPCacheEnabled:        true,
		HTTPCacheDefaultTTL:     60,
		HTTPCacheMaxObjectBytes: 1024 * 1024,
		EnforceProjectActive:    false,
		MaxIdleConns:            10,
		MaxIdleConnsPerHost:     10,
		IdleConnTimeout:         30 * time.Second,
		ResponseHeaderTimeout:   5 * time.Second,
	}

	p, err := NewTransparentProxyWithLogger(cfg, validator, store, zap.NewNop())
	require.NoError(t, err)

	// Manually pre-populate cache (no actual HTTP request made)
	// This simulates a cached response from a previous request
	reqBody := []byte(`{"model":"gpt-4","messages":[{"role":"user","content":"test"}]}`)
	req1 := httptest.NewRequest(http.MethodPost, "http://example.com/v1/chat/completions", bytes.NewReader(reqBody))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Authorization", "Bearer valid-token")
	req1.Header.Set("Cache-Control", "public, max-age=300") // Client cache opt-in
	req1.ContentLength = int64(len(reqBody))

	// Pre-populate cache with this exact request
	// We compute the hash manually to create the cache key
	sum := sha256.Sum256(reqBody)
	req1.Header.Set("X-Body-Hash", hex.EncodeToString(sum[:]))
	key := CacheKeyFromRequest(req1, "project-1")
	p.cache.Set(key, cachedResponse{
		statusCode: http.StatusOK,
		headers: http.Header{
			"Content-Type":  []string{"application/json"},
			"Cache-Control": []string{"public, max-age=300"},
		},
		body:      []byte(`{"id":"test","choices":[{"message":{"content":"cached"}}]}`),
		expiresAt: time.Now().Add(5 * time.Minute),
	})

	// Second request: hit the cache
	// Create a fresh request with the same body (do NOT set X-Body-Hash - let the proxy compute it)
	req2 := httptest.NewRequest(http.MethodPost, "http://example.com/v1/chat/completions", bytes.NewReader(reqBody))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer valid-token")
	req2.Header.Set("Cache-Control", "public, max-age=300") // Client cache opt-in
	req2.ContentLength = int64(len(reqBody))

	// Make the second request - should hit cache without calling ValidateTokenWithTracking
	rr := httptest.NewRecorder()
	p.Handler().ServeHTTP(rr, req2)

	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, "llm-proxy; hit", rr.Header().Get("Cache-Status"))
	require.Contains(t, rr.Body.String(), "cached")

	// Verify mock expectations were met (ValidateToken called once, ValidateTokenWithTracking never called)
	validator.AssertExpectations(t)
}

func TestPrepareBodyHashForCaching(t *testing.T) {
	logger := zap.NewNop()
	maxBytes := int64(1024)

	t.Run("nil_body", func(t *testing.T) {
		req := &http.Request{Body: nil, ContentLength: 10}
		result := prepareBodyHashForCaching(req, maxBytes, logger)
		require.False(t, result)
	})

	t.Run("negative_content_length", func(t *testing.T) {
		body := bytes.NewReader([]byte("test"))
		req := &http.Request{Body: http.NoBody, ContentLength: -1}
		result := prepareBodyHashForCaching(req, maxBytes, logger)
		require.False(t, result)
		require.NotNil(t, req.Body)
		_ = body // avoid unused warning
	})

	t.Run("content_length_exceeds_max", func(t *testing.T) {
		body := bytes.NewReader([]byte("test"))
		req := &http.Request{Body: io.NopCloser(body), ContentLength: maxBytes + 1}
		result := prepareBodyHashForCaching(req, maxBytes, logger)
		require.False(t, result)
	})

	t.Run("successful_hash", func(t *testing.T) {
		bodyContent := []byte("test body")
		closed := false
		body := &closeTrackingReadCloser{r: bytes.NewReader(bodyContent), closed: &closed}
		req := &http.Request{
			Body:          body,
			ContentLength: int64(len(bodyContent)),
			Header:        http.Header{},
		}
		result := prepareBodyHashForCaching(req, maxBytes, logger)
		require.True(t, result)

		// Verify hash was set correctly
		expectedHash := sha256.Sum256(bodyContent)
		require.Equal(t, hex.EncodeToString(expectedHash[:]), req.Header.Get("X-Body-Hash"))

		// Verify body was restored and readable
		restoredBody, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.Equal(t, bodyContent, restoredBody)

		require.NoError(t, req.Body.Close())
		require.True(t, closed)
	})

	t.Run("body_exceeds_limit_during_read", func(t *testing.T) {
		// Body claims to be small but is actually larger than maxBytes
		bodyContent := make([]byte, maxBytes+100)
		for i := range bodyContent {
			bodyContent[i] = byte('a')
		}
		closed := false
		body := &closeTrackingReadCloser{r: bytes.NewReader(bodyContent), closed: &closed}
		req := &http.Request{
			Body:          body,
			ContentLength: 100, // Lies about size
			Header:        http.Header{},
		}
		result := prepareBodyHashForCaching(req, maxBytes, logger)
		require.False(t, result)
		require.Empty(t, req.Header.Get("X-Body-Hash"))

		// Verify body was fully restored (bytes we consumed + unread remainder)
		restoredBody, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.Equal(t, bodyContent, restoredBody)

		require.NoError(t, req.Body.Close())
		require.True(t, closed)
	})

	t.Run("read_error_restores_body", func(t *testing.T) {
		// Create a reader that returns an error after some bytes
		errorReader := &errorAfterNBytesReader{
			data:   []byte("partial"),
			n:      7,
			count:  0,
			closed: false,
		}
		req := &http.Request{
			Body:          errorReader,
			ContentLength: 100,
			Header:        http.Header{},
		}
		result := prepareBodyHashForCaching(req, maxBytes, logger)
		require.False(t, result)
		require.Empty(t, req.Header.Get("X-Body-Hash"))

		// Verify body was restored with whatever bytes were read before the error.
		restoredBody, err := io.ReadAll(req.Body)
		require.Error(t, err)
		require.Equal(t, []byte("partial"), restoredBody)

		require.NoError(t, req.Body.Close())
		require.True(t, errorReader.closed)
	})

	t.Run("exact_max_bytes", func(t *testing.T) {
		bodyContent := make([]byte, maxBytes)
		for i := range bodyContent {
			bodyContent[i] = byte('b')
		}
		body := bytes.NewReader(bodyContent)
		req := &http.Request{
			Body:          io.NopCloser(body),
			ContentLength: maxBytes,
			Header:        http.Header{},
		}
		result := prepareBodyHashForCaching(req, maxBytes, logger)
		require.True(t, result)

		// Verify hash was set
		require.NotEmpty(t, req.Header.Get("X-Body-Hash"))
	})
}

type closeTrackingReadCloser struct {
	r      *bytes.Reader
	closed *bool
}

func (r *closeTrackingReadCloser) Read(p []byte) (int, error) { return r.r.Read(p) }
func (r *closeTrackingReadCloser) Close() error {
	*r.closed = true
	return nil
}

// errorAfterNBytesReader is a helper that returns data then an error
type errorAfterNBytesReader struct {
	data   []byte
	n      int
	count  int
	closed bool
}

func (r *errorAfterNBytesReader) Read(p []byte) (n int, err error) {
	if r.count >= r.n {
		return 0, io.ErrUnexpectedEOF
	}
	n = copy(p, r.data[r.count:])
	r.count += n
	if r.count >= r.n {
		return n, io.ErrUnexpectedEOF
	}
	return n, nil
}

func (r *errorAfterNBytesReader) Close() error {
	r.closed = true
	return nil
}

type cacheTokenStore struct {
	token.TokenStore
	tokens map[string]*token.TokenData
}

func (s *cacheTokenStore) GetTokenByToken(_ context.Context, tokenString string) (token.TokenData, error) {
	if td := s.tokens[tokenString]; td != nil {
		return *td, nil
	}
	return token.TokenData{}, token.ErrTokenNotFound
}

func (s *cacheTokenStore) IncrementTokenUsage(_ context.Context, tokenString string) error {
	td := s.tokens[tokenString]
	if td.IsRateLimited() {
		return token.ErrTokenRateLimit
	}
	td.RequestCount++
	return nil
}

type cacheProjectStore struct {
	stubProjectStore
	inactive map[string]bool
}

func (s *cacheProjectStore) GetAPIKeyForProject(_ context.Context, projectID string) (string, error) {
	return "key-" + projectID, nil
}

func (s *cacheProjectStore) GetProjectActive(_ context.Context, projectID string) (bool, error) {
	return !s.inactive[projectID], nil
}

// countingCache counts the reads and can hide the headers that allow shared use of an entry.
type countingCache struct {
	httpCache
	reads       int
	hideHeaders bool
}

func (c *countingCache) Get(key string) (cachedResponse, bool) {
	c.reads++
	cr, ok := c.httpCache.Get(key)
	if c.hideHeaders {
		cr.headers = nil
	}
	return cr, ok
}

// cacheFixture is a proxy with the real token validator and an upstream that answers with the
// API key and the first 10 bytes of the body.
type cacheFixture struct {
	t        *testing.T
	proxy    *TransparentProxy
	cache    *countingCache
	tokens   *cacheTokenStore
	projects *cacheProjectStore
	upstream atomic.Int32
}

func newCacheFixture(t *testing.T, writeHeader func(http.ResponseWriter), configure ...func(*ProxyConfig)) *cacheFixture {
	t.Helper()
	f := &cacheFixture{
		t:        t,
		tokens:   &cacheTokenStore{tokens: map[string]*token.TokenData{}},
		projects: &cacheProjectStore{inactive: map[string]bool{}},
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.upstream.Add(1)
		body, _ := io.ReadAll(r.Body)
		writeHeader(w)
		_, _ = io.WriteString(w, r.Header.Get("Authorization")+":"+string(body[:min(len(body), 10)]))
	}))
	t.Cleanup(upstream.Close)
	cfg := ProxyConfig{
		TargetBaseURL:        upstream.URL,
		AllowedEndpoints:     []string{"/v1/test"},
		AllowedMethods:       []string{http.MethodGet, http.MethodPost},
		HTTPCacheEnabled:     true,
		EnforceProjectActive: true,
	}
	for _, c := range configure {
		c(&cfg)
	}
	validator := token.NewCachedValidator(token.NewValidator(f.tokens), token.CacheOptions{TTL: time.Minute, MaxSize: 10})
	p, err := NewTransparentProxyWithLogger(cfg, validator, f.projects, zap.NewNop())
	require.NoError(t, err)
	f.cache = &countingCache{httpCache: p.cache}
	p.cache = f.cache
	f.proxy = p
	return f
}

func (f *cacheFixture) newToken(projectID string, maxRequests int) string {
	f.t.Helper()
	tokenString, err := token.GenerateToken()
	require.NoError(f.t, err)
	f.tokens.tokens[tokenString] = &token.TokenData{Token: tokenString, ProjectID: projectID, IsActive: true, MaxRequests: &maxRequests}
	return tokenString
}

// send sends a request with the given pairs of header names and values.
func (f *cacheFixture) send(method, target, tokenString string, body io.Reader, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	req.Header.Set("Authorization", "Bearer "+tokenString)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	f.proxy.Handler().ServeHTTP(w, req)
	return w
}

func upstreamHeader(pairs ...string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for i := 0; i < len(pairs); i += 2 {
			w.Header().Add(pairs[i], pairs[i+1])
		}
	}
}

const optIn = "public, max-age=60"

func TestHandler_CacheSeparatesProjects(t *testing.T) {
	for _, tt := range []struct {
		name     string
		method   string
		body     string
		upstream func(http.ResponseWriter)
		headers  []string
	}{
		{"lifetime from the upstream", http.MethodGet, "", upstreamHeader("Cache-Control", optIn), nil},
		{"lifetime from the upstream and Vary", http.MethodGet, "", upstreamHeader("Cache-Control", optIn, "Vary", "Accept"), []string{"Accept", "text/plain"}},
		{"forced lifetime", http.MethodGet, "", upstreamHeader(), []string{"Cache-Control", optIn}},
		{"POST with opt-in", http.MethodPost, "prompt", upstreamHeader(), []string{"Cache-Control", optIn}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newCacheFixture(t, tt.upstream)
			tokenA, tokenB := f.newToken("a", 0), f.newToken("b", 0)
			send := func(tokenString string) *httptest.ResponseRecorder {
				return f.send(tt.method, "/v1/test", tokenString, strings.NewReader(tt.body), tt.headers...)
			}

			require.Equal(t, "Bearer key-a:"+tt.body, send(tokenA).Body.String())
			hit := send(tokenA)
			require.Equal(t, "hit", hit.Header().Get("X-PROXY-CACHE"))
			require.Equal(t, "Bearer key-a:"+tt.body, hit.Body.String())

			require.Equal(t, "Bearer key-b:"+tt.body, send(tokenB).Body.String())
			require.Equal(t, int32(2), f.upstream.Load())
		})
	}
}

func TestHandler_CacheResultDecidesRequestCount(t *testing.T) {
	f := newCacheFixture(t, upstreamHeader("Cache-Control", optIn))
	limited := f.newToken("a", 3)
	send := func(target string, wantCache string, wantStatus, wantCount int, headers ...string) {
		t.Helper()
		w := f.send(http.MethodGet, target, limited, nil, headers...)
		require.Equal(t, wantStatus, w.Code)
		require.Equal(t, wantCache, w.Header().Get("X-PROXY-CACHE"))
		require.Equal(t, wantCount, f.tokens.tokens[limited].RequestCount)
	}

	send("/v1/test", "stored", http.StatusOK, 1)
	send("/v1/test", "hit", http.StatusOK, 1)
	send("/v1/test", "stored", http.StatusOK, 2, "Cache-Control", "no-cache")
	f.cache.hideHeaders = true
	w := f.send(http.MethodGet, "/v1/test", limited, nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Header().Values("X-PROXY-CACHE"), "bypass")
	require.Equal(t, 3, f.tokens.tokens[limited].RequestCount)
	f.cache.hideHeaders = false

	// The cached token data still passes ValidateToken, so only the tracking step can refuse.
	require.Equal(t, int32(3), f.upstream.Load())
	send("/v1/test?page=2", "", http.StatusTooManyRequests, 3)
	require.Equal(t, int32(3), f.upstream.Load())
}

func TestHandler_CacheControlOnTwoLinesIsAHit(t *testing.T) {
	f := newCacheFixture(t, upstreamHeader("Cache-Control", "max-age=60", "Cache-Control", "public"))
	tokenString := f.newToken("a", 0)
	for _, want := range []string{"stored", "hit"} {
		require.Equal(t, want, f.send(http.MethodGet, "/v1/test", tokenString, nil).Header().Get("X-PROXY-CACHE"))
	}
	require.Equal(t, int32(1), f.upstream.Load())
	require.Equal(t, 1, f.tokens.tokens[tokenString].RequestCount)
}

func TestHandler_NoEventWhenTrackingRefusesACacheableRequest(t *testing.T) {
	upstream := createMockAPIServer(t)
	defer upstream.Close()
	p, events := newObservedProxy(t, upstream.URL, true, func(cfg *ProxyConfig) { cfg.HTTPCacheEnabled = true })
	p.tokenValidator.(*MockTokenValidator).On("ValidateToken", mock.Anything, limitedToken).Return("p1", nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
	req.Header.Set("Authorization", "Bearer "+limitedToken)
	req.Header.Set("Cache-Control", optIn)
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, req)
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	requireNoEarlierEvent(t, p.Handler(), events)
}

func TestHandler_CacheNeedsValidTokenAndActiveProject(t *testing.T) {
	f := newCacheFixture(t, upstreamHeader("Cache-Control", optIn))
	valid := f.newToken("a", 0)
	require.Equal(t, http.StatusOK, f.send(http.MethodGet, "/v1/test", valid, nil).Code)

	f.cache.reads = 0
	unknown, err := token.GenerateToken()
	require.NoError(t, err)
	for _, tokenString := range []string{unknown, "malformed", ""} {
		require.Equal(t, http.StatusUnauthorized, f.send(http.MethodGet, "/v1/test", tokenString, nil).Code)
	}
	require.Zero(t, f.cache.reads)

	f.projects.inactive["a"] = true
	w := f.send(http.MethodGet, "/v1/test", valid, nil)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.NotContains(t, w.Body.String(), "key-a")
}

func TestHandler_ForcedLifetimeHasItsOwnEntry(t *testing.T) {
	f := newCacheFixture(t, upstreamHeader())
	tokenString := f.newToken("a", 0)
	send := func(headers ...string) string {
		return f.send(http.MethodGet, "/v1/test", tokenString, nil, headers...).Header().Get("X-PROXY-CACHE")
	}

	require.Equal(t, "stored", send("Cache-Control", optIn))
	require.Empty(t, send(), "a GET without opt-in goes to the upstream")
	require.Equal(t, "stored", send("Cache-Control", "public, max-age=30"), "another lifetime")
	require.Equal(t, "hit", send("Cache-Control", optIn))
	require.Equal(t, int32(3), f.upstream.Load())
}

func TestHandler_ForcedLifetimeRespectsUpstream(t *testing.T) {
	for _, tt := range []struct {
		name     string
		upstream func(http.ResponseWriter)
		stored   bool
	}{
		{"status 206", func(w http.ResponseWriter) { w.WriteHeader(http.StatusPartialContent) }, false},
		{"Vary *", upstreamHeader("Vary", "*"), false},
		{"Vary * in the second line", upstreamHeader("Vary", "Accept", "Vary", "*"), false},
		{"no-store", upstreamHeader("Cache-Control", "no-store"), false},
		{"private", upstreamHeader("Cache-Control", "private"), false},
		{"no-store in the second line", upstreamHeader("Cache-Control", "no-cache", "Cache-Control", "no-store"), false},
		{"private in the second line after a lifetime", upstreamHeader("Cache-Control", optIn, "Cache-Control", "private"), false},
		{"no-cache", upstreamHeader("Cache-Control", "no-cache"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newCacheFixture(t, tt.upstream)
			tokenString := f.newToken("a", 0)
			f.send(http.MethodGet, "/v1/test", tokenString, nil, "Cache-Control", optIn)
			second := f.send(http.MethodGet, "/v1/test", tokenString, nil, "Cache-Control", optIn)
			require.Equal(t, "Bearer key-a:", second.Body.String())
			if tt.stored {
				require.Equal(t, "hit", second.Header().Get("X-PROXY-CACHE"))
				require.Equal(t, int32(1), f.upstream.Load())
				return
			}
			require.Zero(t, f.proxy.Metrics().CacheStores)
			require.Equal(t, int32(2), f.upstream.Load())
		})
	}
}

func TestHandler_BodyHashOfTheClientIsIgnored(t *testing.T) {
	sum := sha256.Sum256([]byte("victim"))
	victimHash := hex.EncodeToString(sum[:])

	for _, tt := range []struct {
		name string
		body io.Reader
	}{
		{"chunked body", io.MultiReader(strings.NewReader("attack"))}, // hides the length
		{"body above the hash limit", strings.NewReader(strings.Repeat("a", 100))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newCacheFixture(t, upstreamHeader(), func(cfg *ProxyConfig) { cfg.HTTPCacheMaxObjectBytes = 64 })
			tokenString := f.newToken("a", 0)
			f.send(http.MethodPost, "/v1/test", tokenString, tt.body, "Cache-Control", optIn, "X-Body-Hash", victimHash)
			require.Zero(t, f.proxy.Metrics().CacheStores)

			victim := f.send(http.MethodPost, "/v1/test", tokenString, strings.NewReader("victim"), "Cache-Control", optIn)
			require.Equal(t, "Bearer key-a:victim", victim.Body.String())
			require.Equal(t, int32(2), f.upstream.Load())
		})
	}

	t.Run("GET", func(t *testing.T) {
		f := newCacheFixture(t, upstreamHeader("Cache-Control", optIn))
		tokenString := f.newToken("a", 0)
		f.send(http.MethodGet, "/v1/test", tokenString, nil, "X-Body-Hash", victimHash)
		require.Equal(t, "hit", f.send(http.MethodGet, "/v1/test", tokenString, nil).Header().Get("X-PROXY-CACHE"))
	})

	// ReverseProxy removes the headers that Connection names before the response is stored.
	for _, vary := range []string{"", "Accept"} {
		t.Run("Connection names the header, Vary "+vary, func(t *testing.T) {
			f := newCacheFixture(t, upstreamHeader("Vary", vary))
			tokenString := f.newToken("a", 0)
			send := func(body string) *httptest.ResponseRecorder {
				return f.send(http.MethodPost, "/v1/test", tokenString, strings.NewReader(body),
					"Cache-Control", optIn, "Accept", "text/plain", "Connection", "X-Body-Hash", "X-Body-Hash", victimHash)
			}
			require.Equal(t, "Bearer key-a:one", send("one").Body.String())
			require.Equal(t, "Bearer key-a:two", send("two").Body.String())
			for _, body := range []string{"one", "two"} {
				hit := send(body)
				require.Equal(t, "hit", hit.Header().Get("X-PROXY-CACHE"))
				require.Equal(t, "Bearer key-a:"+body, hit.Body.String())
			}
			require.Equal(t, int32(2), f.upstream.Load())
		})
	}
}
