package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"crypto/sha256"
	"encoding/hex"

	"github.com/google/uuid"
	"github.com/mfittko/gway/internal/logging"
	"github.com/mfittko/gway/internal/middleware"
	"github.com/mfittko/gway/internal/token"
	"github.com/mfittko/gway/internal/version"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// TransparentProxy implements the Proxy interface for transparent proxying
type TransparentProxy struct {
	config               ProxyConfig
	tokenValidator       TokenValidator
	projectStore         ProjectStore
	logger               *zap.Logger
	auditLogger          AuditLogger
	metrics              *ProxyMetrics
	requestMetrics       *requestMetrics // nil when ProxyConfig.ProjectMetrics and the spans are off
	tracer               trace.Tracer    // nil when the spans are off
	providerName         string          // for the spans
	proxy                *httputil.ReverseProxy
	upstream             *upstream // of the instance config
	httpServer           *http.Server
	shuttingDown         bool
	mu                   sync.RWMutex
	allowedMethodsHeader string // cached comma-separated allowed methods
	obsMiddleware        *middleware.ObservabilityMiddleware
	cache                httpCache
	cacheStatsAggregator *CacheStatsAggregator
}

// ProxyMetrics tracks proxy usage statistics
type ProxyMetrics struct {
	RequestCount      int64
	ErrorCount        int64
	TotalResponseTime time.Duration
	// Cache metrics (provider-agnostic counters)
	CacheHits   int64 // Cache hits (responses served from cache)
	CacheMisses int64 // Cache misses (responses fetched from upstream)
	CacheBypass int64 // Cache bypassed (e.g., due to authorization)
	CacheStores int64 // Cache stores (responses stored in cache)
	mu          sync.Mutex
}

// CacheMetricType represents the kind of cache metric to increment.
type CacheMetricType int

const (
	CacheMetricHit CacheMetricType = iota
	CacheMetricMiss
	CacheMetricBypass
	CacheMetricStore
)

// Metrics returns a copy of the current proxy metrics.
// Returns a value copy to ensure thread-safety when reading metrics.
func (p *TransparentProxy) Metrics() ProxyMetrics {
	// Defensive nil guard for p.metrics
	if p.metrics == nil {
		return ProxyMetrics{}
	}
	p.metrics.mu.Lock()
	defer p.metrics.mu.Unlock()
	// Return a copy to avoid race conditions when accessing fields
	return ProxyMetrics{
		RequestCount:      p.metrics.RequestCount,
		ErrorCount:        p.metrics.ErrorCount,
		TotalResponseTime: p.metrics.TotalResponseTime,
		CacheHits:         p.metrics.CacheHits,
		CacheMisses:       p.metrics.CacheMisses,
		CacheBypass:       p.metrics.CacheBypass,
		CacheStores:       p.metrics.CacheStores,
	}
}

// SetMetrics overwrites the current metrics (primarily for testing).
func (p *TransparentProxy) SetMetrics(m *ProxyMetrics) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.metrics = m
}

// Cache returns the HTTP cache instance for management operations.
// Returns nil if caching is disabled.
func (p *TransparentProxy) Cache() httpCache {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cache
}

// HTTPCacheStreamResponsesEnabled reports whether completed streaming responses
// are eligible for caching when the client explicitly opts in.
func (p *TransparentProxy) HTTPCacheStreamResponsesEnabled() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.config.HTTPCacheStreamResponses
}

// SetCacheStatsAggregator sets the cache stats aggregator for per-token cache hit tracking.
func (p *TransparentProxy) SetCacheStatsAggregator(agg *CacheStatsAggregator) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cacheStatsAggregator = agg
}

// ctxKeyCacheKey carries the lookup key of a request to modifyResponse, which stores nothing without a key.
const ctxKeyCacheKey contextKey = "cache_key"

// incrementCacheMetric safely increments the specified cache metric counter.
func (p *TransparentProxy) incrementCacheMetric(metric CacheMetricType) {
	p.metrics.mu.Lock()
	defer p.metrics.mu.Unlock()

	switch metric {
	case CacheMetricHit:
		p.metrics.CacheHits++
	case CacheMetricMiss:
		p.metrics.CacheMisses++
	case CacheMetricBypass:
		p.metrics.CacheBypass++
	case CacheMetricStore:
		p.metrics.CacheStores++
	}
}

// NewTransparentProxy creates a new proxy instance with an internally
// configured logger based on the provided ProxyConfig.
func NewTransparentProxy(config ProxyConfig, validator TokenValidator, store ProjectStore) (*TransparentProxy, error) {
	logger, err := logging.NewLogger(config.LogLevel, config.LogFormat, config.LogFile)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize logger: %w", err)
	}
	return NewTransparentProxyWithLogger(config, validator, store, logger)
}

// NewTransparentProxyWithObservability creates a new proxy with observability middleware.
func NewTransparentProxyWithObservability(config ProxyConfig, validator TokenValidator, store ProjectStore, obsCfg middleware.ObservabilityConfig) (*TransparentProxy, error) {
	logger, err := logging.NewLogger(config.LogLevel, config.LogFormat, config.LogFile)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize logger: %w", err)
	}
	return NewTransparentProxyWithLoggerAndObservability(config, validator, store, logger, obsCfg)
}

// defaultRequestTimeout applies when ProxyConfig.RequestTimeout is not positive.
const defaultRequestTimeout = 10 * time.Minute

