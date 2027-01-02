package admin

import (
	"bytes"
	"html/template"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func repoRootDirForTests(t *testing.T) string {
	t.Helper()
	_, filename, _, ok := runtime.Caller(0)
	require.True(t, ok)
	// filename is .../internal/admin/templates_test.go
	return filepath.Clean(filepath.Join(filepath.Dir(filename), "..", ".."))
}

func parseTemplatesForTests(t *testing.T) *template.Template {
	t.Helper()
	templateDir := filepath.Join(repoRootDirForTests(t), "web", "templates")
	s := &Server{assetVersion: "test"}
	tmpl := template.Must(template.New("").Funcs(s.templateFuncs()).ParseGlob(filepath.Join(templateDir, "*.html")))
	return template.Must(tmpl.ParseGlob(filepath.Join(templateDir, "*", "*.html")))
}

func TestEditTemplates_SendShownStatus(t *testing.T) {
	tmpl := parseTemplatesForTests(t)
	for _, page := range []string{"tokens/edit.html", "projects/edit.html"} {
		for _, active := range []bool{true, false} {
			var buf bytes.Buffer
			require.NoError(t, tmpl.ExecuteTemplate(&buf, page, map[string]any{
				"title":   "Edit",
				"active":  "tokens",
				"token":   &Token{ID: "tok-1", ProjectID: "1", IsActive: active},
				"project": &Project{ID: "1", Name: "Test Project", IsActive: active},
				"tokenID": "tok-1",
			}))
			assert.Contains(t, buf.String(), `<input type="hidden" name="was_active" value="`+strconv.FormatBool(active)+`">`, page)
		}
	}
}

func TestTokenEditTemplate_SendsShownLimit(t *testing.T) {
	tmpl := parseTemplatesForTests(t)
	for want, limit := range map[string]*int{"10": new(10), "": nil} {
		var buf bytes.Buffer
		require.NoError(t, tmpl.ExecuteTemplate(&buf, "tokens/edit.html", map[string]any{
			"token":   &Token{ID: "tok-1", ProjectID: "1", MaxRequests: limit},
			"project": &Project{ID: "1", Name: "Test Project"},
			"tokenID": "tok-1",
		}))
		assert.Contains(t, buf.String(), `<input type="hidden" name="was_max_requests" value="`+want+`">`)
	}
}

func TestTokensListTemplate_TotalResponsesServedIsSum(t *testing.T) {
	tmpl := parseTemplatesForTests(t)

	upstream := 12
	cacheHits := 34
	data := map[string]any{
		"title":        "Tokens",
		"active":       "tokens",
		"tokens":       []Token{{ID: "tok-1", Token: "secret", ProjectID: "1", IsActive: true, RequestCount: upstream, CacheHitCount: cacheHits, CreatedAt: time.Now()}},
		"pagination":   &Pagination{Page: 1, PageSize: 10, TotalItems: 1, TotalPages: 1},
		"projectId":    "",
		"projectNames": map[string]string{"1": "Test Project"},
		"now":          time.Now(),
		"currentTime":  time.Now(),
	}

	var buf bytes.Buffer
	require.NoError(t, tmpl.ExecuteTemplate(&buf, "tokens/list.html", data))

	expectedTotal := strconv.Itoa(upstream + cacheHits)
	require.Contains(t, buf.String(), expectedTotal)
}

func TestTemplates_ExternalFilesHaveIntegrity(t *testing.T) {
	templateDir := filepath.Join(repoRootDirForTests(t), "web", "templates")
	tagRe := regexp.MustCompile(`(?i)<(script|link)\b[^>]*>`)
	addressRe := regexp.MustCompile(`(?i)\s(?:src|href)\s*=\s*["']?((?:https?:)?//[^"'\s>]+)`)
	integrityRe := regexp.MustCompile(`\sintegrity="(sha384-[A-Za-z0-9+/]{64})"`)

	hashes := map[string]string{}
	require.NoError(t, filepath.WalkDir(templateDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(templateDir, path)
		if err != nil {
			return err
		}
		for _, match := range tagRe.FindAllStringSubmatch(string(content), -1) {
			tag := match[0]
			address := addressRe.FindStringSubmatch(tag)
			if address == nil {
				continue
			}
			if name == "login.html" {
				assert.NotEqual(t, "script", strings.ToLower(match[1]), "login.html loads an external script: %s", tag)
			}
			assert.Contains(t, tag, ` crossorigin="anonymous"`, name)
			integrity := integrityRe.FindStringSubmatch(tag)
			if !assert.NotNil(t, integrity, "%s: no SHA-384 integrity: %s", name, tag) {
				continue
			}
			if known, ok := hashes[address[1]]; ok {
				assert.Equal(t, known, integrity[1], "%s: another hash for %s", name, address[1])
			}
			hashes[address[1]] = integrity[1]
		}
		return nil
	}))
	require.NotEmpty(t, hashes, "no external file found")
}
