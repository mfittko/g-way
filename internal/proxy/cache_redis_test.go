package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestRedisCache_PurgePrefix(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	cache := newRedisCache(client, "test:")

	// Seed three keys with different prefixes
	now := time.Now()
	cache.Set("a:one", cachedResponse{statusCode: 200, headers: map[string][]string{"Content-Type": {"text/plain"}}, body: []byte("1"), expiresAt: now.Add(time.Minute)})
	cache.Set("a:two", cachedResponse{statusCode: 200, headers: map[string][]string{"Content-Type": {"text/plain"}}, body: []byte("2"), expiresAt: now.Add(time.Minute)})
	cache.Set("b:one", cachedResponse{statusCode: 200, headers: map[string][]string{"Content-Type": {"text/plain"}}, body: []byte("3"), expiresAt: now.Add(time.Minute)})

	requirePurged(t, cache, "a:", 2)

	// b:one should remain
	if _, ok := cache.Get("b:one"); !ok {
		t.Fatalf("expected b:one to remain after purging a:*")
	}
}

func TestRedisCache_PurgePrefixWithGlobCharactersInKeyPrefix(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	entry := cachedResponse{statusCode: 200, expiresAt: time.Now().Add(time.Minute)}
	cache := newRedisCache(client, `app[1]*?\:`)
	cache.Set("a:one", entry)
	other := newRedisCache(client, `app1xx\:`)
	other.Set("a:one", entry)

	requirePurged(t, cache, "[a]:", 1) // the prefix of the caller stays a pattern
	_, ok := other.Get("a:one")
	require.True(t, ok, "the entry of another key prefix stays")
}

func TestRedisCache_PurgeDeletesAllVariantsOfTheURL(t *testing.T) {
	mr := miniredis.RunT(t)
	f := newCacheFixture(t, upstreamHeader("Cache-Control", optIn), func(cfg *ProxyConfig) { cfg.RedisCacheURL = "redis://" + mr.Addr() })
	for _, tokenString := range []string{f.newToken("a", 0), f.newToken("b", 0)} {
		for _, accept := range []string{"application/json", "text/plain"} {
			f.send(http.MethodGet, "/v1/test?a=1", tokenString, nil, "Accept", accept)
		}
		f.send(http.MethodGet, "/v1/test", tokenString, nil)
	}
	require.Len(t, mr.Keys(), 6)

	prefix := CacheKeyPrefix(http.MethodGet, &url.URL{Path: "/v1/test", RawQuery: "a=1"})
	requirePurged(t, f.cache, prefix, 4)
	require.Len(t, mr.Keys(), 2)
	requirePurged(t, f.cache, prefix, 0)
}

func TestRedisCache_PurgePrefixReturnsRedisErrors(t *testing.T) {
	for _, tt := range []struct {
		failing     string
		wantDeleted int
	}{
		{"SCAN", 1}, // the second page fails after the first page deleted an entry
		{"DEL", 0},
	} {
		t.Run(tt.failing, func(t *testing.T) {
			mr := miniredis.RunT(t)
			cache := newRedisCache(redis.NewClient(&redis.Options{Addr: mr.Addr()}), "test:")
			for _, key := range []string{"a:1", "a:2"} {
				cache.Set(key, cachedResponse{statusCode: 200, expiresAt: time.Now().Add(time.Minute)})
			}
			mr.Server().SetPreHook(func(c *server.Peer, cmd string, args ...string) bool {
				if cmd == "SCAN" && args[0] == "0" {
					// miniredis returns all keys at once, so this is a first page with one key.
					c.WriteLen(2)
					c.WriteBulk("1")
					c.WriteStrings([]string{"test:a:1"})
					return true
				}
				if cmd == tt.failing {
					c.WriteError("ERR " + cmd + " failed")
					return true
				}
				return false
			})

			deleted, err := cache.PurgePrefix("a:")
			require.ErrorContains(t, err, tt.failing+" failed")
			require.Equal(t, tt.wantDeleted, deleted)
		})
	}
}

func requirePurged(t *testing.T, cache httpCache, prefix string, want int) {
	t.Helper()
	deleted, err := cache.PurgePrefix(prefix)
	require.NoError(t, err)
	require.Equal(t, want, deleted)
}

func TestRedisCache_EntriesAfterRestartAndUpgrade(t *testing.T) {
	mr := miniredis.RunT(t)
	useRedis := func(cfg *ProxyConfig) { cfg.RedisCacheURL = "redis://" + mr.Addr() }
	first := newCacheFixture(t, upstreamHeader("Cache-Control", optIn), useRedis)

	// The keys of the previous versions: hash(hash(method|path|query) + header values),
	// and hash(method|path|query)|project ID|hash(header values).
	base := sha256.Sum256([]byte("GET|/v1/test|"))
	old := sha256.Sum256([]byte(hex.EncodeToString(base[:])))
	noHeaders := sha256.Sum256(nil)
	for _, oldKey := range []string{hex.EncodeToString(old[:]), hex.EncodeToString(base[:]) + "|a|" + hex.EncodeToString(noHeaders[:])} {
		first.cache.Set(oldKey, cachedResponse{statusCode: 200, headers: http.Header{"Cache-Control": {optIn}}, body: []byte("old"), expiresAt: time.Now().Add(time.Minute)})
	}

	w := first.send(http.MethodGet, "/v1/test", first.newToken("a", 0), nil)
	require.Equal(t, "Bearer key-a:", w.Body.String())

	second := newCacheFixture(t, upstreamHeader("Cache-Control", optIn), useRedis, func(cfg *ProxyConfig) { cfg.TargetBaseURL = first.proxy.config.TargetBaseURL })
	w = second.send(http.MethodGet, "/v1/test", second.newToken("a", 0), nil)
	require.Equal(t, "hit", w.Header().Get("X-PROXY-CACHE"))
	require.Equal(t, "Bearer key-a:", w.Body.String())
	w = second.send(http.MethodGet, "/v1/test", second.newToken("b", 0), nil)
	require.Equal(t, "Bearer key-b:", w.Body.String())

	// An in-memory cache starts empty.
	third := newCacheFixture(t, upstreamHeader("Cache-Control", optIn))
	require.Equal(t, "stored", third.send(http.MethodGet, "/v1/test", third.newToken("a", 0), nil).Header().Get("X-PROXY-CACHE"))

	mr.FastForward(2 * time.Minute)
	require.Empty(t, mr.Keys(), "every entry ends with its TTL")
}

func TestRedisCache_NoAnswerOfAnotherBaseURL(t *testing.T) {
	mr := miniredis.RunT(t)
	for range 2 { // each fixture has its own provider address
		f := newCacheFixture(t, upstreamHeader("Cache-Control", optIn), func(cfg *ProxyConfig) { cfg.RedisCacheURL = "redis://" + mr.Addr() })
		require.Equal(t, "stored", f.send(http.MethodGet, "/v1/test", f.newToken("a", 0), nil).Header().Get("X-PROXY-CACHE"))
		require.Equal(t, int32(1), f.upstream.Load())
	}
}