// NewTransparentProxyWithLogger allows providing a custom logger. If logger is nil
// a new one is created based on the ProxyConfig.
func NewTransparentProxyWithLogger(config ProxyConfig, validator TokenValidator, store ProjectStore, logger *zap.Logger) (*TransparentProxy, error) {
	if logger == nil {
		var err error
		logger, err = logging.NewLogger(config.LogLevel, config.LogFormat, config.LogFile)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize logger: %w", err)
		}
	}

	if config.RequestTimeout <= 0 {
		config.RequestTimeout = defaultRequestTimeout
	}

	// Precompute allowed methods header
	allowedMethodsHeader := "GET, POST, PUT, PATCH, DELETE, OPTIONS"
	if len(config.AllowedMethods) > 0 {
		allowedMethodsHeader = strings.Join(config.AllowedMethods, ", ")
	}

	targetURL, err := url.Parse(config.TargetBaseURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse target base URL: %w", err)
	}

	proxy := &TransparentProxy{
		config:               config,
		tokenValidator:       validator,
		projectStore:         store,
		logger:               logger,
		metrics:              &ProxyMetrics{},
		allowedMethodsHeader: allowedMethodsHeader,
		upstream:             &upstream{baseURL: targetURL, allowedEndpoints: config.AllowedEndpoints, paramWhitelist: config.ParamWhitelist},
	}
	if config.ProjectMetrics {
		prices, err := loadModelPrices(config.ModelPrices)
		if err != nil {
			return nil, err
		}
		proxy.requestMetrics = newRequestMetrics(prices)
	}

	// Initialize HTTP cache (enabled only when HTTPCacheEnabled is true)
	if !config.HTTPCacheEnabled {
		logger.Info("HTTP cache disabled")
		proxy.cache = nil
	} else {
		if config.RedisCacheURL != "" {
			if opt, err := redis.ParseURL(config.RedisCacheURL); err == nil {
				// Tune Redis client defaults for cache workloads.
				// go-redis default pool sizing depends on GOMAXPROCS and can be too small
				// for bursty cache-hit traffic (especially when an ingress pins many
				// connections to a single pod).
				//
				// Env overrides:
				// - REDIS_CACHE_POOL_SIZE: int (e.g., 50, 100)
				// - REDIS_CACHE_TIMEOUT: duration (Go duration string, e.g., 1s, 250ms)
				//   Applies to dial/read/write.
				envPoolSize := 0
				if v := os.Getenv("REDIS_CACHE_POOL_SIZE"); v != "" {
					if n, convErr := strconv.Atoi(v); convErr == nil && n > 0 {
						envPoolSize = n
					}
				}
				if envPoolSize > 0 {
					// Env explicitly wins over redis:// URL options.
					opt.PoolSize = envPoolSize
				} else if opt.PoolSize < 50 {
					// Minimum default for cache workloads.
					opt.PoolSize = 50
				}

				timeout := 1 * time.Second
				if v := os.Getenv("REDIS_CACHE_TIMEOUT"); v != "" {
					if d, convErr := time.ParseDuration(v); convErr == nil && d > 0 {
						timeout = d
					}
				}
				if opt.DialTimeout == 0 {
					opt.DialTimeout = timeout
				}
				if opt.ReadTimeout == 0 {
					opt.ReadTimeout = timeout
				}
				if opt.WriteTimeout == 0 {
					opt.WriteTimeout = timeout
				}
				if opt.DialerRetries == 0 {
					// The go-redis default of 5 attempts multiplies the dial timeout on the request path.
					opt.DialerRetries = 1
				}

				client := redis.NewClient(opt)
				proxy.cache = newRedisCache(client, config.RedisCacheKeyPrefix)
				logger.Info(
					"HTTP cache enabled",
					zap.String("backend", "redis"),
					zap.String("redis_addr", opt.Addr),
					zap.Int("redis_pool_size", opt.PoolSize),
					zap.Duration("redis_dial_timeout", opt.DialTimeout),
					zap.Duration("redis_read_timeout", opt.ReadTimeout),
					zap.Duration("redis_write_timeout", opt.WriteTimeout),
				)
			} else {
				proxy.cache = newInMemoryCache()
				// The parse error quotes the URL with its password.
				logger.Warn("Failed to parse REDIS_CACHE_URL (or the URL built from REDIS_ADDR and REDIS_DB); falling back to in-memory cache")
			}
		} else {
			proxy.cache = newInMemoryCache()
			logger.Info("HTTP cache enabled", zap.String("backend", "in-memory"))
		}
	}

	// Initialize the reverse proxy
	reverseProxy := &httputil.ReverseProxy{
		// Unlike Director, Rewrite does not add X-Forwarded-For with the address of the client.
		Rewrite:        func(r *httputil.ProxyRequest) { proxy.director(r.Out) },
		ModifyResponse: proxy.modifyResponse,
		ErrorHandler:   proxy.errorHandler,
		Transport:      proxy.createTransport(),
		FlushInterval:  config.FlushInterval,
	}

	proxy.proxy = reverseProxy

	return proxy, nil
}

// NewTransparentProxyWithLoggerAndObservability creates a proxy with observability middleware using an existing logger.
func NewTransparentProxyWithLoggerAndObservability(config ProxyConfig, validator TokenValidator, store ProjectStore, logger *zap.Logger, obsCfg middleware.ObservabilityConfig) (*TransparentProxy, error) {
	p, err := NewTransparentProxyWithLogger(config, validator, store, logger)
	if err != nil {
		return nil, err
	}
	p.obsMiddleware = middleware.NewObservabilityMiddleware(obsCfg, logger)
	return p, nil
}

// NewTransparentProxyWithAudit creates a proxy with audit logging capabilities.
func NewTransparentProxyWithAudit(config ProxyConfig, validator TokenValidator, store ProjectStore, logger *zap.Logger, auditLogger AuditLogger, obsCfg middleware.ObservabilityConfig) (*TransparentProxy, error) {
	p, err := NewTransparentProxyWithLoggerAndObservability(config, validator, store, logger, obsCfg)
	if err != nil {
		return nil, err
	}
	p.auditLogger = auditLogger
	return p, nil
}

// director prepares the request to the provider
func (p *TransparentProxy) director(req *http.Request) {
	// Store original path in context for logging
	*req = *req.WithContext(context.WithValue(req.Context(), ctxKeyOriginalPath, req.URL.Path))

	// Update request URL
	target := upstreamFrom(req.Context()).baseURL
	req.URL.Scheme = target.Scheme
	req.URL.Host = target.Host
	req.Host = target.Host

	// Add proxy identification headers
	req.Header.Set("X-Proxy", "llm-proxy")
	req.Header.Set("X-Proxy-Version", version.Version)
	if pid, ok := req.Context().Value(ctxKeyProjectID).(string); ok {
		req.Header.Set("X-Proxy-ID", pid)
	}

	// Preserve or strip certain headers
	p.processRequestHeaders(req)

	// --- PATCH: Add X-UPSTREAM-REQUEST-START header ---
	upstreamStart := time.Now().UnixNano()
	req.Header.Set("X-UPSTREAM-REQUEST-START", strconv.FormatInt(upstreamStart, 10))

	if !p.logger.Core().Enabled(zap.DebugLevel) {
		return
	}

	p.logger.Debug("Proxying request", requestFields(req.Context(),
		zap.String("method", req.Method),
		zap.String("path", req.URL.Path),
		zap.String("project_id", req.Header.Get("X-Proxy-ID")),
	)...)
}

// withRequestID adds the ID to the context and to the request span.
func withRequestID(ctx context.Context, requestID string) context.Context {
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("llm_proxy.request.id", requestID))
	return context.WithValue(ctx, ctxKeyRequestID, requestID)
}

// requestFields returns more after the request ID and, with tracing on, the trace ID of the request.
func requestFields(ctx context.Context, more ...zap.Field) []zap.Field {
	requestID, _ := ctx.Value(ctxKeyRequestID).(string)
	fields := []zap.Field{zap.String("request_id", requestID)}
	if span := trace.SpanContextFromContext(ctx); span.IsValid() {
		fields = append(fields, zap.String("trace_id", span.TraceID().String()))
	}
	return append(fields, more...)
}

// processRequestHeaders handles the manipulation of request headers
func (p *TransparentProxy) processRequestHeaders(req *http.Request) {
	// Headers to remove for security/privacy reasons
	headersToRemove := []string{
		"OpenAI-Organization",      // The provider key selects who pays
		"OpenAI-Project",           // The provider key selects who pays
		"X-Forwarded-For",          // Remove client IP for privacy
		"Forwarded",                // Remove client IP for privacy
		"X-Forwarded",              // Remove client IP for privacy
		"True-Client-IP",           // Remove client IP for privacy
		"X-Cluster-Client-IP",      // Remove client IP for privacy
		"X-Envoy-External-Address", // Envoy and Istio
		"Fastly-Client-IP",         // Fastly
		"X-Real-IP",                // Remove client IP for privacy
		"CF-Connecting-IP",         // Cloudflare headers
		"CF-Connecting-IPv6",       // Cloudflare headers
		"CF-IPCountry",             // Cloudflare headers
		"X-Client-IP",              // Other proxies
		"X-Original-Forwarded-For", // Chain of proxies
		"Traceparent",              // Trace context stays inside
		"Tracestate",               // Trace context stays inside
		"Baggage",                  // Can hold user data
	}

	// Remove headers that shouldn't be passed to the upstream
	for _, header := range headersToRemove {
		req.Header.Del(header)
		req.Trailer.Del(header) // a chunked request can send the same names after its body
	}

	// If Content-Length is 0 and there's a body, let Go calculate the correct Content-Length
	if req.ContentLength == 0 && req.Body != nil {
		req.Header.Del("Content-Length")
	}

	// Ensure proper Accept header for SSE streaming if needed
	if isStreamingRequest(req) && req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "text/event-stream")
	}
}

