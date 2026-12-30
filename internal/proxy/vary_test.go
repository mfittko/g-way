package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	originA = "https://a.example"
	originB = "https://b.example"
)

func TestHandler_VaryDecidesStore(t *testing.T) {
	for _, tt := range []struct {
		vary   []string
		stored bool
	}{
		{nil, true},
		{[]string{""}, true},
		{[]string{"Accept"}, true},
		{[]string{"Accept-Encoding"}, true},
		{[]string{"Accept-Language"}, true},
		{[]string{"Origin"}, true},
		{[]string{"accept, ACCEPT-ENCODING,Accept-Language , origin"}, true},
		{[]string{"Accept", "Origin, Accept-Language"}, true},
		{[]string{"*"}, false},
		{[]string{"Accept", "*"}, false},
		{[]string{"Authorization"}, false},
		{[]string{"Accept, X-Other"}, false},
		{[]string{"Accept", "X-Other"}, false},
	} {
		for _, contentType := range []string{"application/json", "text/event-stream"} {
			for _, forced := range []bool{false, true} {
				t.Run(fmt.Sprintf("%q %s forced=%v", tt.vary, contentType, forced), func(t *testing.T) {
					headers := []string{"Accept", "text/plain", "Origin", originA}
					upstreamCC := optIn
					if forced {
						headers = append(headers, "Cache-Control", optIn)
						upstreamCC = "no-cache"
					}
					f := newCacheFixture(t, func(w http.ResponseWriter) {
						upstreamHeader("Content-Type", contentType, "Cache-Control", upstreamCC)(w)
						for _, v := range tt.vary {
							w.Header().Add("Vary", v)
						}
					}, func(cfg *ProxyConfig) { cfg.HTTPCacheStreamResponses = true })
					tokenString := f.newToken("a", 0)
					send := func(headers ...string) string {
						w := f.send(http.MethodGet, "/v1/test", tokenString, nil, headers...)
						require.Equal(t, "Bearer key-a:", w.Body.String())
						return w.Header().Get("X-PROXY-CACHE")
					}

					send(headers...)
					second := send(headers...)
					if !tt.stored {
						require.Zero(t, f.proxy.Metrics().CacheStores)
						require.Equal(t, int32(2), f.upstream.Load())
						return
					}
					require.Equal(t, "hit", second)
					require.Equal(t, int32(1), f.upstream.Load())

					require.NotEqual(t, "hit", send(append([]string{"Accept", "text/html"}, headers[2:]...)...), "another Accept value")
					require.NotEqual(t, "hit", send(append([]string{"Accept", "text/html"}, headers...)...), "another first Accept line")
					require.NotEqual(t, "hit", send(append(headers, "Accept", "text/html")...), "another second Accept line")
					require.Equal(t, int32(4), f.upstream.Load())
				})
			}
		}
	}
}

// ReverseProxy removes the headers that Connection names, so the upstream answers without them.
func TestHandler_NoCacheWhenConnectionNamesAKeyHeader(t *testing.T) {
	for _, header := range cacheKeyHeaders {
		for _, connection := range [][]string{{header}, {"keep-alive, " + strings.ToLower(header)}, {"keep-alive", header}} {
			t.Run(fmt.Sprintf("%q", connection), func(t *testing.T) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Cache-Control", optIn)
					_, _ = io.WriteString(w, r.Header.Get(header))
				}))
				defer upstream.Close()
				f := newCacheFixture(t, nil, func(cfg *ProxyConfig) { cfg.TargetBaseURL = upstream.URL })
				tokenString := f.newToken("a", 2)
				send := func(connection ...string) *httptest.ResponseRecorder {
					headers := []string{header, "value"}
					for _, line := range connection {
						headers = append(headers, "Connection", line)
					}
					return f.send(http.MethodGet, "/v1/test", tokenString, nil, headers...)
				}

				require.NotEqual(t, "value", send(connection...).Body.String())
				require.Zero(t, f.cache.reads)
				require.Zero(t, f.proxy.Metrics().CacheStores)

				for _, want := range []string{"stored", "hit"} {
					w := send()
					require.Equal(t, "value", w.Body.String())
					require.Equal(t, want, w.Header().Get("X-PROXY-CACHE"))
				}

				// Both upstream requests counted once, and the entry is not served.
				require.Equal(t, http.StatusTooManyRequests, send(connection...).Code)
			})
		}
	}
}

