package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/textproto"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CacheKeyPrefix returns the first part of the key of every cache entry for the method and URL,
// for all projects and header values.
func CacheKeyPrefix(method string, u *url.URL) string {
	// A query that does not parse goes to the upstream unchanged, so the key uses it unchanged.
	query := u.RawQuery
	if values, err := url.ParseQuery(u.RawQuery); err == nil {
		query = values.Encode()
	}
	// Host/scheme are intentionally excluded to keep keys stable across proxy ↔ upstream phases.
	sum := sha256.Sum256([]byte(method + "|" + u.Path + "|" + query))
	return hex.EncodeToString(sum[:]) + "|"
}

// generateCacheKey builds the key "<hash of method, path and query>|<project ID>|<hash of the header values>",
// followed by X-Body-Hash and the TTL that the client asks for (public, max-age/s-maxage), if present.
// The TTL part keeps an entry with a client-chosen lifetime away from requests that did not ask for it.
// The caller must make sure that X-Body-Hash was computed by the proxy.
func generateCacheKey(r *http.Request, projectID string, headersToInclude []string) string {
	baseKey := CacheKeyPrefix(r.Method, r.URL) + projectID + "|"

	// Include selected request header values (normalized) deterministically
	vb := strings.Builder{}
	if len(headersToInclude) > 0 {
		for _, hk := range headersToInclude {
			if v := r.Header.Get(hk); v != "" {
				vb.WriteString(strings.ToLower(hk))
				vb.WriteString(":")
				vb.WriteString(strings.TrimSpace(v))
				vb.WriteString("|")
			}
		}
	}
	vsum := sha256.Sum256([]byte(vb.String()))

	final := strings.Builder{}
	final.WriteString(baseKey)
	final.WriteString(hex.EncodeToString(vsum[:]))

	if r.Header.Get("X-Body-Hash") != "" {
		final.WriteString("|body=")
		final.WriteString(r.Header.Get("X-Body-Hash"))
	}

	cc := parseCacheControl(r.Header.Get("Cache-Control"))
	if cc.publicCache && (cc.sMaxAge > 0 || cc.maxAge > 0) {
		final.WriteString("|ttl=")
		if cc.sMaxAge > 0 {
			final.WriteString("smax=")
			final.WriteString(strconv.Itoa(cc.sMaxAge))
		} else {
			final.WriteString("max=")
			final.WriteString(strconv.Itoa(cc.maxAge))
		}
	}

	return final.String()
}

// CacheKeyFromRequest returns the key that a request of the project looks up.
func CacheKeyFromRequest(r *http.Request, projectID string) string {
	// Conservative subset until per-response Vary handling is applied by caller
	return generateCacheKey(r, projectID, []string{"Accept", "Accept-Encoding", "Accept-Language"})
}

// CacheKeyFromRequestWithVary generates a cache key using the specified Vary header
// from the upstream response. This enables per-response driven cache key generation.
//
// Behavior:
//   - When vary is empty or "*", this function returns a key that ignores header values
//     (treated as "no vary" for key generation purposes).
//   - Header names parsed from vary are normalized to canonical MIME header names.
func CacheKeyFromRequestWithVary(r *http.Request, projectID, vary string) string {
	var headers []string
	if vary != "" && vary != "*" {
		headers = parseVaryHeader(vary)
		sort.Strings(headers) // ensure consistent ordering
	}
	return generateCacheKey(r, projectID, headers)
}

// parseVaryHeader parses a Vary header value and returns the list of header names.
// It handles comma-separated values and normalizes header names.
func parseVaryHeader(vary string) []string {
	if vary == "" || vary == "*" {
		return nil
	}

	var headers []string
	parts := strings.Split(vary, ",")
	for _, part := range parts {
		header := strings.TrimSpace(part)
		if header != "" {
			headers = append(headers, normalizeHeaderName(header))
		}
	}
	return headers
}

