package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/clearset/backend/internal/health"
)

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func check(name string, err error) health.Check {
	return health.Check{Name: name, Run: func(context.Context) error { return err }}
}

func do(t *testing.T, h http.Handler, method, path string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	var body map[string]any
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid JSON body %q: %v", rec.Body.String(), err)
		}
	}
	return rec, body
}

func TestHealthIsOKEvenWhenDependenciesFail(t *testing.T) {
	h := NewRouter(quietLogger(), []health.Check{check("database", errors.New("down"))}, nil)
	rec, body := do(t, h, http.MethodGet, "/api/v1/health")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if body["status"] != "ok" || body["simulated"] != true {
		t.Errorf("unexpected body: %v", body)
	}
}

func TestReadyReturns200WhenAllChecksPass(t *testing.T) {
	h := NewRouter(quietLogger(), []health.Check{check("database", nil), check("migrations", nil)}, nil)
	rec, body := do(t, h, http.MethodGet, "/api/v1/ready")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if body["status"] != "ready" {
		t.Errorf("status field = %v, want ready", body["status"])
	}
}

func TestReadyReturns503AndHidesInternalErrorDetails(t *testing.T) {
	secret := "dial tcp 10.0.0.5:5432: password authentication failed for user clearset"
	h := NewRouter(quietLogger(), []health.Check{
		check("database", errors.New(secret)),
		check("migrations", health.Public("schema at version 5, expected 7")),
	}, nil)
	rec, body := do(t, h, http.MethodGet, "/api/v1/ready")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if body["status"] != "not_ready" {
		t.Errorf("status field = %v, want not_ready", body["status"])
	}
	if strings.Contains(rec.Body.String(), "10.0.0.5") || strings.Contains(rec.Body.String(), "password") {
		t.Errorf("internal error leaked to client: %s", rec.Body.String())
	}
	checks := body["checks"].(map[string]any)
	if got := checks["database"].(map[string]any)["detail"]; got != "unavailable" {
		t.Errorf("database detail = %v, want unavailable", got)
	}
	if got := checks["migrations"].(map[string]any)["detail"]; got != "schema at version 5, expected 7" {
		t.Errorf("migrations detail = %v", got)
	}
}

func TestReadyHonoursCheckTimeout(t *testing.T) {
	slow := health.Check{Name: "database", Run: func(ctx context.Context) error {
		<-ctx.Done() // blocks until the handler's per-check timeout fires
		return ctx.Err()
	}}
	h := NewRouter(quietLogger(), []health.Check{slow}, nil)
	rec, _ := do(t, h, http.MethodGet, "/api/v1/ready")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestReadyRunsChecksConcurrently(t *testing.T) {
	slow := func(name string) health.Check {
		return health.Check{Name: name, Run: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}}
	}
	h := NewRouter(quietLogger(), []health.Check{slow("database"), slow("migrations")}, nil)
	start := time.Now()
	rec, _ := do(t, h, http.MethodGet, "/api/v1/ready")
	elapsed := time.Since(start)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	// Sequential would take ~2 x checkTimeout.
	if elapsed > checkTimeout+checkTimeout/2 {
		t.Fatalf("ready took %v; checks are not running concurrently", elapsed)
	}
}

func TestWrongMethodIsJSON405WithAllowHeader(t *testing.T) {
	h := NewRouter(quietLogger(), nil, nil)
	rec, body := do(t, h, http.MethodPost, "/api/v1/health")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("Content-Type = %q, want JSON; body %q", rec.Header().Get("Content-Type"), rec.Body.String())
	}
	if allow := rec.Header().Get("Allow"); !strings.Contains(allow, "GET") {
		t.Errorf("Allow header = %q, want it to list GET", allow)
	}
	if body["error"].(map[string]any)["code"] != "method_not_allowed" {
		t.Errorf("unexpected body: %v", body)
	}
}

func TestUnknownPathIsJSON404(t *testing.T) {
	h := NewRouter(quietLogger(), nil, nil)
	for _, path := range []string{"/api/v1/nope", "/", "/api/v1/health/extra"} {
		rec, body := do(t, h, http.MethodGet, path)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d, want 404", path, rec.Code)
		}
		if !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s: Content-Type = %q, want JSON; body %q", path, rec.Header().Get("Content-Type"), rec.Body.String())
		}
		if body["error"].(map[string]any)["code"] != "not_found" {
			t.Errorf("%s: unexpected body: %v", path, body)
		}
	}
}

func TestHandlerJSONErrorsAreNotRewritten(t *testing.T) {
	// A handler's own JSON 404 (e.g. "payment not found") must pass through unchanged.
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"payment_not_found","message":"x"}}`))
	})
	rec, body := do(t, jsonMuxErrors(inner), http.MethodGet, "/x")
	if rec.Code != http.StatusNotFound || body["error"].(map[string]any)["code"] != "payment_not_found" {
		t.Fatalf("handler response was altered: %d %s", rec.Code, rec.Body.String())
	}
}

func TestPanicBecomes500JSON(t *testing.T) {
	boom := recoverPanics(quietLogger(), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	rec, body := do(t, boom, http.MethodGet, "/x")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if body["error"].(map[string]any)["code"] != "internal_error" {
		t.Errorf("unexpected body: %v", body)
	}
}
