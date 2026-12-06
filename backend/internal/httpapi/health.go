package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/health"
)

const (
	serviceName  = "clearset-backend"
	checkTimeout = 2 * time.Second
)

type healthHandler struct {
	logger *slog.Logger
	checks []health.Check
}

type healthResponse struct {
	Status    string `json:"status"`
	Service   string `json:"service"`
	Simulated bool   `json:"simulated"`
}

type checkResult struct {
	Status string `json:"status"` // "ok" or "fail"
	Detail string `json:"detail,omitempty"`
}

type readyResponse struct {
	Status string                 `json:"status"` // "ready" or "not_ready"
	Checks map[string]checkResult `json:"checks"`
}

// health is a liveness probe: the process is up and serving HTTP.
// It deliberately does not touch the database, so a database outage does not
// cause an orchestrator to restart a healthy API process.
func (h *healthHandler) health(w http.ResponseWriter, _ *http.Request) {
	api.WriteJSON(w, http.StatusOK, healthResponse{Status: "ok", Service: serviceName, Simulated: true})
}

// ready is a readiness probe: dependencies are reachable and the schema is at
// the expected migration version. Any failing check returns 503.
func (h *healthHandler) ready(w http.ResponseWriter, r *http.Request) {
	resp := readyResponse{Status: "ready", Checks: make(map[string]checkResult, len(h.checks))}
	status := http.StatusOK

	// Run checks concurrently so the probe takes at most one checkTimeout,
	// not one per check.
	errs := make([]error, len(h.checks))
	var wg sync.WaitGroup
	for i, c := range h.checks {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(r.Context(), checkTimeout)
			defer cancel()
			errs[i] = c.Run(ctx)
		})
	}
	wg.Wait()

	for i, c := range h.checks {
		if err := errs[i]; err != nil {
			// Full error goes to the logs only; clients get a safe message.
			h.logger.Warn("readiness check failed", "check", c.Name, "error", err)
			resp.Checks[c.Name] = checkResult{Status: "fail", Detail: health.PublicMessage(err)}
			resp.Status = "not_ready"
			status = http.StatusServiceUnavailable
			continue
		}
		resp.Checks[c.Name] = checkResult{Status: "ok"}
	}
	api.WriteJSON(w, status, resp)
}
