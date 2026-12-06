// Package health defines readiness checks shared by the HTTP layer and the
// components being checked, without creating an import cycle between them.
package health

import (
	"context"
	"errors"
)

// Check is one named readiness probe. Run returns nil when healthy.
type Check struct {
	Name string
	Run  func(ctx context.Context) error
}

// publicError carries a message that is safe to show to API clients.
type publicError struct{ msg string }

func (e publicError) Error() string { return e.msg }

// Public wraps a client-safe message. Errors not created with Public are
// reported to clients only as "unavailable"; their details go to the logs.
func Public(msg string) error { return publicError{msg: msg} }

// PublicMessage returns the client-safe message for err.
func PublicMessage(err error) string {
	var pe publicError
	if errors.As(err, &pe) {
		return pe.msg
	}
	return "unavailable"
}
