package admin

import (
	"encoding/json"
	"html"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestTokenDialogs_NameTokenAndProject checks the values that the two dialogs of token-utils.js show.
func TestTokenDialogs_NameTokenAndProject(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{}
	templates := template.Must(template.New("").Funcs(s.templateFuncs()).ParseGlob("../../web/templates/*.html"))
	templates = template.Must(templates.ParseGlob("../../web/templates/*/*.html"))

	for _, tt := range []struct {
		name, expiresAt, projectID, wantListProject, wantCall string
		active                                                bool
	}{
		{"active", "2999-01-01T00:00:00Z", "project-1", "First", "revokeToken", true},
		{"inactive", "2999-01-01T00:00:00Z", "project-1", "First", "reactivateToken", false},
		{"active without expiry", "", "project-1", "First", "revokeToken", true},
		{"inactive without expiry", "", "project-1", "First", "reactivateToken", false},
		{"project not in the list", "", "project-2", "project-2", "revokeToken", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			token := map[string]any{"id": "token-1", "token": "****", "project_id": tt.projectID, "is_active": tt.active}
			if tt.expiresAt != "" {
				token["expires_at"] = tt.expiresAt
			}
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				project := map[string]any{"id": "project-1", "name": "First"}
				body := map[string]any{
					"/manage/tokens":                   []any{token},
					"/manage/tokens/token-1":           token,
					"/manage/projects":                 []any{project},
					"/manage/projects/" + tt.projectID: project,
				}[r.URL.Path]
				_ = json.NewEncoder(w).Encode(body)
			}))
			defer api.Close()

			engine := gin.New()
			engine.SetHTMLTemplate(templates)
			engine.Use(func(c *gin.Context) {
				c.Set("apiClient", APIClientInterface(NewAPIClient(api.URL, "management-token")))
			})
			engine.GET("/tokens", s.handleTokensList)
			engine.GET("/tokens/:token", s.handleTokensShow)
			get := func(path string) string {
				w := httptest.NewRecorder()
				engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				return html.UnescapeString(w.Body.String())
			}

			list := get("/tokens")
			require.Contains(t, list, tt.wantCall+"('token-1', '"+tt.wantListProject+"')")
			action := strings.ToUpper(tt.wantCall[:1]) + strings.TrimSuffix(tt.wantCall[1:], "Token")
			require.Contains(t, list, `title="`+action+` Token token-1"`)
			require.Contains(t, get("/tokens/token-1"), tt.wantCall+"('token-1', 'First')")
		})
	}
}
