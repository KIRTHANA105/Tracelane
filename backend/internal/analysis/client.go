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
	return c.post(ctx, path, body, false, c.Timeout)
}

// PostScenario is Post for the scenario endpoints (/v1/simulate, /v1/validate). The difference: a 422 that
// names a reason the scenario cannot be simulated (shock_exceeds_balance, simulation_too_large, ...) is a
// valid answer, and is returned as the same 422 for the API's client. A 422 validation_failed still means
// that this side built a request the service refuses, and stays a 502.
func (c *Client) PostScenario(ctx context.Context, path string, body any) (json.RawMessage, error) {
	return c.post(ctx, path, body, true, c.Timeout)
}

// PostScenarioWithin is PostScenario with its own timeout: /v1/recover runs the optimizer, whose wall-clock
// ceiling (15 s) is above the default timeout. The caller keeps it below the API's request deadline.
func (c *Client) PostScenarioWithin(ctx context.Context, path string, body any, timeout time.Duration) (json.RawMessage, error) {
	return c.post(ctx, path, body, true, timeout)
}

// refusal reads the service's error envelope of a scenario it cannot simulate.
func refusal(out []byte) *api.Error {
	var env struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(out, &env) != nil || env.Error.Code == "" || env.Error.Message == "" ||
		env.Error.Code == "validation_failed" || env.Error.Code == "internal_error" {
		return nil
	}
	return api.NewError(http.StatusUnprocessableEntity, env.Error.Code, env.Error.Message).WithDetails(env.Error.Details)
}

func (c *Client) post(ctx context.Context, path string, body any, scenario bool, timeout time.Duration) (json.RawMessage, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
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
		if res.StatusCode == http.StatusUnprocessableEntity && scenario {
			if e := refusal(out); e != nil {
				return nil, e
			}
		}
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
	// /v1/recover wraps its deterministic result as {"result": {..., "disclaimer"}, "timing"}.
	var head struct {
		Disclaimer string `json:"disclaimer"`
		Result     struct {
			Disclaimer string `json:"disclaimer"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &head); err != nil {
		return nil, c.unusable(path, fmt.Errorf("not a JSON object: %w", err))
	}
	if head.Disclaimer == "" && head.Result.Disclaimer == "" {
		return nil, c.unusable(path, errors.New("response has no disclaimer"))
	}
	return out, nil
}
