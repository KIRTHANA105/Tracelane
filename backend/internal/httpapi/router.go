package httpapi

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/clearset/backend/internal/account"
	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/bank"
	"github.com/clearset/backend/internal/batch"
	"github.com/clearset/backend/internal/health"
	"github.com/clearset/backend/internal/ledger"
	"github.com/clearset/backend/internal/payment"
	"github.com/clearset/backend/internal/settlement"
	"github.com/jackc/pgx/v5/pgxpool"
)

// NewRouter builds the /api/v1 HTTP handler. pool may be nil in unit tests
// that only exercise the health endpoints and middleware.
func NewRouter(logger *slog.Logger, readinessChecks []health.Check, pool *pgxpool.Pool) http.Handler {
	mux := http.NewServeMux()

	hh := &healthHandler{logger: logger, checks: readinessChecks}
	mux.HandleFunc("GET /api/v1/health", hh.health)
	mux.HandleFunc("GET /api/v1/ready", hh.ready)

	if pool != nil {
		bank.Register(mux, pool, logger)
		account.Register(mux, pool, logger)
		payment.Register(mux, pool, logger)
		batch.Register(mux, pool, logger)
		ledger.Register(mux, pool, logger)
		settlement.Register(mux, pool, logger)
	}

	return recoverPanics(logger, logRequests(logger, jsonMuxErrors(mux)))
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// logRequests emits one structured log line per request.
func logRequests(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		logger.Info("http request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

// recoverPanics turns a handler panic into a safe 500 instead of a dropped connection.
func recoverPanics(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				logger.Error("panic in handler", "panic", v, "path", r.URL.Path)
				api.WriteError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// jsonMuxErrors rewrites the plain-text 404 and 405 replies that http.ServeMux
// generates itself (unknown path, or known path with the wrong method) into the
// standard JSON error envelope. The Allow header on 405 is kept. Responses from
// our own handlers are already JSON and pass through untouched, because only
// text/plain error replies are rewritten.
func jsonMuxErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&muxErrorWriter{ResponseWriter: w}, r)
	})
}

type muxErrorWriter struct {
	http.ResponseWriter
	wroteHeader bool
	swallow     bool // body replaced by JSON; drop the mux's plain-text body
}

func (w *muxErrorWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	isPlain := strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain")
	if !isPlain || (code != http.StatusNotFound && code != http.StatusMethodNotAllowed) {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.swallow = true
	w.Header().Del("X-Content-Type-Options")
	w.Header().Del("Content-Length")
	if code == http.StatusNotFound {
		api.WriteError(w.ResponseWriter, code, "not_found", "no API route matches this path")
		return
	}
	api.WriteError(w.ResponseWriter, code, "method_not_allowed",
		"method not allowed for this path; see the Allow header")
}

func (w *muxErrorWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.swallow {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}
