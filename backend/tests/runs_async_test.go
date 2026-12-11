package tests

// Review findings H1 (concurrent runs must not starve the API) and H2 (a run
// is asynchronous: POST /run answers 202 at once, the batch status shows
// progress).

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/clearset/backend/internal/batch"
	"github.com/clearset/backend/internal/httpapi"
	"github.com/jackc/pgx/v5/pgxpool"
)

// waitForBatch polls GET /clearing/batches/{id} until the batch is no longer
// RUNNING and returns its final status. Fails the test after 15 s.
func (c *apiClient) waitForBatch(id string) string {
	c.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		r := c.mustStatus(c.do("GET", "/api/v1/clearing/batches/"+id, nil, nil), 200)
		if st := r.str("status"); st != "RUNNING" {
			return st
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("batch %s still RUNNING after 15s", id)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// runBatch starts a run (202) and waits for it to finish; returns the results.
func (c *apiClient) runBatch(id string) response {
	c.t.Helper()
	c.mustStatus(c.do("POST", "/api/v1/settlement/batches/"+id+"/run", nil, nil), 202)
	c.waitForBatch(id)
	return c.mustStatus(c.do("GET", "/api/v1/settlement/batches/"+id+"/results", nil, nil), 200)
}

// calculatedBatch creates and calculates a FIFO batch of n payments between
// two fresh, funded simulated banks.
func (c *apiClient) calculatedBatch(n int) string {
	c.t.Helper()
	payer, _ := simBank(c.t, c.pool, int64(n)*1_000)
	payee, _ := simBank(c.t, c.pool, 0)
	var ids []string
	for range n {
		ids = append(ids, queuedPayment(c.t, c.pool, payer, payee, 1_000))
	}
	id := c.mustStatus(c.createBatch("FIFO", ids), 201).str("id")
	c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+id+"/calculate", nil, nil), 200)
	return id
}

type timedResult struct {
	status  int
	code    string
	err     error
	elapsed time.Duration
}

func timedRequest(client *http.Client, method, url string) timedResult {
	start := time.Now()
	req, _ := http.NewRequest(method, url, nil)
	res, err := client.Do(req)
	out := timedResult{err: err}
	if err == nil {
		var body struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		_ = json.Unmarshal(raw, &body)
		out.status, out.code = res.StatusCode, body.Error.Code
	}
	out.elapsed = time.Since(start)
	return out
}

// H1: six runs at once against a 4-connection pool must all be answered
// quickly (accepted or refused), and an unrelated request must still be
// served while the accepted runs work. On failure the server and pool are
// deliberately not closed: with blocked handlers, Close would hang the suite.
func TestRunsDoNotStarveTheAPI(t *testing.T) {
	c := newAPI(t)
	ids := make([]string, 6)
	for i := range ids {
		ids[i] = c.calculatedBatch(40)
	}

	cfg, err := pgxpool.ParseConfig(testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 4
	small, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newTestRouter(t, small))
	client := &http.Client{Timeout: 3 * time.Second}

	runs := make([]timedResult, len(ids))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, id := range ids {
		wg.Go(func() {
			<-start
			runs[i] = timedRequest(client, "POST", srv.URL+"/api/v1/settlement/batches/"+id+"/run")
		})
	}
	close(start)
	time.Sleep(150 * time.Millisecond)
	other := timedRequest(&http.Client{Timeout: 2 * time.Second}, "GET", srv.URL+"/api/v1/banks?limit=1")
	wg.Wait()

	accepted, failed := 0, false
	for i, r := range runs {
		t.Logf("run %d: status %d %s err=%v after %v", i, r.status, r.code, r.err, r.elapsed.Round(time.Millisecond))
		switch {
		case r.err != nil:
			failed = true
		case r.status == http.StatusAccepted:
			accepted++
		case r.status == http.StatusTooManyRequests && r.code == "run_capacity_reached":
		default:
			failed = true
		}
	}
	t.Logf("unrelated GET /banks: status %d err=%v after %v", other.status, other.err, other.elapsed.Round(time.Millisecond))
	if other.err != nil || other.status != 200 {
		failed = true
	}
	if failed || accepted == 0 {
		t.Fatalf("H1: every run must be answered within 3s with 202 or 429 (at least one 202), and GET /banks within 2s")
	}

	for i, id := range ids {
		if runs[i].status == http.StatusAccepted {
			if st := c.waitForBatch(id); st != "COMPLETED" {
				t.Fatalf("batch %s ended %s", id, st)
			}
		} else if st := c.mustStatus(c.do("GET", "/api/v1/clearing/batches/"+id, nil, nil), 200).str("status"); st != "CALCULATED" {
			t.Fatalf("refused batch %s is %s, want CALCULATED (retry later)", id, st)
		}
	}
	srv.Close()
	small.Close()
	assertLedgerConsistent(t, c.pool)
}

