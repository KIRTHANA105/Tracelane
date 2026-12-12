// Package api holds HTTP helpers shared by every /api/v1 handler: the JSON
// response and error envelope, strict request decoding, field validation,
// query-string parsing, keyset pagination and database error mapping.
package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5/pgconn"
)

// FieldError describes one invalid input field.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// Error is an error with a client-safe HTTP representation.
type Error struct {
	Status  int
	Code    string
	Message string
	Fields  []FieldError
	Details map[string]any
	// RetryAfter, if > 0, is sent as the Retry-After header (seconds).
	RetryAfter int
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// serviceBusy is returned when a request's deadline passes while it waits
// for the database.
func serviceBusy() *Error {
	e := NewError(http.StatusServiceUnavailable, "service_busy", "the service is busy; retry later")
	e.RetryAfter = 5
	return e
}

// NewRef returns a short random id that ties a sanitized API message to its log line.
func NewRef() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "unavailable"
	}
	return hex.EncodeToString(b)
}

// NewError builds a client-safe error.
func NewError(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

// WithDetails returns e with extra machine-readable details attached.
func (e *Error) WithDetails(details map[string]any) *Error {
	e.Details = details
	return e
}

// Validation builds the 400 error for invalid fields.
func Validation(fields []FieldError) *Error {
	return &Error{Status: http.StatusBadRequest, Code: "validation_failed",
		Message: "request validation failed", Fields: fields}
}

type errorBody struct {
	Error errorPayload `json:"error"`
}

type errorPayload struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Fields  []FieldError   `json:"fields,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

// WriteJSON writes v as a JSON response with the given status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError writes the standard error envelope.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	WriteJSON(w, status, errorBody{Error: errorPayload{Code: code, Message: message}})
}

// WriteErr writes err as a JSON error response. *Error values are written as
// they are, known PostgreSQL constraint errors are mapped to 409/422, and
// anything else becomes a generic 500 whose details go only to the log.
func WriteErr(w http.ResponseWriter, r *http.Request, logger *slog.Logger, err error) {
	apiErr := AsError(err)
	if apiErr == nil {
		logger.Error("internal error", "method", r.Method, "path", r.URL.Path, "error", err)
		apiErr = NewError(http.StatusInternalServerError, "internal_error", "internal server error")
	}
	if apiErr.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(apiErr.RetryAfter))
	}
	WriteJSON(w, apiErr.Status, errorBody{Error: errorPayload{
		Code: apiErr.Code, Message: apiErr.Message, Fields: apiErr.Fields, Details: apiErr.Details,
	}})
}

// AsError converts err to a client-safe *Error, or returns nil if it is an
// unexpected error that must not be shown to clients.
func AsError(err error) *Error {
	var apiErr *Error
	if errors.As(err, &apiErr) {
		return apiErr
	}
	// The request's deadline passed while it waited for the database (for
	// example, for a free pool connection): a retryable 503, not a 500.
	if errors.Is(err, context.DeadlineExceeded) {
		return serviceBusy()
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		details := map[string]any{"constraint": pgErr.ConstraintName}
		switch pgErr.Code {
		case "23505": // unique_violation
			return NewError(http.StatusConflict, "conflict",
				"a record with the same unique value already exists").WithDetails(details)
		case "23503": // foreign_key_violation
			return NewError(http.StatusUnprocessableEntity, "invalid_reference",
				"a referenced record does not exist").WithDetails(details)
		case "23514": // check_violation
			return NewError(http.StatusUnprocessableEntity, "constraint_violation",
				"the change violates a database rule").WithDetails(details)
		}
	}
	return nil
}

// PgConstraint reports the SQLSTATE code and constraint name of a PostgreSQL
// error, if err is one.
func PgConstraint(err error) (code, constraint string, ok bool) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code, pgErr.ConstraintName, true
	}
	return "", "", false
}
