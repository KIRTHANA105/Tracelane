package api

import (
	"net/http"
	"strings"
)

// PathUUID returns the named path value if it is a UUID, or a 400 error.
func PathUUID(r *http.Request, name string) (string, error) {
	v := strings.TrimSpace(r.PathValue(name))
	if !IsUUID(v) {
		return "", Validation([]FieldError{{Field: name, Message: "must be a UUID"}})
	}
	return strings.ToLower(v), nil
}

// NotFound builds a 404 for a missing resource.
func NotFound(code, message string) *Error {
	return NewError(http.StatusNotFound, code, message)
}
