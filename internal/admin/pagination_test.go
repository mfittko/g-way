package admin

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestPagination_KeepsQuery opens the middle page of each list and checks that every link changes only the page.
func TestPagination_KeepsQuery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/manage/audit" {
			_, _ = w.Write([]byte(`{"events":[{"id":"1"}],"pagination":{"page":5,"total_pages":9}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(make([]struct{}, 9))
	}))
	defer api.Close()

	s := &Server{}
	engine := gin.New()
	engine.SetHTMLTemplate(parseTemplatesForTests(t))
	engine.Use(func(c *gin.Context) {
		c.Set("apiClient", APIClientInterface(NewAPIClient(api.URL, "management-token")))
	})
	engine.GET("/projects", s.handleProjectsList)
	engine.GET("/tokens", s.handleTokensList)
	engine.GET("/audit", s.handleAuditList)

	link := regexp.MustCompile(`class="page-link" href="([^"]*)"`)
	for _, path := range []string{
		"/projects?page=5&size=1",
		"/tokens?page=5&size=1&project_id=project-1",
		"/audit?page=5&page_size=1&action=token.create&search=" + url.QueryEscape(`a&page=1 "><b>+%é`),
	} {
		t.Run(strings.Split(path[1:], "?")[0], func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, r)
			require.Equal(t, http.StatusOK, w.Code)

			var pages []string
			for _, m := range link.FindAllStringSubmatch(w.Body.String(), -1) {
				got, err := url.Parse(html.UnescapeString(m[1]))
				require.NoError(t, err)
				query := got.Query()
				pages = append(pages, query.Get("page"))
				query.Set("page", "5")
				require.Equal(t, r.URL.Query(), query, m[1])
			}
			// Previous, first page, window around the page, last page, Next
			require.Equal(t, []string{"4", "1", "3", "4", "5", "6", "7", "9", "6"}, pages)
		})
	}
}