func TestHandler_HitHasCORSHeadersOfTheRequest(t *testing.T) {
	for _, upstreamVary := range []string{"", "Origin"} {
		for _, storedBy := range []string{"", originA} {
			for _, origin := range []string{"", originB} {
				for _, result := range []string{"hit", "conditional-hit"} {
					t.Run(fmt.Sprintf("%s Vary=%q stored by %q read by %q", result, upstreamVary, storedBy, origin), func(t *testing.T) {
						f := newCacheFixture(t, func(w http.ResponseWriter) {
							upstreamHeader("Cache-Control", optIn, "ETag", `"v1"`,
								"Access-Control-Allow-Origin", "https://upstream.example", "Access-Control-Allow-Credentials", "true")(w)
							if upstreamVary != "" {
								w.Header().Set("Vary", upstreamVary)
							}
						})
						tokenString := f.newToken("a", 0)
						send := func(origin string, headers ...string) http.Header {
							if origin != "" {
								headers = append(headers, "Origin", origin)
							}
							return f.send(http.MethodGet, "/v1/test", tokenString, nil, headers...).Header()
						}
						require.Equal(t, "stored", send(storedBy).Get("X-PROXY-CACHE"))

						var conditional []string
						if result == "conditional-hit" {
							conditional = []string{"If-None-Match", `"v1"`}
						}
						h := send(origin, conditional...)
						require.Equal(t, result, h.Get("X-PROXY-CACHE"))
						require.Empty(t, h.Values("Access-Control-Allow-Credentials"))
						if origin == "" {
							require.Empty(t, h.Values("Access-Control-Allow-Origin"))
							require.Empty(t, h.Values("Access-Control-Expose-Headers"))
							require.Equal(t, upstreamVary, h.Get("Vary"), "the stored copy has only the Vary header of the upstream")
							return
						}
						require.Equal(t, []string{origin}, h.Values("Access-Control-Allow-Origin"))
						require.Len(t, h.Values("Access-Control-Expose-Headers"), 1)
						require.Equal(t, []string{"Origin"}, h.Values("Vary"))
					})
				}
			}
		}
	}
}

func TestHandler_EveryUpstreamAnswerHasCORSHeaders(t *testing.T) {
	for _, tt := range []struct {
		name     string
		method   string
		upstream func(http.ResponseWriter)
	}{
		{"stored", http.MethodGet, upstreamHeader("Cache-Control", optIn)},
		{"no lifetime", http.MethodGet, upstreamHeader()},
		{"error status", http.MethodGet, func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) }},
		{"stream without stream cache", http.MethodGet, upstreamHeader("Content-Type", "text/event-stream")},
		{"no cache key", http.MethodPost, upstreamHeader("Cache-Control", "public, max-age=60")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newCacheFixture(t, tt.upstream)
			h := f.send(tt.method, "/v1/test", f.newToken("a", 0), nil, "Origin", originA).Header()
			require.Equal(t, []string{originA}, h.Values("Access-Control-Allow-Origin"))
			require.Equal(t, []string{"Origin"}, h.Values("Vary"))
		})
	}
}

func TestHandler_RevalidationForwardsOnlyClientValidators(t *testing.T) {
	const date = "Mon, 02 Jan 2006 15:04:05 GMT"
	var received http.Header
	var version int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Clone()
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		version++
		upstreamHeader("Cache-Control", optIn, "ETag", `"v1"`, "Last-Modified", date)(w)
		_, _ = fmt.Fprintf(w, "answer %d", version)
	}))
	defer upstream.Close()
	f := newCacheFixture(t, nil, func(cfg *ProxyConfig) { cfg.TargetBaseURL = upstream.URL })
	tokenString := f.newToken("a", 0)
	send := func(headers ...string) *httptest.ResponseRecorder {
		return f.send(http.MethodGet, "/v1/test", tokenString, nil, headers...)
	}
	require.Equal(t, "answer 1", send().Body.String())

	for i, cc := range []string{"no-cache", "max-age=0"} {
		w := send("Cache-Control", cc)
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, fmt.Sprintf("answer %d", i+2), w.Body.String())
		require.Empty(t, received.Values("If-None-Match"))
		require.Empty(t, received.Values("If-Modified-Since"))
	}
	hit := send()
	require.Equal(t, "hit", hit.Header().Get("X-PROXY-CACHE"))
	require.Equal(t, "answer 3", hit.Body.String(), "a revalidation replaces the entry")

	w := send("Cache-Control", "no-cache", "If-None-Match", `"v1"`, "If-Modified-Since", date)
	require.Equal(t, http.StatusNotModified, w.Code)
	require.Equal(t, []string{`"v1"`}, received.Values("If-None-Match"))
	require.Equal(t, []string{date}, received.Values("If-Modified-Since"))

	w = send("Cache-Control", "no-cache", "If-None-Match", `"v0"`)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, []string{`"v0"`}, received.Values("If-None-Match"))
	require.Equal(t, int64(1), f.proxy.Metrics().CacheMisses, "a revalidation is no miss")
}
