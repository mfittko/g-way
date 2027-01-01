package admin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/gway/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestForwardBrowser reads what the Management API receives for each route of the admin UI.
func TestForwardBrowser(t *testing.T) {
	var got []http.Header
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header)
		if r.Header.Get("Authorization") != "Bearer "+adminTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer api.Close()
	s, err := NewServer(&config.Config{LogLevel: "info", AdminUI: config.AdminUIConfig{
		APIBaseURL: api.URL, TemplateDir: filepath.Join("..", "..", "web", "templates"),
	}})
	require.NoError(t, err)
	send := func(method, path, form, peer, forwarded string) {
		got = nil
		s.sessions.Store("known-id", session{token: adminTestToken, expires: time.Now().Add(time.Hour)}) // a login ends it
		r := httptest.NewRequest(method, "http://admin.test"+path, strings.NewReader(form))
		r.RemoteAddr = peer
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("User-Agent", "browser")
		r.Header.Set("Referer", "http://admin.test/from")
		if forwarded != "" {
			r.Header.Set("X-Forwarded-For", forwarded)
		}
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "known-id"})
		s.server.Handler.ServeHTTP(httptest.NewRecorder(), r)
	}
	check := func(t *testing.T, want string) {
		t.Helper()
		require.NotEmpty(t, got)
		for _, header := range got {
			assert.Equal(t, []string{want}, header.Values("X-Forwarded-For"))
			assert.Equal(t, "browser", header.Get("X-Forwarded-User-Agent"))
			assert.Equal(t, "http://admin.test/from", header.Get("X-Forwarded-Referer"))
			assert.Equal(t, "1", header.Get("X-Admin-Origin"))
		}
	}

	const id = "4d84b402-2953-4f88-8a5c-627798e67c15"
	for _, route := range []struct{ method, path, form string }{
		{"POST", "/auth/login", "management_token=" + adminTestToken},
		{"POST", "/auth/login", "management_token=wrong"},
		{"GET", "/dashboard", ""},
		{"GET", "/projects", ""},
		{"POST", "/projects", "name=n&api_key=k"},
		{"GET", "/projects/" + id, ""},
		{"GET", "/projects/" + id + "/edit", ""},
		{"POST", "/projects/" + id, "_method=PUT&name=n"},
		{"PUT", "/projects/" + id, "name=n"},
		{"DELETE", "/projects/" + id, ""},
		{"POST", "/projects/" + id + "/revoke-tokens", ""},
		{"GET", "/tokens", ""},
		{"GET", "/tokens/new", ""},
		{"POST", "/tokens", "project_id=" + id + "&duration_minutes=60"},
		{"GET", "/tokens/" + id, ""},
		{"GET", "/tokens/" + id + "/edit", ""},
		{"POST", "/tokens/" + id, "_method=PUT&is_active=true"},
		{"PUT", "/tokens/" + id, "is_active=true"},
		{"DELETE", "/tokens/" + id, ""},
		{"GET", "/audit", ""},
		{"GET", "/audit/" + id, ""},
	} {
		t.Run(route.method+" "+route.path+" "+route.form, func(t *testing.T) {
			send(route.method, route.path, route.form, "203.0.113.5:1", "1.1.1.1")
			check(t, "203.0.113.5")
		})
	}
	t.Run("behind an ingress", func(t *testing.T) {
		send("GET", "/dashboard", "", "10.0.0.2:1", "1.1.1.1, 198.51.100.7")
		check(t, "198.51.100.7")
	})
}
