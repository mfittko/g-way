package dispatcher

import (
	"context"
	"encoding/json"
	"time"

	"github.com/sofatutor/llm-proxy/internal/eventbus"
)

// EventPayload represents the extended event format for external services
type EventPayload struct {
	Type         string          `json:"type"`
	Event        string          `json:"event"`
	RunID        string          `json:"runId"`
	ParentRunID  *string         `json:"parentRunId,omitempty"`
	Name         *string         `json:"name,omitempty"`
	Timestamp    time.Time       `json:"timestamp"`
	Input        json.RawMessage `json:"input,omitempty"`
	InputBase64  string          `json:"input_base64,omitempty"` // base64 if not valid JSON
	Output       json.RawMessage `json:"output,omitempty"`
	OutputBase64 string          `json:"output_base64,omitempty"` // base64 if not valid JSON

	// Additional fields for enhanced observability
	UserID      *string        `json:"userId,omitempty"`
	TokensUsage *TokensUsage   `json:"tokensUsage,omitempty"`
	UserProps   map[string]any `json:"userProps,omitempty"`
	Extra       map[string]any `json:"extra,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
	Tags        []string       `json:"tags,omitempty"`
	LogID       int64          `json:"log_id"` // Unique, monotonic event log ID
}

// TokensUsage represents the token counts that the provider reported. Estimates are never included.
type TokensUsage struct {
	Completion int `json:"completion"`
	Prompt     int `json:"prompt"`
	Cached     int `json:"cached,omitempty"` // Prompt tokens read from the provider's prompt cache
}

// BackendPlugin defines the interface for dispatcher backends
type BackendPlugin interface {
	// Init initializes the plugin with configuration
	Init(cfg map[string]string) error

	// SendEvents sends a batch of events to the backend.
	//
	// nil means that the backend accepted the whole batch. A PermanentBackendError means that the
	// backend does not accept it: the service drops the batch, with Retry after RetryAttempts retries.
	// After any other error, the service calls again with the same batch until it is accepted,
	// refused or the service stops.
	//
	// The service logs the errors, so an error must not contain content of an event or of an answer.
	// The service calls from Workers goroutines at the same time.
	SendEvents(ctx context.Context, events []EventPayload) error

	// Close cleans up any resources used by the plugin
	Close() error
}

// EventTransformer transforms eventbus.Event to EventPayload
type EventTransformer interface {
	Transform(evt eventbus.Event) (*EventPayload, error)
}
