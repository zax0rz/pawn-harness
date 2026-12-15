package harness

import (
	"encoding/json"
	"errors"
)

// ErrorCode is a stable machine-readable error classification shared across CLI and MCP.
type ErrorCode string

const (
	CodeInvalid     ErrorCode = "invalid"
	CodeDenied      ErrorCode = "denied"
	CodeConflict    ErrorCode = "conflict"
	CodeUnavailable ErrorCode = "unavailable"
)

// Error represents a sanitized, client-safe domain error.
type Error struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
}

func (e *Error) Error() string {
	return string(e.Code) + ": " + e.Message
}

// ErrorEnvelope is the top-level JSON structure returned on errors.
type ErrorEnvelope struct {
	Error *Error `json:"error"`
}

// NewError constructs a sanitized client-safe domain error.
func NewError(code ErrorCode, message string) *Error {
	return &Error{Code: code, Message: message}
}

func InvalidError(message string) *Error     { return NewError(CodeInvalid, message) }
func DeniedError(message string) *Error      { return NewError(CodeDenied, message) }
func ConflictError(message string) *Error    { return NewError(CodeConflict, message) }
func UnavailableError(message string) *Error { return NewError(CodeUnavailable, message) }

// SanitizeError ensures only a client-safe *Error is ever exposed.
func SanitizeError(err error) *Error {
	if err == nil {
		return nil
	}
	var he *Error
	if errors.As(err, &he) && he != nil {
		return he
	}
	return UnavailableError("storage unavailable")
}

// ExitCode maps a domain error to the documented CLI exit code.
// 0 = ok, 2 = invalid, 3 = denied, 4 = conflict, 5 = unavailable.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	he := SanitizeError(err)
	switch he.Code {
	case CodeInvalid:
		return 2
	case CodeDenied:
		return 3
	case CodeConflict:
		return 4
	case CodeUnavailable:
		return 5
	default:
		return 5
	}
}

// MarshalErrorJSON encodes an error into a sanitized ErrorEnvelope JSON payload.
func MarshalErrorJSON(err error) []byte {
	env := ErrorEnvelope{Error: SanitizeError(err)}
	b, mErr := json.Marshal(env)
	if mErr != nil {
		return []byte(`{"error":{"code":"unavailable","message":"internal error"}}`)
	}
	return b
}
