package admin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/mfittko/gway/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResultMessages checks that the page after an action shows its result once, and only in the same session.
func TestResultMessages(t *testing.T) {
	const id = "4d84b402-2953-4f88-8a5c-627798e67c15"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/manage/projects" || r.URL.Path == "/manage/tokens"):
			_, _ = io.WriteString(w, `[]`)
		case r.URL.Path == "/manage/tokens/expired":
			_, _ = io.WriteString(w, `{"expires_at":"2020-01-01T00:00:00Z"}`)
		default:
			_, _ = fmt.Fprintf(w, `{"id":%q,"name":"<b>Shop"}`, id)
		}
	}))
	defer api.Close()
	s, err := NewServer(&config.Config{LogLevel: "info", AdminUI: config.AdminUIConfig{
		APIBaseURL: api.URL, TemplateDir: filepath.Join("..", "..", "web", "templates"),
	}})
	require.NoError(t, err)
	cookie, other := adminLogin(t, s, "", nil), adminLogin(t, s, "", nil)

	for _, tt := range []struct{ name, path, form, wantPage, want string }{
		{"create project", "/projects", "name=n&api_key=k", "/projects/" + id, "Project &lt;b&gt;Shop is created."},
		{"save project", "/projects/" + id, "_method=PUT&name=n", "/projects/" + id, "Project &lt;b&gt;Shop is saved."},
		{"revoke all tokens", "/projects/" + id + "/revoke-tokens", "", "/projects/" + id, "All tokens of project " + id + " are revoked."},
		{"reactivate token", "/tokens/" + id, "_method=PUT&is_active=true", "/tokens/" + id, "Token " + id + " is active again."},
		{"save token", "/tokens/" + id, "_method=PUT&max_requests=5", "/tokens/" + id, "Token " + id + " is saved."},
		{"activate expired token", "/tokens/expired", "_method=PUT&is_active=true", "/tokens/expired", "Token expired is saved."},
		{"save token without a change", "/tokens/" + id, "_method=PUT&was_active=false", "/tokens/" + id, "Token " + id + " has no change to save."},
		{"revoke token", "/tokens/" + id, "_method=DELETE", "/tokens", "Token " + id + " is revoked."},
		{"revoke token in a filtered list", "/tokens/" + id + "?project_id=p1&page=2&size=5", "_method=DELETE", "/tokens?project_id=p1&page=2&size=5", "Token " + id + " is revoked."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := adminRequest(s, "POST", tt.path, tt.form, cookie, nil)
			require.Equal(t, http.StatusSeeOther, w.Code)
			require.Equal(t, tt.wantPage, w.Header().Get("Location"))

			show := func(c *http.Cookie) string {
				w := adminRequest(s, "GET", tt.wantPage, "", c, nil)
				require.Equal(t, http.StatusOK, w.Code)
				return w.Body.String()
			}
			assert.NotContains(t, show(other), "alert-success", "another session")
			page := show(cookie)
			assert.Contains(t, page, tt.want)
			assert.Contains(t, page, `alert-success alert-dismissible fade show" role="alert"`)
			assert.NotContains(t, show(cookie), "alert-success", "after a reload")
		})
	}
}

// TestLogin_NamesTheCause checks that only a refused token is called invalid.
func TestLogin_NamesTheCause(t *testing.T) {
	down := httptest.NewServer(nil)
	down.Close()
	for _, tt := range []struct {
		status, wantStatus int
		want               string
	}{
		{200, 500, "token was not checked"}, // the page of another server
		{401, 401, "Invalid management token"},
		{403, 401, "Invalid management token"},
		{404, 500, "token was not checked"},
		{503, 500, "token was not checked"},
		{0, 500, "token was not checked"}, // no connection
	} {
		t.Run(fmt.Sprint(tt.status), func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, "<html>")
			}))
			defer api.Close()
			s, _ := newAdminTestServer(t)
			s.config.AdminUI.APIBaseURL = api.URL
			if tt.status == 0 {
				s.config.AdminUI.APIBaseURL = down.URL
			}
			w := adminRequest(s, "POST", "/auth/login", "management_token=any", nil, nil)
			assert.Equal(t, tt.wantStatus, w.Code)
			assert.Contains(t, w.Body.String(), tt.want)
			assert.Equal(t, tt.wantStatus == 401, strings.Contains(w.Body.String(), "Invalid management token"))
			assert.NotContains(t, w.Body.String(), "127.0.0.1")
			assert.Empty(t, w.Result().Cookies())
		})
	}
}