// calculateCacheTTL determines the effective TTL for caching a response.
// It prefers TTL from response headers (when the response is cacheable),
// otherwise falls back to client-forced TTL from the request. It returns the
// chosen TTL and whether it came from the response headers.
func calculateCacheTTL(res *http.Response, req *http.Request, defaultTTL time.Duration, allowStreaming bool) (time.Duration, bool) {
	if res == nil || req == nil || variesOutsideCacheKey(res.Header) {
		return 0, false
	}
	respTTL := cacheTTLFromHeaders(res, defaultTTL)
	if respTTL > 0 {
		if !isResponseCacheable(res, allowStreaming) {
			return 0, false
		}
		return respTTL, true
	}
	forcedTTL := requestForcedCacheTTL(req)
	if forcedTTL > 0 {
		cc := responseCacheControl(res.Header)
		if cc.noStore || cc.privateCache || res.StatusCode != http.StatusOK {
			return 0, false
		}
		if isStreaming(res) && !allowStreaming {
			return 0, false
		}
		return forcedTTL, false
	}
	return 0, false
}

func (p *TransparentProxy) modifyResponse(res *http.Response) error {
	// Deferred, so that every answer has the CORS headers of its request and the cached copy has none.
	defer applyCORSResponseHeaders(res.Header, res.Request)

	// Set proxy headers (always)
	res.Header.Set("X-Proxy", "llm-proxy")

	// Attach basic timing + request ID headers before ReverseProxy writes headers to the client.
	// Note: ReverseProxy copies headers then calls WriteHeader, so post-WriteHeader mutations won't be visible.
	if res.Request != nil {
		firstRespAt := time.Now().UTC()
		ctx := context.WithValue(res.Request.Context(), ctxKeyProxyFirstRespAt, firstRespAt)
		ctx = context.WithValue(ctx, ctxKeyProxyFinalRespAt, firstRespAt)
		res.Request = res.Request.WithContext(ctx)

		setTimingHeaders(res, res.Request.Context())

		if requestID, ok := res.Request.Context().Value(ctxKeyRequestID).(string); ok && requestID != "" {
			res.Header.Set("X-Request-ID", requestID)
		}
		p.recordProviderAnswer(res)
	}

	// --- PATCH: Add X-UPSTREAM-REQUEST-STOP header ---
	upstreamStop := time.Now().UnixNano()
	res.Header.Set("X-UPSTREAM-REQUEST-STOP", strconv.FormatInt(upstreamStop, 10))

	// For streaming responses, skip heavy side effects unless streaming cache capture is enabled.
	if isStreaming(res) && !p.config.HTTPCacheStreamResponses {
		return nil
	}

	// NOTE: Response metadata extraction (X-OpenAI-*) is intentionally not performed here.
	// Reading/parsing response bodies in ModifyResponse can add latency/GC pressure on the hot path.
	// Metadata extraction for logging/observability is handled asynchronously in the observability middleware.

	// --- PATCH: Copy X-UPSTREAM-REQUEST-START from request to response ---
	if res.Request != nil {
		if v := res.Request.Header.Get("X-UPSTREAM-REQUEST-START"); v != "" {
			res.Header.Set("X-UPSTREAM-REQUEST-START", v)
		}
	}

	// Store in cache when enabled and request is cacheable
	if p.cache != nil && res.Request != nil {
		req := res.Request
		if req.Method == http.MethodGet || req.Method == http.MethodHead || req.Method == http.MethodPost {
			// Only cache successful responses
			if res.StatusCode < 200 || res.StatusCode >= 300 {
				res.Header.Set("X-CACHE-DEBUG", "status-not-cacheable")
				return nil
			}

			// Calculate effective TTL
			ttl, fromResponse := calculateCacheTTL(res, req, p.config.HTTPCacheDefaultTTL, p.config.HTTPCacheStreamResponses)
			if ttl <= 0 {
				res.Header.Set("X-CACHE-DEBUG", fmt.Sprintf("ttl-zero-ttl=%v-from-resp=%v", ttl, fromResponse))
				return nil
			}

			// Ensure Cache-Status preserves miss set by handler
			if res.Header.Get("Cache-Status") == "" {
				res.Header.Set("Cache-Status", "llm-proxy; miss")
			}

			key, _ := req.Context().Value(ctxKeyCacheKey).(string)
			if key == "" || endsWithConnection(res) {
				return nil
			}

			if !isStreaming(res) {
				bodyBytes, err := io.ReadAll(res.Body)
				if err == nil {
					_ = res.Body.Close()
					res.Body = io.NopCloser(bytes.NewReader(bodyBytes))

					// An empty decompressed body can be a cut one.
					cut := res.Uncompressed && len(bodyBytes) == 0
					if !cut && (p.config.HTTPCacheMaxObjectBytes == 0 || int64(len(bodyBytes)) <= p.config.HTTPCacheMaxObjectBytes) {
						headers := cloneHeadersForCache(res.Header)
						if !fromResponse {
							headers.Set("Cache-Control", fmt.Sprintf("public, max-age=%d", int(ttl.Seconds())))
						}
						cr := cachedResponse{
							statusCode: res.StatusCode,
							headers:    headers,
							body:       bodyBytes,
							expiresAt:  time.Now().Add(ttl),
						}
						p.cache.Set(key, cr)
						res.Header.Set("X-PROXY-CACHE", "stored")
						res.Header.Set("X-PROXY-CACHE-KEY", key)
						p.incrementCacheMetric(CacheMetricStore)
						if !fromResponse {
							res.Header.Set("Cache-Status", "llm-proxy; stored (forced)")
						} else {
							res.Header.Set("Cache-Status", "llm-proxy; stored")
						}
					}
				} else {
					res.Header.Set("X-CACHE-DEBUG", fmt.Sprintf("read-body-error=%v", err))
				}
			} else {
				res.Header.Set("X-CACHE-DEBUG", "streaming-response")
				maxBytes := p.config.HTTPCacheMaxObjectBytes
				if maxBytes <= 0 {
					maxBytes = 2 * 1024 * 1024 // default 2MB
				}
				headers := cloneHeadersForCache(res.Header)
				if !fromResponse {
					headers.Set("Cache-Control", fmt.Sprintf("public, max-age=%d", int(ttl.Seconds())))
				}
				expiresAt := time.Now().Add(ttl)
				orig := res.Body
				res.Body = newStreamingCapture(orig, maxBytes, func(buf []byte) {
					if len(buf) == 0 {
						return
					}
					p.cache.Set(key, cachedResponse{
						statusCode: res.StatusCode,
						headers:    headers,
						body:       append([]byte(nil), buf...),
						expiresAt:  expiresAt,
					})
					p.incrementCacheMetric(CacheMetricStore)
				})
			}
		}
	}

	// Set miss status if no cache status was set
	if res.Header.Get("Cache-Status") == "" {
		res.Header.Set("Cache-Status", "llm-proxy; miss")
	}

	return nil
}

