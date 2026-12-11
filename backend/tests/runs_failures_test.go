package tests

// Review findings M1 (a lock timeout on one payment is a not-settled attempt,
// not a failed batch; other errors are sanitized) and M2 (the failure path,
// end to end).

import (
	"bytes"
	"context"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/clearset/backend/internal/batch"
	"github.com/jackc/pgx/v5/pgxpool"
)

// lockedBuffer is an io.Writer safe for the runner's goroutine and the test.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newAPIWith is newAPI with a runner config; it returns the captured server log.
func newAPIWith(t *testing.T, cfg batch.RunnerConfig) (*apiClient, *lockedBuffer) {
	t.Helper()
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	srv := httptest.NewServer(newTestRouterWith(t, pool, cfg, logs))
	t.Cleanup(srv.Close)
	return &apiClient{t: t, base: srv.URL, pool: pool}, logs
}

// calculatedBatchOf creates and calculates a FIFO batch of the given payments.
func (c *apiClient) calculatedBatchOf(ids ...string) string {
	c.t.Helper()
	id := c.mustStatus(c.createBatch("FIFO", ids), 201).str("id")
	c.mustStatus(c.do("POST", "/api/v1/clearing/batches/"+id+"/calculate", nil, nil), 200)
	return id
}

type attemptRec struct {
	no             int
	result, reason string
}

func attemptsOf(t *testing.T, pool *pgxpool.Pool, paymentID string) []attemptRec {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT attempt_no, result, COALESCE(reason, '')
		FROM settlement_attempts WHERE payment_id = $1 ORDER BY attempt_no`, paymentID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []attemptRec
	for rows.Next() {
		var a attemptRec
		if err := rows.Scan(&a.no, &a.result, &a.reason); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// runLockFree reports whether nobody holds the batch's run lock (it takes and
// releases the lock on a connection of its own).
func runLockFree(t *testing.T, pool *pgxpool.Pool, batchID string) bool {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+batch.RunLockSQL+`)`, batchID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got {
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock(`+batch.RunLockSQL+`)`, batchID); err != nil {
			t.Fatal(err)
		}
	}
	return got
}

// M1: another transaction holds P1's payment lock for the whole run. P1's
// attempts give up after the lock timeout and are recorded as not settled
// (QUEUED, LOCK_TIMEOUT); P1's status does not change; P2 settles; the batch
// COMPLETES. Once the lock is gone, a later batch settles P1.
func TestLockTimeoutIsANotSettledAttempt(t *testing.T) {
	c, logs := newAPIWith(t, batch.RunnerConfig{LockTimeout: 300 * time.Millisecond})
	ctx := context.Background()
	payer, _ := simBank(t, c.pool, 2_000)
	payee, _ := simBank(t, c.pool, 0)
	p1 := queuedPayment(t, c.pool, payer, payee, 1_000)
	p2 := queuedPayment(t, c.pool, payer, payee, 1_000)
	b1 := c.calculatedBatchOf(p1, p2)

	// Hold P1's row lock the way a concurrent settler would.
	holder, err := c.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `SELECT 1 FROM payments WHERE id = $1 FOR NO KEY UPDATE`, p1); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	c.mustStatus(c.do("POST", "/api/v1/settlement/batches/"+b1+"/run", nil, nil), 202)
	st := c.waitForBatch(b1)
	t.Logf("batch with P1 locked: %s after %v", st, time.Since(start).Round(time.Millisecond))
	if st != "COMPLETED" {
		d := c.do("GET", "/api/v1/clearing/batches/"+b1, nil, nil)
		t.Fatalf("batch %s, failure_reason %q", st, d.str("failure_reason"))
	}
	if s, _ := paymentStatus(t, c.pool, p2); s != "SETTLED" {
		t.Fatalf("P2 %s, want SETTLED", s)
	}
	s1, r1 := paymentStatus(t, c.pool, p1)
	if s1 != "QUEUED" || r1 != "" {
		t.Fatalf("P1 status %s reason %q, want QUEUED with no reason (unchanged)", s1, r1)
	}
	atts := attemptsOf(t, c.pool, p1)
	t.Logf("P1 attempts: %+v", atts)
	if len(atts) == 0 {
		t.Fatal("no attempt recorded for P1")
	}
	for i, a := range atts {
		if a.no != i+1 || a.result != "QUEUED" || a.reason != "LOCK_TIMEOUT: payment or account busy" {
			t.Errorf("P1 attempt %d = %+v", i+1, a)
		}
	}
	if !strings.Contains(logs.String(), "gave up waiting for a lock") {
		t.Error("lock timeout not logged")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// The lock is gone: a new batch settles P1.
	b2 := c.calculatedBatchOf(p1)
	c.mustStatus(c.do("POST", "/api/v1/settlement/batches/"+b2+"/run", nil, nil), 202)
	if st := c.waitForBatch(b2); st != "COMPLETED" {
		t.Fatalf("second batch %s", st)
	}
	if s, _ := paymentStatus(t, c.pool, p1); s != "SETTLED" {
		t.Fatalf("P1 %s after the lock was released", s)
	}
	last := attemptsOf(t, c.pool, p1)
	if a := last[len(last)-1]; a.result != "SETTLED" || a.no != len(atts)+1 {
		t.Fatalf("final P1 attempt %+v", a)
	}
	assertLedgerConsistent(t, c.pool)
}

