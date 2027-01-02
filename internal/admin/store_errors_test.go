package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

// TestStoreErrors_Pages checks that a page reports a missing record only if the Management API says so.
func TestStoreErrors_Pages(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const id = "5f404a1c-0000-4000-8000-000000000000" // contains 404, and the text of a connection error contains the ID

	down := httptest.NewServer(nil)
	answer := func(status int, body string) string {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, body, status) }))
		t.Cleanup(api.Close)
		return api.URL
	}
	backends := []struct {
		name, url  string
		wantStatus int
		wantReason string
	}{
		{"missing record", answer(404, `{"error":"record not found"}`), 404, "not found"},
		{"store error", answer(500, `{"error":"failed to get record"}`), 500, "API error (500): failed to get record"},
		{"no connection", down.URL, 500, "the Management API does not answer"},
		{"other server", answer(404, "404 page not found"), 500, "API error: 404 Not Found. Check that the Management API runs"},
		{"markup", answer(500, `{"error":"<b>x"}`), 500, "&lt;b&gt;x"},
	}
	down.Close() // after the other servers start, so none of them gets its port
	s := &Server{}
	pages := []struct {
		name, method string
		handle       gin.HandlerFunc
	}{
		{"project", "GET", s.handleProjectsShow},
		{"project edit", "GET", s.handleProjectsEdit},
		{"project revoke", "POST", s.handleProjectsBulkRevoke},
		{"token", "GET", s.handleTokensShow},
		{"token edit", "GET", s.handleTokensEdit},
		{"token update", "PUT", s.handleTokensUpdate},
		{"token revoke", "DELETE", s.handleTokensRevoke},
		{"audit event", "GET", s.handleAuditShow},
	}
	for _, backend := range backends {
		for _, page := range pages {
			t.Run(backend.name+"/"+page.name, func(t *testing.T) {
				engine := gin.New()
				engine.SetFuncMap(s.templateFuncs())
				engine.LoadHTMLFiles("../../web/templates/error.html")
				engine.Handle(page.method, "/:id/:token", func(c *gin.Context) {
					c.Set("apiClient", APIClientInterface(NewAPIClient(backend.url, "management-token")))
					page.handle(c)
				})
				w := httptest.NewRecorder()
				r := httptest.NewRequest(page.method, "/"+id+"/"+id, strings.NewReader("is_active=true"))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				engine.ServeHTTP(w, r)

				assert.Equal(t, backend.wantStatus, w.Code)
				assert.Equal(t, backend.wantStatus == 404, strings.Contains(w.Body.String(), "not found"))
				assert.Contains(t, w.Body.String(), backend.wantReason)
				assert.Contains(t, w.Body.String(), `role="alert"`)
				assert.NotContains(t, w.Body.String(), "127.0.0.1")
				assert.NotContains(t, w.Body.String(), id, "the address can hold a full token")
			})
		}
	}
}
