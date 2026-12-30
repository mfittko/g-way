package dispatcher

// PermanentBackendError reports that the backend does not accept a batch.
type PermanentBackendError struct {
	Msg string
	// Retry asks for RetryAttempts more attempts before the batch is dropped. Without it, the batch is dropped at once.
	Retry bool
}

func (e *PermanentBackendError) Error() string {
	return e.Msg
}
