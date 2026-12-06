package api

import (
	"log/slog"
	"net/http"
)

// HandlerFunc is an HTTP handler that reports failure by returning an error.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

// Handler adapts fn: any returned error is written with WriteErr, so every
// failure uses the same JSON envelope and unexpected errors are never leaked.
func Handler(logger *slog.Logger, fn HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := fn(w, r); err != nil {
			WriteErr(w, r, logger, err)
		}
	}
}
