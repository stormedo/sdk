package stormedo

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ErrInvalidInput is wrapped by every error returned for invalid arguments.
// These errors are returned before any request is sent.
var ErrInvalidInput = errors.New("stormedo: invalid input")

// Error codes set by the SDK itself. Any other Code comes from the API, such
// as "validation_error" or "plan_limit_exceeded".
const (
	// CodeInvalidResponse means the API response was not valid JSON, had an
	// unexpected shape, or held a field of the wrong type.
	CodeInvalidResponse = "invalid_response"
	// CodeNetworkError means no complete response was received, even after
	// the single automatic retry.
	CodeNetworkError = "network_error"
	// CodeRequestAborted means the context was cancelled or its deadline
	// passed. Aborted requests are never retried.
	CodeRequestAborted = "request_aborted"
	// CodeHTTPError means the API returned a failure without an error code.
	CodeHTTPError = "http_error"
)

const codePlanLimitExceeded = "plan_limit_exceeded"

// Error is returned for every failure after input validation. Use
// [errors.As] to read it.
type Error struct {
	// Code is a stable error code: one of the Code constants or an API code.
	Code string
	// Status is the HTTP status, or 0 when no response was received.
	Status int
	// RequestID is the API request ID, or empty when unknown.
	RequestID string
	// Message is a human-readable description.
	Message string
	// Details holds the API's structured error details as raw JSON, or nil.
	Details json.RawMessage

	cause error
}

func (e *Error) Error() string {
	text := "stormedo: " + e.Code
	if e.Status != 0 {
		text += fmt.Sprintf(" (HTTP %d)", e.Status)
	}
	text += ": " + e.Message
	if e.cause != nil {
		text += ": " + e.cause.Error()
	}
	return text
}

// Unwrap returns the underlying transport, context, or decoding error, if any.
// For a request_aborted error it returns the context error, so
// errors.Is(err, context.DeadlineExceeded) works.
func (e *Error) Unwrap() error {
	return e.cause
}

func invalidInput(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidInput, fmt.Sprintf(format, args...))
}