// normalizeHeaderName canonicalizes a header name for consistent lookups.
func normalizeHeaderName(name string) string {
	return textproto.CanonicalMIMEHeaderKey(name)
}

func isResponseCacheable(res *http.Response, allowStreaming bool) bool {
	if res == nil {
		return false
	}
	cc := responseCacheControl(res.Header)
	if cc.noStore || cc.privateCache {
		return false
	}
	// Cacheable status codes (basic set)
	switch res.StatusCode {
	case 200, 203, 301, 308, 404, 410:
		// ok
	default:
		return false
	}
	// If Authorization was present on request, require explicit shared cache directives
	if res.Request != nil {
		if res.Request.Header.Get("Authorization") != "" {
			if !cc.publicCache && cc.sMaxAge <= 0 {
				return false
			}
		}
	}
	// Streaming responses are only cacheable when explicitly enabled.
	if strings.Contains(res.Header.Get("Content-Type"), "text/event-stream") && !allowStreaming {
		return false
	}
	if res.Header.Get("Vary") == "*" {
		return false
	}
	return true
}

type cacheControl struct {
	noStore      bool
	noCache      bool
	mustReval    bool
	maxAge       int
	sMaxAge      int
	publicCache  bool
	privateCache bool
}

func parseCacheControl(v string) cacheControl {
	cc := cacheControl{}
	parts := strings.Split(v, ",")
	for _, p := range parts {
		p = strings.TrimSpace(strings.ToLower(p))
		switch {
		case p == "no-store":
			cc.noStore = true
		case p == "no-cache":
			cc.noCache = true
		case p == "must-revalidate":
			cc.mustReval = true
		case p == "public":
			cc.publicCache = true
		case p == "private":
			cc.privateCache = true
		case strings.HasPrefix(p, "s-maxage="):
			cc.sMaxAge = atoiSafe(strings.TrimPrefix(p, "s-maxage="))
		case strings.HasPrefix(p, "max-age="):
			cc.maxAge = atoiSafe(strings.TrimPrefix(p, "max-age="))
		}
	}
	return cc
}

// responseCacheControl parses all Cache-Control lines of the response headers.
func responseCacheControl(headers http.Header) cacheControl {
	return parseCacheControl(strings.Join(headers.Values("Cache-Control"), ","))
}

func cacheTTLFromHeaders(res *http.Response, defaultTTL time.Duration) time.Duration {
	cc := responseCacheControl(res.Header)
	if cc.noStore {
		return 0
	}
	if cc.sMaxAge > 0 {
		return time.Duration(cc.sMaxAge) * time.Second
	}
	if cc.maxAge > 0 {
		return time.Duration(cc.maxAge) * time.Second
	}
	if defaultTTL > 0 && (cc.publicCache || (!cc.privateCache && !cc.noCache)) {
		return defaultTTL
	}
	return 0
}

// requestForcedCacheTTL returns a TTL requested by the client via Cache-Control
// when the client explicitly asks for shared caching (public) and provides a TTL.
// This is primarily used for benchmarking when upstream does not send cache hints.
func requestForcedCacheTTL(req *http.Request) time.Duration {
	if req == nil {
		return 0
	}
	cc := parseCacheControl(req.Header.Get("Cache-Control"))
	if !cc.publicCache {
		return 0
	}
	if cc.sMaxAge > 0 {
		return time.Duration(cc.sMaxAge) * time.Second
	}
	if cc.maxAge > 0 {
		return time.Duration(cc.maxAge) * time.Second
	}
	return 0
}

func atoiSafe(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch < '0' || ch > '9' {
			break
		}
		n = n*10 + int(ch-'0')
	}
	return n
}

