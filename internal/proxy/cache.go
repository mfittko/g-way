package proxy

import (
	"container/list"
	"net/http"
	"strings"
	"sync"
	"time"
)

type cachedResponse struct {
	statusCode int
	headers    http.Header
	body       []byte
	expiresAt  time.Time
	vary       string // Vary header from upstream response for per-response cache key generation
}

// httpCache is a minimal cache interface used by the proxy cache layer.
// Implementations must be safe for concurrent use.
type httpCache interface {
	Get(key string) (cachedResponse, bool)
	Set(key string, value cachedResponse)
	// PurgePrefix removes all keys with the prefix. After an error, the count holds the keys removed so far.
	PurgePrefix(prefix string) (int, error)
}

const (
	inMemoryCacheMaxBytes = 64 << 20
	// cacheEntryOverhead covers the map, list and header structures of an entry.
	cacheEntryOverhead = 1024
)

type inMemoryCacheEntry struct {
	key   string
	value cachedResponse
	size  int64
}

// inMemoryCache is an LRU cache with a limit for the total size of its entries.
type inMemoryCache struct {
	mu       sync.Mutex
	ll       *list.List // of *inMemoryCacheEntry, most recently used first
	store    map[string]*list.Element
	size     int64
	maxBytes int64
}

func newInMemoryCache() *inMemoryCache {
	return &inMemoryCache{ll: list.New(), store: make(map[string]*list.Element), maxBytes: inMemoryCacheMaxBytes}
}

func (c *inMemoryCache) Get(key string) (cachedResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.store[key]
	if !ok {
		return cachedResponse{}, false
	}
	v := elem.Value.(*inMemoryCacheEntry).value
	if time.Now().After(v.expiresAt) {
		c.removeLocked(elem)
		return cachedResponse{}, false
	}
	c.ll.MoveToFront(elem)
	return v, true
}

func (c *inMemoryCache) Set(key string, value cachedResponse) {
	size := int64(cacheEntryOverhead + len(key) + len(value.vary) + len(value.body))
	for name, vals := range value.headers {
		for _, v := range vals {
			size += int64(len(name) + len(v))
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.store[key]; ok {
		c.removeLocked(elem)
	}
	if size > c.maxBytes {
		return
	}
	for c.size+size > c.maxBytes {
		c.removeLocked(c.ll.Back())
	}
	c.store[key] = c.ll.PushFront(&inMemoryCacheEntry{key: key, value: value, size: size})
	c.size += size
}

func (c *inMemoryCache) PurgePrefix(prefix string) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for key, elem := range c.store {
		if strings.HasPrefix(key, prefix) {
			c.removeLocked(elem)
			count++
		}
	}
	return count, nil
}

func (c *inMemoryCache) removeLocked(elem *list.Element) {
	entry := c.ll.Remove(elem).(*inMemoryCacheEntry)
	delete(c.store, entry.key)
	c.size -= entry.size
}