// brokenAnswer is a connection that ends while the client reads the answer.
type brokenAnswer struct{}

func (brokenAnswer) RoundTrip(*http.Request) (*http.Response, error) {
	body := iotest.ErrReader(errors.New("read tcp 127.0.0.1:50000->127.0.0.1:8080: connection reset by peer"))
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
}

// TestClientErrors_Advice checks that no text asks the user to repeat a change that can be complete.
func TestClientErrors_Advice(t *testing.T) {
	down := httptest.NewServer(nil)
	down.Close()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGatewayTimeout) }))
	defer gateway.Close()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>") }))
	defer page.Close()
	// The first part of the path is the status of the answer.
	jsonError := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, _ := strconv.Atoi(strings.Split(r.URL.Path, "/")[1])
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":"no upstream"}`)
	}))
	defer jsonError.Close()
	// The client repeats a change as GET after a 301.
	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/new" {
			http.Redirect(w, r, "/new", http.StatusMovedPermanently)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer moved.Close()
	require.EqualError(t, NewAPIClient(jsonError.URL+"/500", "").RevokeToken(context.Background(), "id"), "API error (500): no upstream")
	for name, client := range map[string]*APIClient{
		"no answer":        NewAPIClient(down.URL, ""),
		"broken answer":    {httpClient: &http.Client{Transport: brokenAnswer{}}, baseURL: down.URL},
		"gateway":          NewAPIClient(gateway.URL, ""),
		"gateway JSON 502": NewAPIClient(jsonError.URL+"/502", ""),
		"gateway JSON 503": NewAPIClient(jsonError.URL+"/503", ""),
		"gateway JSON 504": NewAPIClient(jsonError.URL+"/504", ""),
		"other server":     NewAPIClient(page.URL, ""),
		"redirect":         NewAPIClient(moved.URL, ""),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := client.GetToken(context.Background(), "id")
			if name == "redirect" {
				require.NoError(t, err, "a redirect keeps the method GET")
			} else {
				require.ErrorContains(t, err, "then try again")
			}
			_, createErr := client.CreateToken(context.Background(), "id", 1, nil)
			for _, err := range []error{
				createErr,
				client.RevokeToken(context.Background(), "id"),
				client.RevokeProjectTokens(context.Background(), "id"),
			} {
				require.ErrorContains(t, err, "The change can be complete")
				require.NotContains(t, err.Error(), "try again")
			}
		})
	}
}

// TestPageTimeout requests a page with two API calls while the API does not answer.
func TestPageTimeout(t *testing.T) {
	s, _ := newAdminTestServer(t)
	assert.Equal(t, 30*time.Second, s.pageTimeout, "a bulk revocation keeps the time that it had")
	assert.Less(t, s.pageTimeout, s.server.WriteTimeout)

	api := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server sees the end of the connection only after the body
		<-r.Context().Done()
	}))
	defer api.Close()
	s.config.AdminUI.APIBaseURL = api.URL
	s.pageTimeout = 500 * time.Millisecond
	s.sessions.Store("known-id", session{token: adminTestToken, expires: time.Now().Add(time.Hour)})
	admin := httptest.NewUnstartedServer(s.server.Handler)
	admin.Config.WriteTimeout = 950 * time.Millisecond // shorter than two limits
	admin.Start()
	defer admin.Close()

	r, err := http.NewRequest("POST", admin.URL+"/tokens", strings.NewReader("project_id=p1&duration_minutes=60"))
	require.NoError(t, err)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "known-id"})
	resp, err := http.DefaultClient.Do(r)
	require.NoError(t, err, "the user gets a page")
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	assert.Contains(t, string(body), "The change can be complete")
}

// TestClientErrors_HideTheAddress checks the errors that the admin UI shows to the user.
func TestClientErrors_HideTheAddress(t *testing.T) {
	down := httptest.NewServer(nil)
	down.Close()
	for _, tt := range []struct{ name, id, want string }{
		{"no connection", "id", "the Management API does not answer"},
		{"broken answer", "id", "failed to decode response"},
		{"invalid ID", "secret%zz", "failed to create request"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := NewAPIClient(down.URL, "management-token")
			if tt.name == "broken answer" {
				client.httpClient.Transport = brokenAnswer{}
			}
			_, err := client.GetToken(context.Background(), tt.id)
			require.ErrorContains(t, err, tt.want)
			for _, hidden := range []string{"127.0.0.1", "/manage/", "secret", "management-token"} {
				assert.NotContains(t, err.Error(), hidden)
			}
		})
	}
}
