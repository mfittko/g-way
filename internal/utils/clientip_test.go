package utils

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestResolveClientIP(t *testing.T) {
	only := []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	tests := []struct {
		name, peer string
		forwarded  []string // one value for each header line
		realIP     string
		trusted    []netip.Prefix
		want       string
		keepsAdmin bool
	}{
		{"direct client", "198.51.100.7:1", nil, "", nil, "198.51.100.7", false},
		{"direct client with invented headers", "198.51.100.7:1", []string{"1.1.1.1"}, "2.2.2.2", nil, "198.51.100.7", false},
		{"private proxy", "10.0.0.2:1", []string{"198.51.100.7"}, "", nil, "198.51.100.7", true},
		{"entry that the client invented", "10.0.0.2:1", []string{"1.1.1.1, 198.51.100.7"}, "", nil, "198.51.100.7", true},
		{"invented entry in its own line", "10.0.0.2:1", []string{"1.1.1.1", "198.51.100.7"}, "", nil, "198.51.100.7", true},
		{"two proxies", "10.0.0.2:1", []string{"1.1.1.1, 198.51.100.7, 192.168.0.3"}, "", nil, "198.51.100.7", true},
		{"private client", "10.0.0.2:1", []string{"192.168.0.9"}, "", nil, "192.168.0.9", true},
		{"limit: private client behind a proxy that appends", "10.42.0.3:1", []string{"1.1.1.1, 10.9.8.7"}, "", nil, "1.1.1.1", true},
		{"way out: only the pods are listed", "10.42.0.3:1", []string{"1.1.1.1, 10.9.8.7"}, "", []netip.Prefix{netip.MustParsePrefix("10.42.0.0/16")}, "10.9.8.7", true},
		{"no address", "10.0.0.2:1", []string{"unknown"}, "", nil, "10.0.0.2", true},
		{"no address before a proxy", "10.0.0.2:1", []string{"1.1.1.1, unknown, 192.168.0.3"}, "", nil, "192.168.0.3", true},
		{"X-Real-IP", "10.0.0.2:1", nil, "198.51.100.7", nil, "198.51.100.7", true},
		{"no header", "10.0.0.2:1", nil, "", nil, "10.0.0.2", true},
		{"entry with a port", "127.0.0.1:1", []string{"198.51.100.7:4711"}, "", nil, "198.51.100.7", true},
		{"IPv6", "[::1]:1", []string{"2001:db8::7"}, "", nil, "2001:db8::7", true},
		{"IPv4 in IPv6 and a zone", "[::ffff:10.0.0.2]:1", []string{"fe80::1%" + "a-long-zone-of-the-client-with-more-than-45-characters"}, "", nil, "fe80::1", true},
		{"listed proxy", "203.0.113.5:1", []string{"10.0.0.9"}, "", only, "10.0.0.9", true},
		{"private peer that is not listed", "10.0.0.2:1", []string{"1.1.1.1"}, "", only, "10.0.0.2", false},
		{"peer without a port", "198.51.100.7", []string{"1.1.1.1"}, "", nil, "198.51.100.7", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = tt.peer
			for _, value := range tt.forwarded {
				r.Header.Add("X-Forwarded-For", value)
			}
			if tt.realIP != "" {
				r.Header.Set("X-Real-IP", tt.realIP)
			}
			adminHeaders := []string{"X-Admin-Origin", "X-Forwarded-User-Agent", "X-Forwarded-Referer"}
			for _, name := range adminHeaders {
				r.Header.Set(name, "1")
			}
			ResolveClientIP(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				assert.Equal(t, tt.want, ClientIP(r))
				assert.Empty(t, r.Header.Values("X-Forwarded-For"))
				assert.Empty(t, r.Header.Values("X-Real-IP"))
				for _, name := range adminHeaders {
					assert.Equal(t, tt.keepsAdmin, r.Header.Get(name) == "1", name)
				}
			}), tt.trusted).ServeHTTP(httptest.NewRecorder(), r)
		})
	}
}