// errorHandler handles errors that occur during proxying
func (p *TransparentProxy) errorHandler(w http.ResponseWriter, r *http.Request, err error) {
	logProxyTimings(p.logger, r.Context())

	// Check if there was a validation error
	if validationErr, ok := r.Context().Value(ctxKeyValidationError).(error); ok {
		p.handleValidationError(w, r, validationErr)
		return
	}

	// Handle different error types
	p.logger.Error("Proxy error", requestFields(r.Context(),
		zap.Error(err),
		zap.String("method", r.Method),
		zap.String("path", r.URL.Path))...)

	statusCode := http.StatusBadGateway
	errorResponse := ErrorResponse{
		Error: "Proxy error",
	}

	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		statusCode = http.StatusRequestEntityTooLarge
		errorResponse = requestTooLargeResponse

	// An HTTP/2 upstream call returns context.Canceled instead of the cancel cause.
	case errors.Is(err, context.DeadlineExceeded), errors.Is(context.Cause(r.Context()), context.DeadlineExceeded):
		statusCode = http.StatusGatewayTimeout
		errorResponse.Error = "Request timeout"
		errorResponse.Code = "timeout"

	case errors.Is(err, context.Canceled):
		statusCode = http.StatusRequestTimeout
		errorResponse.Error = "Request canceled"
		errorResponse.Code = "canceled"

	default:
		// Use default values
	}

	writeErrorResponseForRequest(w, r, statusCode, errorResponse)
}

var errNoAuthorization = errors.New("missing or invalid authorization header")

// handleValidationError answers a request whose token is missing or not valid, or whose token check failed
func (p *TransparentProxy) handleValidationError(w http.ResponseWriter, r *http.Request, err error) {
	requestID, _ := r.Context().Value(ctxKeyRequestID).(string)

	statusCode := http.StatusUnauthorized
	errorResponse := ErrorResponse{
		Error: "Authentication error",
	}

	// Check for specific token errors
	switch {
	case errors.Is(err, token.ErrTokenNotFound):
		errorResponse.Error = "Token not found"
		errorResponse.Code = "token_not_found"

	case errors.Is(err, token.ErrTokenInactive):
		errorResponse.Error = "Token is inactive"
		errorResponse.Code = "token_inactive"

	case errors.Is(err, token.ErrTokenExpired):
		errorResponse.Error = "Token has expired"
		errorResponse.Code = "token_expired"

	case errors.Is(err, token.ErrTokenRateLimit):
		statusCode = http.StatusTooManyRequests
		errorResponse.Error = "Rate limit exceeded"
		errorResponse.Code = "rate_limit_exceeded"

	// The texts of these errors describe only the header.
	case errors.Is(err, errNoAuthorization), errors.Is(err, token.ErrInvalidTokenFormat), errors.Is(err, token.ErrTokenDecodingFailed):
		errorResponse.Error = "Invalid token"
		errorResponse.Description = err.Error()
		errorResponse.Code = "invalid_token"

	// The client left, so the store did not fail. After a timeout of the proxy, the cause is DeadlineExceeded.
	case errors.Is(context.Cause(r.Context()), context.Canceled):
		statusCode = http.StatusRequestTimeout
		errorResponse.Error = "Request canceled"
		errorResponse.Code = "canceled"

	// The store failed. Its error can name hosts, so the answer does not contain it.
	default:
		statusCode = http.StatusServiceUnavailable
		errorResponse.Error = "Service temporarily unavailable"
		errorResponse.Code = "service_unavailable"
	}

	w.Header().Set("X-Request-ID", requestID)
	writeErrorResponseForRequest(w, r, statusCode, errorResponse)

	p.logger.Error("Validation error", requestFields(r.Context(), zap.Error(err))...)
}

// createTransport creates an HTTP transport with appropriate settings
func (p *TransparentProxy) createTransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          p.config.MaxIdleConns,
		MaxIdleConnsPerHost:   p.config.MaxIdleConnsPerHost,
		IdleConnTimeout:       p.config.IdleConnTimeout,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: p.config.ResponseHeaderTimeout,
	}
}

// getMaxBodyHashBytes returns the configured max body size for hashing, or a 1MB default.
func (p *TransparentProxy) getMaxBodyHashBytes() int64 {
	if p.config.HTTPCacheMaxObjectBytes > 0 {
		return p.config.HTTPCacheMaxObjectBytes
	}
	return 1024 * 1024
}

type readerWithCloser struct {
	r io.Reader
	c io.Closer
}

func (rc *readerWithCloser) Read(p []byte) (int, error) { return rc.r.Read(p) }
func (rc *readerWithCloser) Close() error               { return rc.c.Close() }

// prepareBodyHashForCaching reads the request body up to maxBytes,
// computes a SHA-256 hash, sets X-Body-Hash header, and restores the body.
// Returns true if successful, false if body exceeds limits or read fails.
func prepareBodyHashForCaching(r *http.Request, maxBytes int64, logger *zap.Logger) bool {
	if r.Body == nil || r.ContentLength < 0 || r.ContentLength > maxBytes {
		return false
	}

	originalBody := r.Body

	// Enforce a hard limit on how much we read from the body to avoid unbounded memory usage.
	// We read up to maxBytes+1 so we can detect if the body is larger than allowed.
	limitedReader := io.LimitReader(originalBody, maxBytes+1)
	bodyBytes, readErr := io.ReadAll(limitedReader)
	if readErr != nil {
		logger.Warn("Failed to read request body for hashing", zap.Error(readErr))
		// Restore the body with whatever we have read plus any remaining unread bytes.
		// Note: io.LimitReader stops after maxBytes+1 bytes and does not drain the underlying body.
		r.Body = &readerWithCloser{r: io.MultiReader(bytes.NewReader(bodyBytes), originalBody), c: originalBody}
		return false
	}

	if int64(len(bodyBytes)) > maxBytes {
		logger.Warn("Request body exceeds maxBytes for hashing; skipping body hash",
			zap.Int64("max_bytes", maxBytes),
			zap.Int64("read_bytes", int64(len(bodyBytes))),
		)
		// Restore the full body (the bytes we already consumed plus what remains unread).
		r.Body = &readerWithCloser{r: io.MultiReader(bytes.NewReader(bodyBytes), originalBody), c: originalBody}
		return false
	}

	// Body is within the allowed size. Restore it from the bytes we read and compute the hash.
	r.Body = &readerWithCloser{r: bytes.NewReader(bodyBytes), c: originalBody}
	sum := sha256.Sum256(bodyBytes)
	r.Header.Set("X-Body-Hash", hex.EncodeToString(sum[:]))
	return true
}

