package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// emptyStatesPage opens a page of the admin UI. The Management API has the given projects, of which project-2 is inactive.
// It has no tokens and no audit events, and it refuses each new token. With -1 projects, it also refuses to list them.
func emptyStatesPage(t *testing.T, projects int, method, path, form string) string {
	t.Helper()
	gin.SetMode(gin.TestMode)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/manage/audit":
			_, _ = w.Write([]byte(`{"events":[],"pagination":{}}`))
		case r.URL.Path == "/manage/tokens" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/manage/projects" && projects >= 0:
			list := make([]Project, projects)
			for i := range list {
				list[i] = Project{ID: fmt.Sprintf("project-%d", i+1), Name: "<Name>", IsActive: i != 1}
			}
			_ = json.NewEncoder(w).Encode(list)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer api.Close()

	s := &Server{}
	engine := gin.New()
	engine.SetHTMLTemplate(parseTemplatesForTests(t))
	engine.Use(func(c *gin.Context) {
		c.Set("apiClient", APIClientInterface(NewAPIClient(api.URL, "management-token")))
	})
	engine.GET("/tokens", s.handleTokensList)
	engine.GET("/tokens/new", s.handleTokensNew)
	engine.POST("/tokens", s.handleTokensCreate)
	engine.GET("/audit", s.handleAuditList)

	r := httptest.NewRequest(method, path, strings.NewReader(form))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, r)
	return w.Body.String()
}

func TestTokenForm_OffersEachProject(t *testing.T) {
	for name, tt := range map[string]struct{ method, path, form, selected string }{
		"new":              {http.MethodGet, "/tokens/new", "", ""},
		"link of project":  {http.MethodGet, "/tokens/new?project_id=project-1001", "", "project-1001"},
		"unknown project":  {http.MethodGet, "/tokens/new?project_id=none", "", ""},
		"inactive project": {http.MethodGet, "/tokens/new?project_id=project-2", "", ""},
		"missing duration": {http.MethodPost, "/tokens", "project_id=project-1001", "project-1001"},
		"invalid limit":    {http.MethodPost, "/tokens", "project_id=project-1001&duration_minutes=5&max_requests=x", "project-1001"},
		"refused token":    {http.MethodPost, "/tokens", "project_id=project-1001&duration_minutes=5&max_requests=7", "project-1001"},
	} {
		t.Run(name, func(t *testing.T) {
			body := emptyStatesPage(t, 1001, tt.method, tt.path, tt.form)
			assert.Equal(t, 1001, strings.Count(body, `<option value="project-`))
			_, project, _ := strings.Cut(body, `id="project_id"`)
			project, _, _ = strings.Cut(project, "</select>")
			if tt.selected == "" {
				assert.NotContains(t, project, "selected>")
			} else {
				assert.Contains(t, project, `<option value="`+tt.selected+`" selected>`)
			}
			if name == "refused token" {
				assert.Contains(t, body, `name="max_requests" min="1" placeholder="Unlimited" value="7">`)
			}
			assert.NotContains(t, body, "No project exists yet")
			const inactive = `Project &lt;Name&gt; is inactive and cannot get new tokens. <a href="/projects/project-2/edit">Activate it</a> or choose another project.`
			assert.Equal(t, name == "inactive project", strings.Contains(body, inactive))
		})
	}
}

func TestTokenForm_WithoutProject(t *testing.T) {
	body := emptyStatesPage(t, 0, http.MethodGet, "/tokens/new", "")
	assert.Contains(t, body, `No project exists yet. <a href="/projects/new">Create a project</a> first.`)
	assert.Contains(t, body, `aria-describedby="project_help"`)
	assert.Contains(t, body, `id="project_help"`)

	// The projects are unknown here, so the page must not say that none exists.
	body = emptyStatesPage(t, -1, http.MethodPost, "/tokens", "project_id=project-1&duration_minutes=5")
	require.Contains(t, body, "Failed to create token")
	assert.NotContains(t, body, "No project exists yet")
}

func TestTokensList_NewTokenLinksKeepProject(t *testing.T) {
	// The button at the top and the button of the empty list
	body := emptyStatesPage(t, 1, http.MethodGet, "/tokens?project_id=project-1", "")
	assert.Equal(t, 2, strings.Count(body, `<a href="/tokens/new?project_id=project-1" class="btn btn-success">`))
	body = emptyStatesPage(t, 1, http.MethodGet, "/tokens", "")
	assert.Equal(t, 2, strings.Count(body, `<a href="/tokens/new" class="btn btn-success">`))
}

func TestAuditList_EmptyReason(t *testing.T) {
	const none, noMatch = "No audit events have been recorded yet.", "No audit event matches the search or the filters."
	const all = `<a href="/audit" class="btn btn-primary">`
	body := emptyStatesPage(t, 0, http.MethodGet, "/audit?page_size=5", "")
	assert.Contains(t, body, none)
	assert.NotContains(t, body, noMatch)
	assert.NotContains(t, body, all)
	for _, query := range []string{"search=x", "action=token.create"} {
		body = emptyStatesPage(t, 0, http.MethodGet, "/audit?"+query, "")
		assert.Contains(t, body, noMatch, query)
		assert.Contains(t, body, all, query)
		assert.NotContains(t, body, none, query)
	}
}
