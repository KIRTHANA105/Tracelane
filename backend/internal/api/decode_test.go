package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type sample struct {
	Name   string `json:"name"`
	Amount *int64 `json:"amount_minor"`
}

func decode(t *testing.T, contentType, body string) (sample, error) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	var s sample
	err := DecodeJSON(httptest.NewRecorder(), r, &s)
	return s, err
}

func wantAPIError(t *testing.T, err error, status int, code string) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("expected *api.Error %d %s, got %v", status, code, err)
	}
	if e.Status != status || e.Code != code {
		t.Fatalf("got %d %s (%s), want %d %s", e.Status, e.Code, e.Message, status, code)
	}
	return e
}

func TestDecodeAcceptsValidObject(t *testing.T) {
	s, err := decode(t, "application/json; charset=utf-8", `{"name":"a","amount_minor":100}`)
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "a" || s.Amount == nil || *s.Amount != 100 {
		t.Fatalf("decoded %+v", s)
	}
}

func TestDecodeIntegerMoneyOnly(t *testing.T) {
	// Money must be a JSON integer: fractions, exponents and strings are rejected.
	for _, lit := range []string{`1.5`, `1e3`, `"100"`, `100.0`, `true`, `[1]`} {
		_, err := decode(t, "application/json", `{"amount_minor":`+lit+`}`)
		e := wantAPIError(t, err, http.StatusBadRequest, "validation_failed")
		if len(e.Fields) != 1 || e.Fields[0].Field != "amount_minor" || e.Fields[0].Message != "must be an integer" {
			t.Errorf("%s: fields = %+v", lit, e.Fields)
		}
	}
}

func TestDecodeRejections(t *testing.T) {
	cases := []struct {
		name, contentType, body string
		status                  int
		code                    string
	}{
		{"no content type", "", `{}`, 415, "unsupported_media_type"},
		{"form content type", "application/x-www-form-urlencoded", `a=b`, 415, "unsupported_media_type"},
		{"empty body", "application/json", ``, 400, "malformed_json"},
		{"syntax error", "application/json", `{"name":}`, 400, "malformed_json"},
		{"truncated", "application/json", `{"name":"a"`, 400, "malformed_json"},
		{"array not object", "application/json", `[{"name":"a"}]`, 400, "malformed_json"},
		{"two objects", "application/json", `{"name":"a"}{"name":"b"}`, 400, "malformed_json"},
		{"trailing garbage", "application/json", `{"name":"a"} x`, 400, "malformed_json"},
		{"unknown field", "application/json", `{"name":"a","available_balance":5}`, 400, "validation_failed"},
		{"too large", "application/json", `{"name":"` + strings.Repeat("a", MaxBodyBytes) + `"}`, 413, "request_too_large"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := decode(t, c.contentType, c.body)
			wantAPIError(t, err, c.status, c.code)
		})
	}
}

func TestDecodeUnknownFieldNamesTheField(t *testing.T) {
	_, err := decode(t, "application/json", `{"available_balance":5}`)
	e := wantAPIError(t, err, 400, "validation_failed")
	if e.Fields[0].Field != "available_balance" || e.Fields[0].Message != "unknown field" {
		t.Fatalf("fields = %+v", e.Fields)
	}
}