// inspectRequestBody records the requested model for the project metrics and the traces. For the event of
// an observed LLM call, it records the model and the number of image inputs. For all of them, it requests
// the usage chunk of a streamed chat completion.
// A body that is not a JSON object is forwarded unchanged.
func inspectRequestBody(r *http.Request) {
	info, observed := callInfoFrom(r.Context()), middleware.IsObserved(r.Context())
	if r.Body == nil || !strings.EqualFold(r.Method, http.MethodPost) {
		return
	}
	switch r.URL.Path {
	case "/v1/chat/completions", "/v1/responses", "/v1/messages":
	case "/v1/embeddings", "/v1/completions":
		observed = false // the events of these paths have no model
	default:
		return
	}
	if info == nil && !observed {
		return
	}

	originalBody := r.Body
	body, err := io.ReadAll(originalBody)
	if err != nil {
		// Repeat the error after the bytes that were read, so that the upstream request fails
		// and a shortened body never looks complete.
		failed, w := io.Pipe()
		_ = w.CloseWithError(err)
		r.Body = &readerWithCloser{r: io.MultiReader(bytes.NewReader(body), failed), c: originalBody}
		return
	}
	defer func() { r.Body = &readerWithCloser{r: bytes.NewReader(body), c: originalBody} }()

	var fields map[string]json.RawMessage
	// JSON null parses without an error and leaves the map nil.
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return
	}
	var model string
	_ = json.Unmarshal(fields["model"], &model) // a missing or non-string model stays empty
	if info != nil {
		info.model = model
	}
	if observed {
		middleware.SetRequestContent(r.Context(), model, countMessageImages(fields["messages"])+countMessageImages(fields["input"]))
	}

	if r.URL.Path != "/v1/chat/completions" {
		return
	}
	if rewritten := withIncludeUsage(fields); rewritten != nil {
		body = rewritten
		r.ContentLength = int64(len(body))
		r.Header.Set("Content-Length", strconv.Itoa(len(body)))
		r.TransferEncoding = nil
	}
}

// withIncludeUsage returns the encoded request with stream_options.include_usage set to true.
// It returns nil when the request is not streamed or already has an include_usage key, null included.
func withIncludeUsage(fields map[string]json.RawMessage) []byte {
	var stream bool
	if json.Unmarshal(fields["stream"], &stream) != nil || !stream {
		return nil
	}
	var options map[string]json.RawMessage
	if raw, ok := fields["stream_options"]; ok && json.Unmarshal(raw, &options) != nil {
		return nil // not an object, so the upstream decides
	}
	if _, ok := options["include_usage"]; ok {
		return nil
	}
	if options == nil {
		options = map[string]json.RawMessage{}
	}
	options["include_usage"] = json.RawMessage("true")
	encodedOptions, err := encodeRawFields(options)
	if err != nil {
		return nil
	}
	fields["stream_options"] = encodedOptions
	encoded, err := encodeRawFields(fields)
	if err != nil {
		return nil
	}
	return encoded
}

// encodeRawFields encodes fields without the HTML escaping that json.Marshal applies to raw values.
func encodeRawFields(fields map[string]json.RawMessage) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(fields)
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), err
}

// countMessageImages counts the image parts in the content arrays of a list of messages.
func countMessageImages(raw json.RawMessage) int {
	var messages any
	_ = json.Unmarshal(raw, &messages) // a missing list has no images
	list, _ := messages.([]any)
	count := 0
	for _, m := range list {
		message, _ := m.(map[string]any)
		count += countImageParts(message["content"])
	}
	return count
}

func countImageParts(content any) int {
	parts, _ := content.([]any)
	count := 0
	for _, p := range parts {
		part, _ := p.(map[string]any)
		switch part["type"] {
		case "image_url", "input_image", "image":
			count++
		case "tool_result":
			count += countImageParts(part["content"])
		}
	}
	return count
}

// upstream is the provider that serves one request. The checks of the path and the parameters, the cache key,
// the route label and the director read it from the request, so that they always use the same provider.
type upstream struct {
	baseURL          *url.URL
	allowedEndpoints []string
	paramWhitelist   map[string][]string
}

// upstreamFrom panics when ctx has no upstream, so that no provider key goes to a default address.
func upstreamFrom(ctx context.Context) *upstream {
	return ctx.Value(ctxKeyUpstream).(*upstream)
}