var internalReason = regexp.MustCompile(`^INTERNAL_ERROR: pass 1, payment ([0-9a-f-]{36}): unexpected error \(ref ([0-9a-f]{12})\); see server logs$`)

// M1 + M2: a real internal error mid-run. The second payment's payee bank has
// no INR account (inserted by SQL; the API would refuse it), so its attempt
// fails with an error that is not a lock timeout. The batch ends FAILED with a
// sanitized reason and a ref; the raw text appears only in the server log,
// under the same ref. The first payment stays settled, the run lock is
// released and the ledger invariants hold.
func TestRunFailureIsSanitized(t *testing.T) {
	c, logs := newAPIWith(t, batch.RunnerConfig{})
	ctx := context.Background()
	payer, _ := simBank(t, c.pool, 2_000)
	payee, _ := simBank(t, c.pool, 0)
	var noAccount string
	if err := c.pool.QueryRow(ctx, `INSERT INTO banks (bank_code, name) VALUES ($1, 'Simulated Bank Without Account') RETURNING id`,
		uniqueBankCode()).Scan(&noAccount); err != nil {
		t.Fatal(err)
	}
	ok := queuedPayment(t, c.pool, payer, payee, 1_000)
	bad := queuedPayment(t, c.pool, payer, noAccount, 1_000)
	b := c.calculatedBatchOf(ok, bad)

	c.mustStatus(c.do("POST", "/api/v1/settlement/batches/"+b+"/run", nil, nil), 202)
	if st := c.waitForBatch(b); st != "FAILED" {
		t.Fatalf("batch %s, want FAILED", st)
	}
	d := c.mustStatus(c.do("GET", "/api/v1/clearing/batches/"+b, nil, nil), 200)
	reason := d.str("failure_reason")
	t.Logf("failure_reason: %s", reason)
	m := internalReason.FindStringSubmatch(reason)
	if m == nil || m[1] != bad {
		t.Fatalf("failure_reason %q does not match the sanitized form for payment %s", reason, bad)
	}
	for _, leak := range []string{"has no INR account", "SQLSTATE"} {
		if strings.Contains(string(d.Raw), leak) {
			t.Errorf("API response leaks %q", leak)
		}
	}
	// The bank id itself is public (the batch's payments list it); it must
	// just not appear in the reason, which names only the payment.
	if strings.Contains(reason, noAccount) {
		t.Errorf("failure_reason names the bank: %q", reason)
	}
	ref := m[2]
	var logLine string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, "ref="+ref) {
			logLine = l
		}
	}
	t.Logf("server log: %s", logLine)
	if !strings.Contains(logLine, "has no INR account") {
		t.Errorf("raw error not logged under ref %s", ref)
	}

	if s, _ := paymentStatus(t, c.pool, ok); s != "SETTLED" {
		t.Errorf("first payment %s, want SETTLED (settled before the failure)", s)
	}
	if s, _ := paymentStatus(t, c.pool, bad); s != "QUEUED" {
		t.Errorf("failing payment %s, want QUEUED (its transaction rolled back)", s)
	}
	if n := len(attemptsOf(t, c.pool, bad)); n != 0 {
		t.Errorf("failing payment has %d attempts, want 0 (rolled back)", n)
	}
	if !runLockFree(t, c.pool, b) {
		t.Error("run lock still held after the run ended")
	}
	assertLedgerConsistent(t, c.pool)
}
