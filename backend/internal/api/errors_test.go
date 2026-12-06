package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func writeErr(t *testing.T, err error) (int, map[string]any, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	WriteErr(rec, httptest.NewRequest("GET", "/x", nil), slog.New(slog.NewTextHandler(io.Discard, nil)), err)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("not JSON: %s", rec.Body.String())
	}
	return rec.Code, body, rec.Body.String()
}

func TestWriteErrMapsPostgresErrors(t *testing.T) {
	cases := []struct {
		code   string
		status int
		api    string
	}{
		{"23505", 409, "conflict"},
		{"23503", 422, "invalid_reference"},
		{"23514", 422, "constraint_violation"},
	}
	for _, c := range cases {
		status, body, _ := writeErr(t, &pgconn.PgError{Code: c.code, ConstraintName: "some_constraint"})
		if status != c.status || body["error"].(map[string]any)["code"] != c.api {
			t.Errorf("%s: got %d %v", c.code, status, body)
		}
	}
}

func TestWriteErrHidesUnexpectedErrors(t *testing.T) {
	status, body, raw := writeErr(t, errors.New("dial tcp 10.0.0.5:5432: secret detail"))
	if status != http.StatusInternalServerError || body["error"].(map[string]any)["code"] != "internal_error" {
		t.Fatalf("got %d %v", status, body)
	}
	if strings.Contains(raw, "10.0.0.5") || strings.Contains(raw, "secret") {
		t.Fatalf("internal detail leaked: %s", raw)
	}
}

func TestWriteErrIncludesFieldErrors(t *testing.T) {
	var v Validator
	v.Add("amount_minor", "must be greater than 0")
	v.Check(false, "currency", "must be INR")
	v.Check(true, "priority", "never shown")
	status, body, _ := writeErr(t, v.Err())
	if status != 400 {
		t.Fatalf("status = %d", status)
	}
	fields := body["error"].(map[string]any)["fields"].([]any)
	if len(fields) != 2 {
		t.Fatalf("fields = %v", fields)
	}
}

func TestValidatorNoErrorsIsNil(t *testing.T) {
	var v Validator
	v.Check(true, "x", "y")
	if v.Err() != nil {
		t.Fatal("expected nil error")
	}
}
