package admin

import (
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mfittko/gway/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTokenPageServer(t *testing.T, proxyURL string) (s *Server, created *atomic.Int32) {
	created = new(atomic.Int32)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		created.Add(1)
		_, _ = io.WriteString(w, `{"token":"sk-abcdefghijklmnopqrstuv","expires_at":"2999-01-01T00:00:00Z"}`)
	}))
	t.Cleanup(api.Close)
	s, err := NewServer(&config.Config{LogLevel: "info", AdminUI: config.AdminUIConfig{
		APIBaseURL: api.URL, ProxyURL: proxyURL, TemplateDir: filepath.Join("..", "..", "web", "templates"),
	}})
	require.NoError(t, err)
	return s, created
}

// TestTokenCreated_Examples checks the address in the examples and that no cache keeps the page.
func TestTokenCreated_Examples(t *testing.T) {
	for _, tt := range []struct{ name, proxyURL, want string }{
		{"address", "https://proxy.example.com", "https://proxy.example.com/v1"},
		{"address with a slash", "https://proxy.example.com/", "https://proxy.example.com/v1"},
		{"no address", "", "https://YOUR-PROXY-ADDRESS/v1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := newTokenPageServer(t, tt.proxyURL)
			w := adminRequest(s, "POST", "/tokens", "project_id=p&duration_minutes=5", adminLogin(t, s, "", nil), nil)
			require.Equal(t, http.StatusOK, w.Code)
			page := html.UnescapeString(w.Body.String())
			assert.Equal(t, 4, strings.Count(page, tt.want), "one address in each example")
			assert.Contains(t, page, "copy it now as it will not be shown again")
			assert.NotContains(t, page, "localhost")
			assert.NotContains(t, page, "127.0.0.1")
			assert.Equal(t, tt.proxyURL == "", strings.Contains(page, "ADMIN_UI_PROXY_URL"))
			assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		})
	}
}

// TestTokenCreated_OncePerForm checks that a form that is sent again creates no second token.
func TestTokenCreated_OncePerForm(t *testing.T) {
	s, created := newTokenPageServer(t, "")
	cookie, other := adminLogin(t, s, "", nil), adminLogin(t, s, "", nil)
	send := func(c *http.Cookie, formID string) *httptest.ResponseRecorder {
		return adminRequest(s, "POST", "/tokens", "project_id=p&duration_minutes=5&form_id="+formID, c, nil)
	}

	require.Equal(t, http.StatusOK, send(cookie, "1").Code)
	w := send(cookie, "1")
	require.Equal(t, http.StatusSeeOther, w.Code)
	require.Equal(t, "/tokens", w.Header().Get("Location"))
	require.EqualValues(t, 1, created.Load())
	assert.Contains(t, adminRequest(s, "GET", "/tokens", "", cookie, nil).Body.String(), "This form was already sent")

	require.Equal(t, http.StatusOK, send(cookie, "2").Code, "another form")
	require.Equal(t, http.StatusOK, send(other, "1").Code, "another session")
	require.EqualValues(t, 3, created.Load())

	require.Equal(t, http.StatusOK, send(cookie, "").Code)
	require.Equal(t, http.StatusOK, send(cookie, "").Code, "a browser without JavaScript sends no ID")
	require.EqualValues(t, 5, created.Load())
}
