package utils

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// ResolveClientIP replaces r.RemoteAddr with the address of the client and removes the address headers,
// so that later code cannot read a value that the client wrote itself.
// It reads the headers only if the connection comes from a trusted proxy. A nil list trusts loopback and
// private addresses. Without a trusted proxy, it also removes the headers of the admin UI.
func ResolveClientIP(next http.Handler, trusted []netip.Prefix) http.Handler {
	isTrusted := func(addr netip.Addr) bool {
		if trusted == nil {
			return addr.IsLoopback() || addr.IsPrivate()
		}
		return slices.ContainsFunc(trusted, func(p netip.Prefix) bool { return p.Contains(addr) })
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if client, ok := parseIP(r.RemoteAddr); ok && isTrusted(client) {
			hops := r.Header.Values("X-Forwarded-For")
			if len(hops) == 0 {
				hops = r.Header.Values("X-Real-IP")
			}
			// Each proxy appends the address that it sees, so only the entries from the right are reliable.
			hops = strings.Split(strings.Join(hops, ","), ",")
			for _, hop := range slices.Backward(hops) {
				addr, ok := parseIP(strings.TrimSpace(hop))
				if !ok {
					break
				}
				client = addr
				if !isTrusted(addr) {
					break
				}
			}
			r.RemoteAddr = netip.AddrPortFrom(client, 0).String()
		} else {
			for _, name := range []string{"X-Admin-Origin", "X-Forwarded-User-Agent", "X-Forwarded-Referer"} {
				r.Header.Del(name)
			}
		}
		r.Header.Del("X-Forwarded-For")
		r.Header.Del("X-Real-IP")
		next.ServeHTTP(w, r)
	})
}

// parseIP reads an address with or without a port.
func parseIP(s string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(s)
	if err != nil {
		withPort, portErr := netip.ParseAddrPort(s)
		addr, err = withPort.Addr(), portErr
	}
	return addr.Unmap().WithZone(""), err == nil
}

// ClientIP returns r.RemoteAddr without the port. Behind ResolveClientIP, it is the address of the client.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
