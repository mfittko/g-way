package plugins

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sofatutor/llm-proxy/internal/dispatcher"
)

// statusError turns the HTTP status of a backend into the result of SendEvents.
// The errors do not hold the response body, because it can repeat the prompt and the dispatcher logs the errors.
func statusError(backend string, status int) error {
	if status >= 200 && status < 300 {
		return nil
	}
	msg := fmt.Sprintf("%s API returned status %d", backend, status)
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
