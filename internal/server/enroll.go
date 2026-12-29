package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/sofatutor/llm-proxy/internal/audit"
)

// enrollLimitKey names the single global bucket that limits POST /enroll.
const enrollLimitKey = "enroll"

// handleEnroll creates a token for the configured enrollment project.
// It checks the key before the limit, so a caller without the key cannot use up the limit.
// It does not read the request body.
func (s *Server) handleEnroll(w http.ResponseWriter, r *http.Request) {
	key, hasBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	// Digests have equal lengths, so the comparison time does not depend on the key length.
	got, want := sha256.Sum256([]byte(key)), sha256.Sum256([]byte(s.config.EnrollmentKey))
	if subtle.ConstantTimeCompare(got[:], want[:]) != 1 || !hasBearer {
		http.Error(w, `{"error":"missing or invalid enrollment key"}`, http.StatusUnauthorized)
		return
	}
	if !s.enrollLimiter.Allow(enrollLimitKey) {
		http.Error(w, `{"error":"enrollment limit exceeded"}`, http.StatusTooManyRequests)
		return
	}
	maxRequests := s.config.EnrollmentTokenMaxRequests
	s.createToken(w, r, audit.ActorEnrollment, http.StatusCreated, s.config.EnrollmentProjectID, s.config.EnrollmentTokenDurationMinutes, &maxRequests)
}