// H2: POST /run answers 202 while the settlement is still waiting for a row
// lock; the batch shows RUNNING, and COMPLETED once the lock is released.
func TestRunIsAsynchronous(t *testing.T) {
	c := newAPI(t)
	ctx := context.Background()
	payer, payerAcc := simBank(t, c.pool, 1_000)
	payee, _ := simBank(t, c.pool, 0)
	pid := queuedPayment(t, c.pool, payer, payee, 1_000)
	id := c.mustStatus(c.createBatch("FIFO", []string{pid}), 201).str("id")
	c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+id+"/calculate", nil, nil), 200)

	// Hold the payer's account row, as a long liquidity transaction would.
	blocker, err := c.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = blocker.Rollback(ctx)
		}
	}
	defer release()
	if _, err := blocker.Exec(ctx, `SELECT 1 FROM accounts WHERE id = $1 FOR UPDATE`, payerAcc); err != nil {
		t.Fatal(err)
	}

	r := timedRequest(&http.Client{Timeout: 1500 * time.Millisecond}, "POST", c.base+"/api/v1/settlement/batches/"+id+"/run")
	t.Logf("POST run: status %d err=%v after %v", r.status, r.err, r.elapsed.Round(time.Millisecond))
	if r.err != nil || r.status != http.StatusAccepted || r.elapsed > time.Second {
		t.Fatalf("H2: POST run must answer 202 within 1s while settlement waits; got status %d err=%v after %v", r.status, r.err, r.elapsed)
	}
	if st := c.mustStatus(c.do("GET", "/api/v1/clearing/batches/"+id, nil, nil), 200).str("status"); st != "RUNNING" {
		t.Fatalf("status during the run = %s, want RUNNING", st)
	}
	release()
	if st := c.waitForBatch(id); st != "COMPLETED" {
		t.Fatalf("final status %s", st)
	}
	if st, _ := paymentStatus(t, c.pool, pid); st != "SETTLED" {
		t.Fatalf("payment %s", st)
	}
	assertLedgerConsistent(t, c.pool)
}

// newTestRouter builds the API on pool with its own batch runner. The runner
// is shut down at cleanup (before the pool closes: cleanups run in reverse),
// so no background run outlives its test.
func newTestRouter(t *testing.T, pool *pgxpool.Pool) http.Handler {
	t.Helper()
	return newTestRouterWith(t, pool, batch.RunnerConfig{}, io.Discard)
}

// newTestRouterWith is newTestRouter with a runner config and a log writer.
func newTestRouterWith(t *testing.T, pool *pgxpool.Pool, cfg batch.RunnerConfig, logOut io.Writer) http.Handler {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(logOut, nil))
	runner := batch.NewRunner(pool, logger, cfg)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := runner.Shutdown(ctx); err != nil {
			t.Errorf("runner shutdown: %v", err)
		}
	})
	return httpapi.NewRouter(logger, nil, pool, httpapi.Options{Runner: runner})
}

