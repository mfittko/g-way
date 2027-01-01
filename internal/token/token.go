package token

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

const (
	// TokenPrefix is the prefix for all tokens
	TokenPrefix = "sk-"

	// TokenRegex is the regular expression for validating token format
	TokenRegexPattern = `^sk-[A-Za-z0-9_-]{22}$`
)

var (
	// TokenRegex is the compiled regular expression for token format validation
	TokenRegex = regexp.MustCompile(TokenRegexPattern)

	// ErrInvalidTokenFormat is returned when the token format is invalid
	ErrInvalidTokenFormat = errors.New("invalid token format")

	// ErrTokenDecodingFailed is returned when the token cannot be decoded
	ErrTokenDecodingFailed = errors.New("token decoding failed")
)

// GenerateToken returns a new token: the prefix and 16 random bytes in base64url.
// All 128 bits are random, because a plain SHA-256 hash in the database protects the token.
// Tokens of earlier versions hold a UUIDv7 in the same format.
func GenerateToken() (string, error) {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never returns an error
	return TokenPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// ValidateTokenFormat checks if the given token string follows the expected format.
// It does not check if the token exists or is valid in the database.
func ValidateTokenFormat(token string) error {
	// Fast-path structural validation (avoid regex + decode double work).
	// Tokens are: "sk-" + base64url(16 bytes) => 22 base64url chars.
	if len(token) != len(TokenPrefix)+22 {
		return ErrInvalidTokenFormat
	}
	if !strings.HasPrefix(token, TokenPrefix) {
		return ErrInvalidTokenFormat
	}

	// Attempt to decode the token to ensure it was properly generated.
	// This implicitly validates the base64url charset and length.
	if _, err := DecodeToken(token); err != nil {
		if errors.Is(err, ErrInvalidTokenFormat) {
			return ErrInvalidTokenFormat
		}
		return fmt.Errorf("%w: %v", ErrTokenDecodingFailed, err)
	}

	return nil
}

// DecodeToken checks the prefix, decodes the base64url part and returns its 16 bytes as a uuid.UUID.
// New tokens hold random bytes. Only tokens of earlier versions hold a UUIDv7.
func DecodeToken(token string) (uuid.UUID, error) {
	// Check if the token has the correct prefix
	if !strings.HasPrefix(token, TokenPrefix) {
		return uuid.UUID{}, ErrInvalidTokenFormat
	}

	// Remove the prefix
	encodedPart := strings.TrimPrefix(token, TokenPrefix)

	// Decode from base64
	uuidBytes, err := base64.RawURLEncoding.DecodeString(encodedPart)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("failed to decode token: %w", err)
	}

	// Copy the 16 bytes into a uuid.UUID. Any other length is an error.
	var id uuid.UUID
	if err := id.UnmarshalBinary(uuidBytes); err != nil {
		return uuid.UUID{}, fmt.Errorf("failed to unmarshal UUID: %w", err)
	}

	return id, nil
}
