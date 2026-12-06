package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Query parses and validates query-string parameters, collecting every
// problem into one 400 response.
type Query struct {
	vals url.Values
	v    Validator
}

func NewQuery(r *http.Request) *Query {
	return &Query{vals: r.URL.Query()}
}

// AllowOnly rejects parameters not in names, so a typo such as ?stauts=
// is an error instead of being silently ignored. limit and cursor are always allowed.
func (q *Query) AllowOnly(names ...string) {
	names = append(names, "limit", "cursor")
	var unknown []string
	for k := range q.vals {
		if !slices.Contains(names, k) {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	for _, k := range unknown {
		q.v.Add(k, "unknown query parameter")
	}
}

func (q *Query) single(name string) (string, bool) {
	vs, ok := q.vals[name]
	if !ok {
		return "", false
	}
	if len(vs) > 1 {
		q.v.Add(name, "must be given at most once")
		return "", false
	}
	return strings.TrimSpace(vs[0]), true
}

// String returns a trimmed optional value, or nil if absent or empty.
func (q *Query) String(name string, maxLen int) *string {
	s, ok := q.single(name)
	if !ok || s == "" {
		return nil
	}
	if len(s) > maxLen {
		q.v.Add(name, fmt.Sprintf("must be at most %d characters", maxLen))
		return nil
	}
	return &s
}

// UUID returns an optional UUID value.
func (q *Query) UUID(name string) *string {
	s := q.String(name, 36)
	if s == nil {
		return nil
	}
	if !IsUUID(*s) {
		q.v.Add(name, "must be a UUID")
		return nil
	}
	return s
}

// Int returns an optional integer in [min, max]. Fractions and exponents are rejected.
func (q *Query) Int(name string, min, max int64) *int64 {
	s, ok := q.single(name)
	if !ok || s == "" {
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		q.v.Add(name, "must be an integer")
		return nil
	}
	if n < min || n > max {
		q.v.Add(name, fmt.Sprintf("must be between %d and %d", min, max))
		return nil
	}
	return &n
}

// Time returns an optional RFC 3339 timestamp.
func (q *Query) Time(name string) *time.Time {
	s, ok := q.single(name)
	if !ok || s == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		q.v.Add(name, "must be an RFC 3339 timestamp, e.g. 2026-12-06T10:00:00Z")
		return nil
	}
	return &t
}

// Enums returns the values of a repeatable parameter (?status=A&status=B),
// each of which must be in allowed. Values are upper-cased.
func (q *Query) Enums(name string, allowed []string) []string {
	var out []string
	for _, raw := range q.vals[name] {
		s := strings.ToUpper(strings.TrimSpace(raw))
		if !slices.Contains(allowed, s) {
			q.v.Add(name, fmt.Sprintf("%q is not one of %s", raw, strings.Join(allowed, ", ")))
			continue
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// Enum returns one optional value from allowed (upper-cased).
func (q *Query) Enum(name string, allowed []string) *string {
	s, ok := q.single(name)
	if !ok || s == "" {
		return nil
	}
	s = strings.ToUpper(s)
	if !slices.Contains(allowed, s) {
		q.v.Add(name, "must be one of "+strings.Join(allowed, ", "))
		return nil
	}
	return &s
}

// Page parses ?limit= (1..MaxLimit, default DefaultLimit) and ?cursor=.
func (q *Query) Page() PageRequest {
	p := PageRequest{Limit: DefaultLimit}
	if n := q.Int("limit", 1, MaxLimit); n != nil {
		p.Limit = int(*n)
	}
	if s, ok := q.single("cursor"); ok && s != "" {
		c, err := DecodeCursor(s)
		if err != nil {
			q.v.Add("cursor", err.Error())
		} else {
			p.After = &c
		}
	}
	return p
}

// Check records a cross-parameter rule violation.
func (q *Query) Check(ok bool, field, message string) { q.v.Check(ok, field, message) }

// Err returns the collected 400 error, or nil.
func (q *Query) Err() error { return q.v.Err() }
