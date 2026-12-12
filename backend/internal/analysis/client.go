package analysis

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/clearset/backend/internal/api"
)

const (
	DefaultURL          = "http://analysis:8000"
	DefaultTimeout      = 10 * time.Second
	DefaultMaxResponse  = 16 << 20 // 16 MB
	retryAfterSeconds   = 5
	maxLoggedErrorBytes = 2_000
)

// Client calls the analysis service over plain HTTP.
type Client struct {
	// BaseURL without a trailing slash (ANALYSIS_URL).
	BaseURL string
	// Timeout bounds one call, response body included. It stays below the
	// API's 25 s request deadline, which also applies.
	Timeout time.Duration
	// MaxResponse is the largest response body accepted, in bytes.
	MaxResponse int64

	http   *http.Client
	logger *slog.Logger
}

// NewClient returns a client with the default limits.
func NewClient(baseURL string, logger *slog.Logger) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"), Timeout: DefaultTimeout, MaxResponse: DefaultMaxResponse, logger: logger,
		http: &http.Client{
			// Own transport, no proxy: this is an internal service.
			Transport: &http.Transport{MaxIdleConnsPerHost: 4, IdleConnTimeout: 60 * time.Second},
			// A redirect is not a valid answer from this service.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// unavailable: the service did not answer (refused, timed out) or answered
// 5xx. Retrying later can help, and is safe: analysis only reads.
func (c *Client) unavailable(path string, cause error) error {
	c.logger.Error("analysis service unavailable", "path", path, "error", cause)
	e := api.NewError(http.StatusServiceUnavailable, "analysis_unavailable",
		"the analysis service is not available; retry later. Payments and settlement are not affected")
	e.RetryAfter = retryAfterSeconds
	return e
}

// unusable: the service answered, but with a 4xx (we built a request it
// refuses) or something that is not an analysis. Retrying will not help. The
// cause is only logged, under ref.
func (c *Client) unusable(path string, cause error) error {
	ref := api.NewRef()
	c.logger.Error("analysis service gave an unusable answer", "path", path, "ref", ref, "error", cause)
	return api.NewError(http.StatusBadGateway, "analysis_error",
		fmt.Sprintf("the analysis service gave an unusable answer (ref %s); see server logs", ref)).
		WithDetails(map[string]any{"ref": ref})
}

// Post sends body as JSON and returns the service's JSON object unchanged.
// Failures are client-safe *api.Error values: 503 analysis_unavailable or 502
// analysis_error.
func (c *Client) Post(ctx context.Context, path string, body any) (json.RawMessage, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, c.unavailable(path, err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(io.LimitReader(res.Body, c.MaxResponse+1))
	if err != nil {
		return nil, c.unavailable(path, fmt.Errorf("read response: %w", err))
	}
	if res.StatusCode != http.StatusOK {
		cause := fmt.Errorf("status %d: %s", res.StatusCode, strings.ToValidUTF8(string(out[:min(len(out), maxLoggedErrorBytes)]), "?"))
		if res.StatusCode >= 500 {
			return nil, c.unavailable(path, cause)
		}
		return nil, c.unusable(path, cause)
	}
	if int64(len(out)) > c.MaxResponse {
		return nil, c.unusable(path, fmt.Errorf("response larger than %d bytes", c.MaxResponse))
	}
	// The service owns the response schema. We check only that this is a JSON
	// object carrying the disclaimer: graph findings must never reach a client
	// without saying they are potential exposure.
	var head struct {
		Disclaimer string `json:"disclaimer"`
	}
	if err := json.Unmarshal(out, &head); err != nil {
		return nil, c.unusable(path, fmt.Errorf("not a JSON object: %w", err))
	}
	if head.Disclaimer == "" {
		return nil, c.unusable(path, errors.New("response has no disclaimer"))
	}
	return out, nil
}
