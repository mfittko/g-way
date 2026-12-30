package proxy

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestInMemoryCache_PurgePrefix(t *testing.T) {
	c := newInMemoryCache()

	// Seed keys
	ttl := time.Now().Add(time.Minute)
	c.Set("a:1", cachedResponse{statusCode: 200, expiresAt: ttl})
	c.Set("a:2", cachedResponse{statusCode: 200, expiresAt: ttl})
	c.Set("b:1", cachedResponse{statusCode: 200, expiresAt: ttl})

	deleted, err := c.PurgePrefix("a:")
	require.NoError(t, err)
	require.Equal(t, 2, deleted)
	if _, ok := c.Get("a:2"); ok {
		t.Fatalf("expected a:2 to be removed by prefix purge")
	}
	// b:1 should remain
	if _, ok := c.Get("b:1"); !ok {
		t.Fatalf("expected b:1 to remain")
	}
	_, err = c.PurgePrefix("")
	require.NoError(t, err)
	require.Zero(t, c.size)
}

func TestInMemoryCache_GetRespectsExpiration(t *testing.T) {
	c := newInMemoryCache()

	// Not expired entry should be returned
	c.Set("k1", cachedResponse{statusCode: 200, expiresAt: time.Now().Add(500 * time.Millisecond)})
	if _, ok := c.Get("k1"); !ok {
		t.Fatalf("expected k1 to be present before expiry")
	}

	// Expired entry should be treated as missing and removed
	c.Set("k2", cachedResponse{statusCode: 200, expiresAt: time.Now().Add(-500 * time.Millisecond)})
	if _, ok := c.Get("k2"); ok {
		t.Fatalf("expected k2 to be considered expired and missing")
	}
	require.Len(t, c.store, 1)
}

func TestInMemoryCache_TotalLimit(t *testing.T) {
	require.Equal(t, int64(64<<20), newInMemoryCache().maxBytes)

	expiresAt := time.Now().Add(time.Minute)
	has := func(c *inMemoryCache, key string) bool { _, ok := c.store[key]; return ok }

	t.Run("evicts the least recently used entry, also for empty bodies", func(t *testing.T) {
		c := newInMemoryCache()
		c.maxBytes = 3 * (cacheEntryOverhead + 1)
		for _, key := range []string{"a", "b", "c"} {
			c.Set(key, cachedResponse{expiresAt: expiresAt})
		}
		_, ok := c.Get("a")
		require.True(t, ok)
		c.Set("d", cachedResponse{expiresAt: expiresAt})
		require.False(t, has(c, "b"))
		require.True(t, has(c, "a") && has(c, "c") && has(c, "d"))
		require.Equal(t, c.maxBytes, c.size)
	})

	t.Run("counts headers and refuses an entry above the limit", func(t *testing.T) {
		c := newInMemoryCache()
		c.maxBytes = cacheEntryOverhead + 10
		c.Set("k", cachedResponse{headers: http.Header{"Ab": {"cd", "ef"}}, body: []byte("1"), expiresAt: expiresAt})
		require.Equal(t, c.maxBytes, c.size)
		c.Set("large", cachedResponse{body: make([]byte, 6), expiresAt: expiresAt})
		require.True(t, has(c, "k"))
		require.False(t, has(c, "large"))
	})

	t.Run("a newer response replaces the entry and its size", func(t *testing.T) {
		c := newInMemoryCache()
		c.Set("k", cachedResponse{body: make([]byte, 100), expiresAt: expiresAt})
		c.Set("k", cachedResponse{body: []byte("new"), expiresAt: expiresAt})
		cr, ok := c.Get("k")
		require.True(t, ok)
		require.Equal(t, "new", string(cr.body))
		require.Equal(t, int64(cacheEntryOverhead+4), c.size)
	})

	t.Run("parallel use", func(t *testing.T) {
		c := newInMemoryCache()
		c.maxBytes = 5 * cacheEntryOverhead
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				for j := range 200 {
					key := fmt.Sprintf("%d", (i+j)%20)
					c.Set(key, cachedResponse{body: make([]byte, j), expiresAt: expiresAt})
					c.Get(key)
					_, _ = c.PurgePrefix("1")
				}
			})
		}
		wg.Wait()
		require.LessOrEqual(t, c.size, c.maxBytes)
	})
}