// authenticate refuses a request without a valid token or of an inactive project before anything reads its body.
// It puts the project and its upstream into the context and does not count the request as usage of the token.
// It also answers a CORS preflight, which has no token.
func (p *TransparentProxy) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := uuid.NewString()
		ctx := withRequestID(r.Context(), requestID)
		// Also add to shared logging context so middlewares can read it
		ctx = logging.WithRequestID(ctx, requestID)
		ctx = context.WithValue(ctx, ctxKeyProxyReceivedAt, time.Now().UTC())
		r = r.WithContext(ctx)

		// Set request header so observability/file logger can capture it (modifyResponse and handleValidationError set the response header)
		r.Header.Set("X-Request-ID", requestID)

		// Short-circuit OPTIONS requests: no auth required, respond with 204 and CORS headers
		if strings.EqualFold(r.Method, http.MethodOptions) {
			// Set CORS headers for preflight requests
			if origin := r.Header.Get("Origin"); origin != "" {
				w.Header().Set("Access-Control-Allow-Origin", "*")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				if reqHeaders := r.Header.Get("Access-Control-Request-Headers"); reqHeaders != "" {
					w.Header().Set("Access-Control-Allow-Headers", reqHeaders)
				} else {
					w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Requested-With")
				}
				w.Header().Set("Access-Control-Expose-Headers", "X-Request-ID, X-Proxy-ID, X-LLM-Proxy-Remote-Duration, X-LLM-Proxy-Remote-Duration-Ms")
				w.Header().Set("Access-Control-Max-Age", "86400") // 24 hours
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}

		tokenStr := extractTokenFromHeader(r.Header.Get("Authorization"))
		if tokenStr == "" {
			p.handleValidationError(w, r, errNoAuthorization)
			return
		}
		projectID, err := p.tokenValidator.ValidateToken(ctx, tokenStr)
		if err != nil {
			p.handleValidationError(w, r, err)
			return
		}
		ctx = context.WithValue(ctx, ctxKeyProjectID, projectID)
		ctx = context.WithValue(ctx, ctxKeyTokenID, tokenStr)
		ctx = context.WithValue(ctx, ctxKeyUpstream, p.upstream)
		ctx = context.WithValue(ctx, ctxKeyLogger, p.logger)
		r = r.WithContext(ctx)
		if info := callInfoFrom(ctx); info != nil {
			info.project = projectID
			info.route = upstreamFrom(ctx).route(r.URL)
		}

		if allowed, status, er := shouldAllowProject(ctx, p.config.EnforceProjectActive, p.projectStore, projectID, p.auditLogger, r); !allowed {
			writeErrorResponseForRequest(w, r, status, er)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Handler returns the HTTP handler for the proxy
func (p *TransparentProxy) Handler() http.Handler {
	baseHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		projectID, _ := r.Context().Value(ctxKeyProjectID).(string)
		tokenStr, _ := r.Context().Value(ctxKeyTokenID).(string)

		// Only the proxy may set the body hash of the cache key.
		r.Header.Del("X-Body-Hash")

		// Without this header, the transport asks for gzip itself and returns a plain body with readable
		// token counts. The cache key contains the header, so remove it before the lookup.
		if reportsUsage(r) {
			r.Header.Del("Accept-Encoding")
		}

		var (
			key      string // empty when the request must not use the cache
			cr       cachedResponse
			ok       bool // an entry for this request exists
			serveHit bool // the entry can be served without an upstream request
		)
		if p.cache != nil && (r.Method == http.MethodGet || r.Method == http.MethodHead ||
			(r.Method == http.MethodPost && hasClientCacheOptIn(r))) &&
			!connectionNamesKeyHeader(r.Header) &&
			(r.Method != http.MethodPost || prepareBodyHashForCaching(r, p.getMaxBodyHashBytes(), p.logger)) {
			key = CacheKeyFromRequest(r, projectID, upstreamFrom(r.Context()).baseURL.String())
			cr, ok = p.cache.Get(key)
			serveHit = ok && canServeCachedForRequest(r, cr.headers) && !wantsRevalidation(r)
		}
		// Only a request that goes to the provider counts as usage and publishes an event.
		if !serveHit {
			apiKey, err := p.projectStore.GetAPIKeyForProject(r.Context(), projectID)
			if err != nil {
				p.logger.Error("Upstream API key lookup failed", requestFields(r.Context(),
					zap.String("project_id", projectID),
					zap.Error(fmt.Errorf("failed to get API key: %w", err)),
				)...)
				writeErrorResponseForRequest(w, r, http.StatusServiceUnavailable, ErrorResponse{
					Error:       "Upstream authentication error",
					Code:        "upstream_auth_error",
					Description: "failed to load upstream API key",
				})
				return
			}
			if _, err := p.tokenValidator.ValidateTokenWithTracking(r.Context(), tokenStr); err != nil {
				p.handleValidationError(w, r, err)
				return
			}
			r.Header.Set("Authorization", "Bearer "+apiKey)
			middleware.SetCallerIdentity(r.Context(), projectID, tokenStr)
			inspectRequestBody(r)
		}
		r = r.WithContext(context.WithValue(r.Context(), ctxKeyCacheKey, key))
		info := callInfoFrom(r.Context())

		// Wrap the ResponseWriter to allow us to set headers at first/last byte
		rw := &timingResponseWriter{ResponseWriter: w}

		// Use the result of the lookup with conditional handling (ETag/Last-Modified)
		if p.cache != nil {
			if serveHit {
				if info != nil {
					info.source = sourceCache
				}
				// If the client provided conditionals, respond 304 when validators match
				if r.Method == http.MethodGet || r.Method == http.MethodHead {
					if conditionalRequestMatches(r, cr.headers) {
						for hk, hv := range cr.headers {
							for _, v := range hv {
								w.Header().Add(hk, v)
							}
						}
						applyCORSResponseHeaders(w.Header(), r)
						// Set fresh timing headers for conditional cache hit
						setFreshCacheTimingHeaders(w, time.Now())
						w.Header().Set("Cache-Status", "llm-proxy; conditional-hit")
						w.Header().Set("X-PROXY-CACHE", "conditional-hit")
						w.Header().Set("X-PROXY-CACHE-KEY", key)
						p.recordCacheHit(r) // Conditional hit counts as cache hit
						w.WriteHeader(http.StatusNotModified)
						return
					}
				}
				for hk, hv := range cr.headers {
					for _, v := range hv {
						w.Header().Add(hk, v)
					}
				}
				applyCORSResponseHeaders(w.Header(), r)
				// Set fresh timing headers for cache hit
				setFreshCacheTimingHeaders(w, time.Now())
				w.Header().Set("Cache-Status", "llm-proxy; hit")
				w.Header().Set("X-PROXY-CACHE", "hit")
				w.Header().Set("X-PROXY-CACHE-KEY", key)
				p.recordCacheHit(r)
				w.WriteHeader(cr.statusCode)
				if r.Method != http.MethodHead {
					_, _ = w.Write(cr.body)
				}
				return
			}
			if !ok {
				// No usable entry, or a request that must not use the cache - count as miss
				p.recordCacheMiss()
			} else if !canServeCachedForRequest(r, cr.headers) {
				// Authorization present but cached response not explicitly shared-cacheable
				w.Header().Set("Cache-Status", "llm-proxy; bypass")
				w.Header().Set("X-PROXY-CACHE", "bypass")
				w.Header().Set("X-PROXY-CACHE-KEY", key)
				p.incrementCacheMetric(CacheMetricBypass)
			}
			// Otherwise the client asks for revalidation. Its request goes to the upstream unchanged,
			// and modifyResponse stores a new answer. This is no miss.
			// Note: don't set miss status here; let modifyResponse handle cache status
			// w.Header().Set("Cache-Status", "llm-proxy; miss")
			// Do not set X-PROXY-CACHE(-KEY) on miss; only set definitive headers on hit/bypass/conditional-hit or store path
		}
		p.serveProvider(rw, r, info)
	})

	var handler http.Handler = baseHandler
	handler = p.ValidateRequestMiddleware()(handler)

	if p.obsMiddleware != nil {
		handler = p.obsMiddleware.Middleware()(handler)
	}

	// The observability middleware reads the start of the body, so the token check is outside of it.
	handler = p.authenticate(handler)

	// The body limit is outside the observability middleware, which already reads the body.
	handler = p.limitRequestBody(handler)

	handler = p.TimeoutMiddleware(p.config.RequestTimeout)(handler)

	return p.MetricsMiddleware()(handler)
}

// requestTooLargeResponse is the 413 answer for a body above MaxRequestSize.
var requestTooLargeResponse = ErrorResponse{Error: "Request body too large", Code: "request_too_large"}

