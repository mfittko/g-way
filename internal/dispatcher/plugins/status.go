package plugins

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/mfittko/gway/internal/dispatcher"
)

// newClient returns the HTTP client for a backend. It returns a redirect as the answer and does not follow it,
// because a redirect can turn the POST into a GET without the event, or send the event and the key to another address.
func newClient() *http.Client {
	return &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// statusError turns the HTTP status of a backend into the result of SendEvents.
// The errors do not hold the response body, because it can repeat the prompt and the dispatcher logs the errors.
func statusError(backend string, status int) error {
	if status >= 200 && status < 300 {
		return nil
	}
	msg := fmt.Sprintf("%s API returned status %d", backend, status)
	if status >= 300 && status < 400 {
		return errors.New(msg) // describes the address
	}
	switch status {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound,
		http.StatusMethodNotAllowed, http.StatusRequestTimeout, http.StatusTooManyRequests,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		// These describe the key, the address, the account or the availability.
		return errors.New(msg)
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		// These describe the event.
		return &dispatcher.PermanentBackendError{Msg: msg}
	default:
		return &dispatcher.PermanentBackendError{Msg: msg, Retry: true}
	}
}
