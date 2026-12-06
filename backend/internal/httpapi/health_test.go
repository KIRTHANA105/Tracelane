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
	h := NewRouter(quietLogger(), []health.Check{check("database", errors.New("down"))})
	rec, body := do(t, h, http.MethodGet, "/api/v1/health")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if body["status"] != "ok" || body["simulated"] != true {
		t.Errorf("unexpected body: %v", body)
	}
}

func TestReadyReturns200WhenAllChecksPass(t *testing.T) {
	h := NewRouter(quietLogger(), []health.Check{check("database", nil), check("migrations", nil)})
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
	})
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
	h := NewRouter(quietLogger(), []health.Check{slow})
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
	h := NewRouter(quietLogger(), []health.Check{slow("database"), slow("migrations")})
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

func TestHealthRejectsWrongMethod(t *testing.T) {
	h := NewRouter(quietLogger(), nil)
	rec, _ := do(t, h, http.MethodPost, "/api/v1/health")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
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