// limitRequestBody answers 413 when the declared length is above MaxRequestSize.
// Reads beyond the limit of any other body fail with *http.MaxBytesError.
func (p *TransparentProxy) limitRequestBody(next http.Handler) http.Handler {
	limit := p.config.MaxRequestSize
	if limit <= 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > limit {
			writeErrorResponseForRequest(w, r, http.StatusRequestEntityTooLarge, requestTooLargeResponse)
			return
		}
		if r.Body != nil {
			// MaxBytesReader does not unwrap. With another writer than the one of the server,
			// the 413 answer waits for the rest of the body.
			serverWriter := w
			for {
				wrapper, ok := serverWriter.(interface{ Unwrap() http.ResponseWriter })
				if !ok {
					break
				}
				serverWriter = wrapper.Unwrap()
			}
			r.Body = http.MaxBytesReader(serverWriter, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

type timingResponseWriter struct {
	http.ResponseWriter
	firstByteOnce sync.Once
	firstByteAt   time.Time
	finalByteAt   time.Time
}

func (w *timingResponseWriter) Write(b []byte) (int, error) {
	now := time.Now().UTC()
	w.firstByteOnce.Do(func() {
		w.firstByteAt = now
		w.Header().Set("X-Proxy-First-Response-At", w.firstByteAt.Format(time.RFC3339Nano))
	})
	w.finalByteAt = now
	return w.ResponseWriter.Write(b)
}

func (w *timingResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// recordCacheMiss centralizes cache miss accounting to reduce duplication and
// ensure consistent metric semantics across all miss paths.
func (p *TransparentProxy) recordCacheMiss() {
	p.incrementCacheMetric(CacheMetricMiss)
}

// recordCacheHit records a cache hit for metrics and per-token tracking.
func (p *TransparentProxy) recordCacheHit(r *http.Request) {
	p.incrementCacheMetric(CacheMetricHit)
	// Record per-token cache hit if aggregator is configured
	if p.cacheStatsAggregator != nil {
		if tokenID, ok := r.Context().Value(ctxKeyTokenID).(string); ok && tokenID != "" {
			p.cacheStatsAggregator.RecordCacheHit(tokenID)
		}
	}
}

func setFreshCacheTimingHeaders(w http.ResponseWriter, now time.Time) {
	formatted := now.UTC().Format(time.RFC3339Nano)
	w.Header().Set("X-Proxy-Received-At", formatted)
	// For cache hits/conditional-hits, the full response is served immediately from cache.
	w.Header().Set("X-Proxy-First-Response-At", formatted)
	w.Header().Set("X-Proxy-Final-Response-At", formatted)
	w.Header().Set("Date", now.UTC().Format(http.TimeFormat))
}

func setTimingHeaders(res *http.Response, ctx context.Context) {
	if v := ctx.Value(ctxKeyProxyReceivedAt); v != nil {
		if t, ok := v.(time.Time); ok {
			res.Header.Set("X-Proxy-Received-At", t.Format(time.RFC3339Nano))
		}
	}
	if v := ctx.Value(ctxKeyProxySentBackendAt); v != nil {
		if t, ok := v.(time.Time); ok {
			res.Header.Set("X-Proxy-Sent-Backend-At", t.Format(time.RFC3339Nano))
		}
	}
	if v := ctx.Value(ctxKeyProxyFirstRespAt); v != nil {
		if t, ok := v.(time.Time); ok {
			res.Header.Set("X-Proxy-First-Response-At", t.Format(time.RFC3339Nano))
		}
	}
	if v := ctx.Value(ctxKeyProxyFinalRespAt); v != nil {
		if t, ok := v.(time.Time); ok {
			res.Header.Set("X-Proxy-Final-Response-At", t.Format(time.RFC3339Nano))
		}
	}
}

func logProxyTimings(logger *zap.Logger, ctx context.Context) {
	received, _ := ctx.Value(ctxKeyProxyReceivedAt).(time.Time)
	sent, _ := ctx.Value(ctxKeyProxySentBackendAt).(time.Time)
	first, _ := ctx.Value(ctxKeyProxyFirstRespAt).(time.Time)
	final, _ := ctx.Value(ctxKeyProxyFinalRespAt).(time.Time)
	if !received.IsZero() && !sent.IsZero() {
		logger.Debug("Proxy overhead (pre-backend)", requestFields(ctx, zap.Duration("duration", sent.Sub(received)))...)
	}
	if !sent.IsZero() && !first.IsZero() {
		logger.Debug("Backend latency (first byte)", requestFields(ctx, zap.Duration("duration", first.Sub(sent)))...)
	}
	if !first.IsZero() && !final.IsZero() {
		logger.Debug("Streaming duration", requestFields(ctx, zap.Duration("duration", final.Sub(first)))...)
	}
	if !received.IsZero() && !final.IsZero() {
		logger.Debug("Total proxy duration", requestFields(ctx, zap.Duration("duration", final.Sub(received)))...)
	}
}

// LoggingMiddleware logs request details
func (p *TransparentProxy) LoggingMiddleware() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			p.logger.Info("Request started", requestFields(r.Context(),
				zap.String("method", r.Method),
				zap.String("path", r.URL.Path),
				zap.String("remote_addr", r.RemoteAddr))...)

			// Create a response recorder to capture response details
			rec := &responseRecorder{
				ResponseWriter: w,
				statusCode:     http.StatusOK,
			}

			// Process request
			next.ServeHTTP(rec, r)

			// Log request completion
			duration := time.Since(start)
			p.logger.Info("Request completed", requestFields(r.Context(),
				zap.String("method", r.Method),
				zap.String("path", r.URL.Path),
				zap.Int("status", rec.statusCode),
				zap.Duration("duration", duration))...)
		})
	}
}

// listedParams returns the values of the top-level keys of a JSON object that whitelist names.
// A provider can read another value than the check when a listed key is present twice or in another
// letter case. ambiguous is then the listed name. The rest of the body is only checked for its syntax.
func listedParams(body []byte, whitelist map[string][]string) (values map[string]any, ambiguous string, err error) {
	// The two options keep the rules of encoding/json for the parts that the check does not read.
	dec := jsontext.NewDecoder(bytes.NewBuffer(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	start, err := dec.ReadToken()
	if err != nil {
		return nil, "", err
	}
	if start.Kind() != '{' {
		return nil, "", errors.New("not a JSON object")
	}
	values = map[string]any{}
	for dec.PeekKind() != '}' {
		key, err := dec.ReadToken()
		if err != nil {
			return nil, "", err
		}
		name := key.String()
		if _, listed := whitelist[name]; !listed {
			for param := range whitelist {
				// The smallest name, because the iteration order of a map is random.
				if strings.EqualFold(param, name) && (ambiguous == "" || param < ambiguous) {
					ambiguous = param
				}
			}
			if err := dec.SkipValue(); err != nil {
				return nil, "", err
			}
			continue
		}
		raw, err := dec.ReadValue()
		if err != nil {
			return nil, "", err
		}
		if _, twice := values[name]; twice {
			ambiguous = name
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, "", err
		}
		values[name] = value
	}
	if _, err := dec.ReadToken(); err != nil { // the closing brace
		return nil, "", err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, "", errors.New("data after the JSON object")
	}
	return values, ambiguous, nil
}

// ValidateRequestMiddleware validates the incoming request against allowed endpoints and methods
func (p *TransparentProxy) ValidateRequestMiddleware() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			up := upstreamFrom(r.Context())

			// --- Validation Scope: Only token, path, and method are validated here ---
			// Do not add API-specific validation or transformation logic here.

			// Check if method is allowed
			if !p.isMethodAllowed(r.Method) {
				p.logger.Warn("Method not allowed",
					zap.String("method", r.Method),
					zap.String("path", r.URL.Path))
				requestID, _ := r.Context().Value(ctxKeyRequestID).(string)
				w.Header().Set("X-Request-ID", requestID)
				writeErrorResponseForRequest(w, r, http.StatusMethodNotAllowed, ErrorResponse{
					Error: "Method not allowed",
					Code:  "method_not_allowed",
				})
				return
			}

			// Check if endpoint is allowed
			if _, ok := up.isEndpointAllowed(r.URL); !ok {
				p.logger.Warn("Endpoint not allowed",
					zap.String("method", r.Method),
					zap.String("path", r.URL.Path))
				writeErrorResponseForRequest(w, r, http.StatusNotFound, ErrorResponse{
					Error: "Endpoint not found",
					Code:  "endpoint_not_found",
				})
				return
			}

			// --- End of validation scope ---

			// --- Begin param whitelist validation ---
			// The client controls Content-Type, so the check does not depend on it.
			// EqualFold matches isMethodAllowed, which also admits "post".
			if strings.EqualFold(r.Method, http.MethodPost) && len(up.paramWhitelist) > 0 {
				// Read and buffer the body for validation and later proxying
				var bodyBytes []byte
				var err error
				if r.Body != nil {
					bodyBytes, err = io.ReadAll(r.Body)
				}
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					writeErrorResponseForRequest(w, r, http.StatusRequestEntityTooLarge, requestTooLargeResponse)
					return
				}
				if err != nil || len(bodyBytes) > 0 {
					var values map[string]any
					var ambiguous string
					if err == nil {
						values, ambiguous, err = listedParams(bodyBytes, up.paramWhitelist)
					}
					if err != nil {
						writeErrorResponseForRequest(w, r, http.StatusBadRequest, ErrorResponse{
							Error: "Request body must be a JSON object",
							Code:  "invalid_request_body",
						})
						return
					}
					if ambiguous != "" {
						writeErrorResponseForRequest(w, r, http.StatusBadRequest, ErrorResponse{
							Error: fmt.Sprintf("Send the parameter '%s' only once and with exactly this name", ambiguous),
							Code:  "param_not_allowed",
						})
						return
					}
					for param, allowed := range up.paramWhitelist {
						if val, ok := values[param]; ok {
							valStr := fmt.Sprintf("%v", val)
							found := false
							// Support glob expressions in allowed values
							for _, allowedVal := range allowed {
								if ok, _ := path.Match(allowedVal, valStr); ok {
									found = true
									break
								}
							}
							if !found {
								writeErrorResponseForRequest(w, r, http.StatusBadRequest, ErrorResponse{
									Error: fmt.Sprintf("Parameter '%s' value '%s' is not allowed. Allowed patterns: %v", param, valStr, allowed),
									Code:  "param_not_allowed",
								})
								return
							}
						}
					}
					// Restore the body for downstream handlers
					r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
				}
			}
			// --- End param whitelist validation ---

			// --- Begin CORS origin validation ---
			origin := r.Header.Get("Origin")
			originRequired := false
			for _, h := range p.config.RequiredHeaders {
				if strings.EqualFold(h, "origin") {
					originRequired = true
					break
				}
			}
			if originRequired {
				if origin == "" {
					writeErrorResponseForRequest(w, r, http.StatusBadRequest, ErrorResponse{
						Error: "Origin header required",
						Code:  "origin_required",
					})
					return
				}
				if len(p.config.AllowedOrigins) > 0 {
					allowed := false
					for _, o := range p.config.AllowedOrigins {
						if o == origin {
							allowed = true
							break
						}
					}
					if !allowed {
						writeErrorResponseForRequest(w, r, http.StatusForbidden, ErrorResponse{
							Error: "Origin not allowed",
							Code:  "origin_not_allowed",
						})
						return
					}
				}
			} else if origin != "" && len(p.config.AllowedOrigins) > 0 {
				allowed := false
				for _, o := range p.config.AllowedOrigins {
					if o == origin {
						allowed = true
						break
					}
				}
				if !allowed {
					writeErrorResponseForRequest(w, r, http.StatusForbidden, ErrorResponse{
						Error: "Origin not allowed",
						Code:  "origin_not_allowed",
					})
					return
				}
			}
			// --- End CORS origin validation ---

			// Continue to next middleware
			next.ServeHTTP(w, r)
		})
	}
}

