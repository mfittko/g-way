package admin

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestHandleLogin_LogShowsNoPartOfTheToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// Invented values. The second letter makes every piece of four characters belong to one marker only.
	const correctToken = "QMA1QMB2QMC3QMD4QME5QM"
	const wrongToken = "QWA1QWB2QWC3QWD4QWE5QW"

	tests := []struct {
		name, token string
		wantStatus  int
		wantEntries []string
	}{
		{"correct login", correctToken, http.StatusSeeOther, []string{"login attempt", "session saved"}},
		{"wrong login", wrongToken, http.StatusUnauthorized, []string{"login attempt", "token validation failed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zapcore.DebugLevel)
			s := &Server{engine: gin.New(), logger: zap.New(core)}
			s.engine.SetHTMLTemplate(template.Must(template.New("login.html").Parse("login")))
			s.ValidateTokenWithAPI = func(_ context.Context, token string) error {
				if token != correctToken {
					return errInvalidToken
				}
				return nil
			}
			s.engine.POST("/auth/login", s.handleLogin)

			form := url.Values{"management_token": {tt.token}, "remember_me": {"true"}}
			req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			s.engine.ServeHTTP(w, req)

			require.Equal(t, tt.wantStatus, w.Code)
			for _, message := range tt.wantEntries {
				assert.Equal(t, 1, logs.FilterMessage(message).Len(), message)
			}
			encoder := zapcore.NewJSONEncoder(zap.NewDevelopmentEncoderConfig())
			for _, entry := range logs.All() {
				line, err := encoder.EncodeEntry(entry.Entry, entry.Context)
				require.NoError(t, err)
				for i := 0; i+4 <= len(tt.token); i++ {
					require.NotContains(t, line.String(), tt.token[i:i+4])
				}
			}
		})
	}
}
