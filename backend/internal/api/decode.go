package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"reflect"
	"strings"
)

// MaxBodyBytes caps every JSON request body.
const MaxBodyBytes = 64 << 10

// DecodeJSON strictly decodes a single JSON object from the request body into
// dst. It rejects: a non-JSON Content-Type (415), bodies over MaxBodyBytes
// (413), malformed JSON, unknown fields, wrong types (including fractional or
// exponent numbers for integer fields), empty bodies and trailing data (400).
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return NewError(http.StatusUnsupportedMediaType, "unsupported_media_type",
			"Content-Type must be application/json")
	}

	r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		return decodeError(err)
	}
	// Anything after the first value (a second object, stray characters) is invalid.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return decodeError(err)
		}
		return NewError(http.StatusBadRequest, "malformed_json", "request body must contain a single JSON object")
	}
	return nil
}

func decodeError(err error) error {
	var (
		syntaxErr *json.SyntaxError
		typeErr   *json.UnmarshalTypeError
		maxErr    *http.MaxBytesError
	)
	switch {
	case errors.As(err, &maxErr):
		return NewError(http.StatusRequestEntityTooLarge, "request_too_large",
			fmt.Sprintf("request body must not exceed %d bytes", MaxBodyBytes))
	case errors.Is(err, io.EOF):
		return NewError(http.StatusBadRequest, "malformed_json", "request body is empty")
	case errors.As(err, &syntaxErr):
		return NewError(http.StatusBadRequest, "malformed_json",
			fmt.Sprintf("malformed JSON at byte offset %d", syntaxErr.Offset))
	case errors.Is(err, io.ErrUnexpectedEOF):
		return NewError(http.StatusBadRequest, "malformed_json", "malformed JSON: unexpected end of body")
	case errors.As(err, &typeErr):
		if typeErr.Field == "" {
			return NewError(http.StatusBadRequest, "malformed_json", "request body must be a JSON object")
		}
		return Validation([]FieldError{{Field: typeErr.Field, Message: "must be " + describeType(typeErr.Type)}})
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		name := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
		return Validation([]FieldError{{Field: name, Message: "unknown field"}})
	default:
		return NewError(http.StatusBadRequest, "malformed_json", "request body is not valid JSON")
	}
}

func describeType(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "an integer"
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "a boolean"
	case reflect.Slice, reflect.Array:
		return "an array"
	case reflect.Struct, reflect.Map:
		return "an object"
	default:
		return "a " + t.Kind().String()
	}
}
