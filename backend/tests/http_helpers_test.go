package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/clearset/backend/internal/httpapi"
	"github.com/jackc/pgx/v5/pgxpool"
)

// apiClient talks to a real router backed by the test database.
type apiClient struct {
	t    *testing.T
	base string
	pool *pgxpool.Pool
}

func newAPI(t *testing.T) *apiClient {
	t.Helper()
	pool := migratedPool(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(httpapi.NewRouter(logger, nil, pool))
	t.Cleanup(srv.Close)
	return &apiClient{t: t, base: srv.URL, pool: pool}
}

type response struct {
	Status int
	Header http.Header
	Raw    []byte
	Body   map[string]any
}

// errCode returns error.code, or "" if the body is not an error.
func (r response) errCode() string {
	if e, ok := r.Body["error"].(map[string]any); ok {
		s, _ := e["code"].(string)
		return s
	}
	return ""
}

func (r response) str(key string) string {
	s, _ := r.Body[key].(string)
	return s
}

// fieldErrors returns the field names in a validation error.
func (r response) fieldErrors() []string {
	var out []string
	if e, ok := r.Body["error"].(map[string]any); ok {
		if fs, ok := e["fields"].([]any); ok {
			for _, f := range fs {
				out = append(out, f.(map[string]any)["field"].(string))
			}
		}
	}
	return out
}

func (r response) data() []map[string]any {
	var out []map[string]any
	for _, d := range r.Body["data"].([]any) {
		out = append(out, d.(map[string]any))
	}
	return out
}

func (r response) nextCursor() string {
	s, _ := r.Body["page"].(map[string]any)["next_cursor"].(string)
	return s
}

// do sends a request. body may be nil, a string (sent raw) or any value (sent as JSON).
func (c *apiClient) do(method, path string, body any, headers map[string]string) response {
	c.t.Helper()
	r, err := c.send(method, path, body, headers)
	if err != nil {
		c.t.Fatal(err)
	}
	return r
}

// send is like do but returns errors instead of failing the test, so it is
// safe to call from goroutines (t.Fatal must only run on the test goroutine).
func (c *apiClient) send(method, path string, body any, headers map[string]string) (response, error) {
	var rdr io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rdr = strings.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			return response{}, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, rdr)
	if err != nil {
		return response{}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return response{}, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := response{Status: res.StatusCode, Header: res.Header, Raw: raw}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out.Body); err != nil {
			return out, fmt.Errorf("%s %s: response is not a JSON object: %s", method, path, raw)
		}
	}
	return out, nil
}

func (c *apiClient) mustStatus(r response, want int) response {
	c.t.Helper()
	if r.Status != want {
		c.t.Fatalf("status = %d, want %d; body: %s", r.Status, want, r.Raw)
	}
	return r
}

var codeSeq atomic.Int64

// uniqueBankCode returns a valid bank code unique across test runs.
func uniqueBankCode() string {
	n := codeSeq.Add(1)
	ts := strings.ToUpper(strconv.FormatInt(time.Now().UnixNano(), 36))
	return "T" + ts[len(ts)-7:] + fmt.Sprintf("%03d", n%1000)
}

// createBank creates an ACTIVE (or given status) bank with an INR account; returns bank id.
func (c *apiClient) createBank(status string, withAccount bool) string {
	c.t.Helper()
	body := map[string]any{"bank_code": uniqueBankCode(), "name": "Simulated Test Bank"}
	if status != "" {
		body["status"] = status
	}
	b := c.mustStatus(c.do("POST", "/api/v1/banks", body, nil), 201)
	id := b.str("id")
	if withAccount {
		c.mustStatus(c.do("POST", "/api/v1/accounts", map[string]any{"bank_id": id, "currency": "INR"}, nil), 201)
	}
	return id
}

func (c *apiClient) count(sql string, args ...any) int {
	c.t.Helper()
	var n int
	if err := c.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}