// TimeoutMiddleware ends a call when the client gets no response data for the time of timeout.
// The time counts from the request start and again from each piece of response data.
// The limit cancels only the context that next receives, with the cause context.DeadlineExceeded.
// It also replaces the write deadline of the server, so only MetricsMiddleware may be outside of it.
func (p *TransparentProxy) TimeoutMiddleware(timeout time.Duration) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithCancelCause(r.Context())
			defer cancel(nil)
			timer := time.AfterFunc(timeout, func() { cancel(context.DeadlineExceeded) })
			defer timer.Stop()
			iw := &idleTimeoutWriter{ResponseWriter: w, timeout: timeout, timer: timer}
			iw.restart()
			next.ServeHTTP(iw, r.WithContext(ctx))
		})
	}
}

// idleTimeoutWriter restarts the idle limit of TimeoutMiddleware with each piece of response data.
type idleTimeoutWriter struct {
	http.ResponseWriter
	timeout time.Duration
	timer   *time.Timer
}

func (w *idleTimeoutWriter) restart() {
	w.timer.Reset(w.timeout)
	// The write deadline releases a Write to a client that stopped reading.
	// Writers without deadline support, such as httptest.ResponseRecorder, return an error.
	_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now().Add(w.timeout))
}

func (w *idleTimeoutWriter) WriteHeader(statusCode int) {
	w.restart()
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *idleTimeoutWriter) Write(b []byte) (int, error) {
	w.restart()
	return w.ResponseWriter.Write(b)
}

// Flush exists because the inner writers find it with a type assertion.
func (w *idleTimeoutWriter) Flush() {
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap gives http.ResponseController access to the wrapped writer.
func (w *idleTimeoutWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// Shutdown gracefully shuts down the proxy
func (p *TransparentProxy) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	p.shuttingDown = true
	p.mu.Unlock()

	p.logger.Info("Shutting down proxy")

	// If we have an HTTP server, shut it down
	if p.httpServer != nil {
		return p.httpServer.Shutdown(ctx)
	}

	return nil
}

// isMethodAllowed checks if a method is in the allowed list. An empty list denies every method.
func (p *TransparentProxy) isMethodAllowed(method string) bool {
	for _, allowed := range p.config.AllowedMethods {
		if strings.EqualFold(method, allowed) {
			return true
		}
	}

	return false
}

// isEndpointAllowed returns the entry of the allowed list that matches the path of u. An empty list denies every path.
// An entry matches exactly, or, when it ends in "/*", admits one or more further segments.
func (up *upstream) isEndpointAllowed(u *url.URL) (string, bool) {
	// The upstream receives the escaped path and may resolve dot segments or encoded
	// slashes, so a path that is not in its plain form is denied.
	if path.Clean(u.Path) != u.Path || strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") {
		return "", false
	}

	for _, endpoint := range up.allowedEndpoints {
		if u.Path == endpoint {
			return endpoint, true
		}
		// The clean path has no trailing slash, so a match on "/v1/images/" has a further segment.
		if prefix, ok := strings.CutSuffix(endpoint, "/*"); ok && strings.HasPrefix(u.Path, prefix+"/") {
			return endpoint, true
		}
	}

	return "", false
}

// route returns the label of u in the metrics and the traces.
func (up *upstream) route(u *url.URL) string {
	if endpoint, ok := up.isEndpointAllowed(u); ok {
		return endpoint
	}
	return labelOther
}

// responseRecorder is a wrapper for http.ResponseWriter that records the status code
type responseRecorder struct {
	http.ResponseWriter
	statusCode int
}

// WriteHeader records the status code and calls the wrapped ResponseWriter's WriteHeader method
func (r *responseRecorder) WriteHeader(statusCode int) {
	r.statusCode = statusCode
	r.ResponseWriter.WriteHeader(statusCode)
}

// Add Flush forwarding for streaming support
func (r *responseRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// extractTokenFromHeader extracts a token from an authorization header
func extractTokenFromHeader(authHeader string) string {
	if authHeader == "" {
		return ""
	}

	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) != 2 || strings.ToLower(parts[0]) != "bearer" {
		return ""
	}

	return strings.TrimSpace(parts[1])
}

// isStreaming checks if a response is a streaming response
func isStreaming(res *http.Response) bool {
	// Check Content-Type for SSE
	if strings.Contains(res.Header.Get("Content-Type"), "text/event-stream") {
		return true
	}

	// Check for chunked transfer encoding
	return strings.Contains(
		strings.ToLower(res.Header.Get("Transfer-Encoding")),
		"chunked",
	)
}

// isStreamingRequest checks if a request is intended for streaming
func isStreamingRequest(req *http.Request) bool {
	// Check for SSE Accept header
	if strings.Contains(req.Header.Get("Accept"), "text/event-stream") {
		return true
	}

	// Check query parameters for stream=true (common in OpenAI APIs)
	if req.URL.Query().Get("stream") == "true" {
		return true
	}

	// Check the request body for streaming flag
	// This is a heuristic and may need refinement for specific APIs
	// For OpenAI, the common pattern is POST with JSON containing "stream": true
	// But checking this would require reading the body, which we want to avoid
	// We'll just rely on the Accept header and query params for now

	return false
}