func cloneHeadersForCache(h http.Header) http.Header {
	// Drop hop-by-hop headers and request-specific timing headers
	drop := map[string]struct{}{
		// Hop-by-hop headers (RFC 2616)
		"Connection":          {},
		"Keep-Alive":          {},
		"Proxy-Authenticate":  {},
		"Proxy-Authorization": {},
		"TE":                  {},
		"Trailers":            {},
		"Transfer-Encoding":   {},
		"Upgrade":             {},
		// Request-specific timing headers (not cacheable)
		"X-Upstream-Request-Start":  {},
		"X-Upstream-Request-Stop":   {},
		"X-Proxy-Received-At":       {},
		"X-Proxy-Final-Response-At": {},
		"X-Proxy-First-Response-At": {},
		"Date":                      {},
		// Cookies are user-specific, not cacheable for shared cache
		"Set-Cookie": {},
	}
	out := http.Header{}
	for k, vals := range h {
		if _, ok := drop[k]; ok {
			continue
		}
		for _, v := range vals {
			out.Add(k, v)
		}
	}
	return out
}

// canServeCachedForRequest decides if a cached response is reusable for the given request.
// In particular, for requests with Authorization, only allow reuse when the cached
// response explicitly allows shared caching (public or s-maxage>0).
func canServeCachedForRequest(r *http.Request, cachedHeaders http.Header) bool {
	if r == nil {
		return false
	}
	if r.Header.Get("Authorization") == "" {
		return true
	}
	cc := responseCacheControl(cachedHeaders)
	if cc.publicCache || cc.sMaxAge > 0 {
		return true
	}
	return false
}

// conditionalRequestMatches returns true if the client's conditional headers
// (If-None-Match or If-Modified-Since) match the cached response headers.
// RFC semantics simplified for strong validators; good enough for proxy cache use.
func conditionalRequestMatches(r *http.Request, cachedHeaders http.Header) bool {
	if r == nil {
		return false
	}
	// If-None-Match takes precedence over If-Modified-Since
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" {
		// Canonicalize header name and compare values (support multiple via comma)
		etag := strings.TrimSpace(cachedHeaders.Get(textproto.CanonicalMIMEHeaderKey("ETag")))
		if etag == "" {
			return false
		}
		// Strip surrounding quotes for comparison robustness
		ce := strings.Trim(etag, "\"")
		for _, part := range strings.Split(inm, ",") {
			p := strings.TrimSpace(part)
			p = strings.Trim(p, "\"")
			if p == "*" || p == ce {
				return true
			}
		}
		return false
	}
	if ims := strings.TrimSpace(r.Header.Get("If-Modified-Since")); ims != "" {
		lm := strings.TrimSpace(cachedHeaders.Get(textproto.CanonicalMIMEHeaderKey("Last-Modified")))
		if lm == "" {
			return false
		}
		imsTime, err1 := http.ParseTime(ims)
		lmTime, err2 := http.ParseTime(lm)
		if err1 != nil || err2 != nil {
			return false
		}
		if !lmTime.After(imsTime) {
			return true
		}
	}
	return false
}

// hasClientCacheOptIn returns true if the client request explicitly opts into
// shared caching via Cache-Control (public with max-age or s-maxage > 0).
func hasClientCacheOptIn(r *http.Request) bool {
	if r == nil {
		return false
	}
	cc := parseCacheControl(r.Header.Get("Cache-Control"))
	if !cc.publicCache {
		return false
	}
	if cc.sMaxAge > 0 {
		return true
	}
	if cc.maxAge > 0 {
		return true
	}
	return false
}

// Note: client conditional inspection is handled by conditionalRequestMatches; removed redundant helper.

// wantsRevalidation returns true if the client requests origin revalidation
// (e.g., Cache-Control: no-cache or max-age=0).
func wantsRevalidation(r *http.Request) bool {
	if r == nil {
		return false
	}
	ccVal := strings.ToLower(r.Header.Get("Cache-Control"))
	if ccVal == "" {
		return false
	}
	if strings.Contains(ccVal, "no-cache") {
		return true
	}
	if strings.Contains(ccVal, "max-age=0") {
		return true
	}
	return false
}