// H1: a request that cannot get a pool connection before its deadline gets a
// retryable 503 service_busy instead of hanging.
//
// The deadline is 2 s, not shorter, on purpose: this machine (Windows host +
// Docker VM) has occasional scheduler pauses of 250-450 ms (measured: a 10 ms
// timer fired 433 ms late). With a 300 ms deadline, a pause during the request
// after the release made its query miss the deadline (2 failures in 50 runs).
func TestPoolWaitTimesOutWith503(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(one.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(httpapi.NewRouter(logger, nil, one, httpapi.Options{RequestTimeout: 2 * time.Second}))
	t.Cleanup(srv.Close)

	held, err := one.Acquire(context.Background()) // the only connection
	if err != nil {
		t.Fatal(err)
	}
	r := timedRequest(&http.Client{Timeout: 5 * time.Second}, "GET", srv.URL+"/api/v1/banks")
	held.Release()
	t.Logf("GET /banks with the pool exhausted: status %d %s after %v", r.status, r.code, r.elapsed.Round(time.Millisecond))
	if r.err != nil || r.status != http.StatusServiceUnavailable || r.code != "service_busy" {
		t.Fatalf("want 503 service_busy, got %d %s err=%v", r.status, r.code, r.err)
	}
	// Once the connection is free again, the very next request succeeds.
	r2 := timedRequest(&http.Client{Timeout: 3 * time.Second}, "GET", srv.URL+"/api/v1/banks?limit=1")
	t.Logf("first request after release: %d %s after %v", r2.status, r2.code, r2.elapsed.Round(time.Millisecond))
	if r2.err != nil || r2.status != 200 {
		t.Fatalf("first request after release: %d %s err=%v", r2.status, r2.code, r2.err)
	}
}

// Graceful shutdown during a run: the attempt in progress finishes, the run
// stops before the next attempt, the batch ends FAILED with RUN_INTERRUPTED,
// and new runs are refused with 503 shutting_down.
func TestRunnerShutdownInterruptsRun(t *testing.T) {
	c := newAPI(t)
	ctx := context.Background()
	payer, payerAcc := simBank(t, c.pool, 2_000)
	payee, _ := simBank(t, c.pool, 0)
	p1 := queuedPayment(t, c.pool, payer, payee, 1_000)
	p2 := queuedPayment(t, c.pool, payer, payee, 1_000)
	id := c.mustStatus(c.createBatch("FIFO", []string{p1, p2}), 201).str("id")
	c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+id+"/calculate", nil, nil), 200)
	other := c.calculatedBatch(1)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	runner := batch.NewRunner(c.pool, logger, batch.RunnerConfig{})
	srv := httptest.NewServer(httpapi.NewRouter(logger, nil, c.pool, httpapi.Options{Runner: runner}))
	t.Cleanup(srv.Close)

	blocker, err := c.pool.Begin(ctx) // the first attempt waits on this row lock
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if _, err := blocker.Exec(ctx, `SELECT 1 FROM accounts WHERE id = $1 FOR UPDATE`, payerAcc); err != nil {
		t.Fatal(err)
	}
	if r := timedRequest(http.DefaultClient, "POST", srv.URL+"/api/v1/settlement/batches/"+id+"/run"); r.status != 202 {
		t.Fatalf("run: %d %s", r.status, r.code)
	}
	done := make(chan error, 1)
	go func() {
		sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		done <- runner.Shutdown(sctx)
	}()
	time.Sleep(200 * time.Millisecond)
	if r := timedRequest(http.DefaultClient, "POST", srv.URL+"/api/v1/settlement/batches/"+other+"/run"); r.status != 503 || r.code != "shutting_down" {
		t.Fatalf("run during shutdown: %d %s", r.status, r.code)
	}
	_ = blocker.Rollback(ctx) // the attempt in progress now completes
	if err := <-done; err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	b := c.mustStatus(c.do("GET", "/api/v1/clearing/batches/"+id, nil, nil), 200)
	t.Logf("after shutdown: %s, failure_reason %q", b.str("status"), b.str("failure_reason"))
	if b.str("status") != "FAILED" || !strings.HasPrefix(b.str("failure_reason"), "RUN_INTERRUPTED: server shut down during pass 1") {
		t.Fatalf("batch after shutdown: %s", b.Raw)
	}
	if st, _ := paymentStatus(t, c.pool, p1); st != "SETTLED" {
		t.Fatalf("p1 (attempt in progress at shutdown) = %s, want SETTLED", st)
	}
	if st, _ := paymentStatus(t, c.pool, p2); st != "QUEUED" {
		t.Fatalf("p2 (not attempted) = %s, want QUEUED", st)
	}
	if st := c.mustStatus(c.do("GET", "/api/v1/clearing/batches/"+other, nil, nil), 200).str("status"); st != "CALCULATED" {
		t.Fatalf("refused batch %s", st)
	}
	assertLedgerConsistent(t, c.pool)
}
