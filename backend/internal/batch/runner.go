package batch

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/audit"
	"github.com/clearset/backend/internal/settlement"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RunnerConfig tunes background batch runs. Zero values take the defaults.
type RunnerConfig struct {
	// MaxConcurrent is how many batches may run at once (default 2). Each run
	// uses at most two pool connections: its run lock and one attempt.
	MaxConcurrent int
	// AttemptTimeout bounds one settlement attempt, including the wait for a
	// pool connection (default 30 s), so a run can never hang forever.
	AttemptTimeout time.Duration
	// LockTimeout bounds each attempt's wait for a row lock
	// (default settlement.DefaultLockTimeout, 5 s).
	LockTimeout time.Duration
}

const (
	DefaultMaxConcurrentRuns = 2
	defaultAttemptTimeout    = 30 * time.Second
	finalizeTimeout          = 10 * time.Second
	retryAfterSeconds        = 5
)

// Runner starts batch runs in the background (review findings H1, H2).
//
//   - Start does the checks that can fail synchronously (404, 409, 429), takes
//     the batch's run lock on a dedicated connection, flips CALCULATED ->
//     RUNNING, and returns. The passes then run in a goroutine that owns the
//     lock connection and releases it after writing COMPLETED or FAILED, so a
//     batch is never RUNNING without a live lock holder (mark-failed relies on
//     this).
//   - At most MaxConcurrent runs at once; beyond that Start returns 429, so
//     runs can never take every pool connection.
//   - Shutdown refuses new runs (503) and stops the running ones between
//     attempts; each is closed as FAILED with RUN_INTERRUPTED.
type Runner struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
	cfg    RunnerConfig
	slots  chan struct{}

	base   context.Context // cancelled at shutdown
	cancel context.CancelFunc

	mu      sync.Mutex
	closing bool
	wg      sync.WaitGroup
}

func NewRunner(pool *pgxpool.Pool, logger *slog.Logger, cfg RunnerConfig) *Runner {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = DefaultMaxConcurrentRuns
	}
	if cfg.AttemptTimeout <= 0 {
		cfg.AttemptTimeout = defaultAttemptTimeout
	}
	base, cancel := context.WithCancel(context.Background())
	return &Runner{pool: pool, logger: logger, cfg: cfg, slots: make(chan struct{}, cfg.MaxConcurrent),
		base: base, cancel: cancel}
}

func runCapacityReached(max int) error {
	e := api.NewError(http.StatusTooManyRequests, "run_capacity_reached",
		fmt.Sprintf("%d batch runs are already in progress; retry later", max)).
		WithDetails(map[string]any{"max_concurrent_runs": max})
	e.RetryAfter = retryAfterSeconds
	return e
}

func shuttingDown() error {
	return api.NewError(http.StatusServiceUnavailable, "shutting_down", "the server is shutting down; retry later")
}

// Start begins a run of a CALCULATED batch and returns the batch as RUNNING.
// ctx is the request's context: it bounds only the synchronous part.
func (r *Runner) Start(ctx context.Context, id, actor string) (Detail, error) {
	r.mu.Lock()
	if r.closing {
		r.mu.Unlock()
		return Detail{}, shuttingDown()
	}
	select {
	case r.slots <- struct{}{}:
	default:
		r.mu.Unlock()
		return Detail{}, runCapacityReached(r.cfg.MaxConcurrent)
	}
	r.wg.Add(1) // under mu, so Shutdown's Wait never races an Add
	r.mu.Unlock()

	handedOver := false
	defer func() {
		if !handedOver {
			<-r.slots
			r.wg.Done()
		}
	}()

	// Run lock first, so a batch is never RUNNING without a live holder.
	lockConn, err := r.pool.Acquire(ctx)
	if err != nil {
		return Detail{}, err
	}
	locked := false
	defer func() {
		if !handedOver {
			if locked {
				r.unlock(lockConn, id)
			}
			lockConn.Release()
		}
	}()
	if err := lockConn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+RunLockSQL+`)`, id).Scan(&locked); err != nil {
		return Detail{}, err
	}
	if !locked {
		return Detail{}, runInProgress()
	}

	var d Detail
	var schedJSON []byte
	err = pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE settlement_batches SET status = 'RUNNING', started_at = now()
			WHERE id = $1 AND status = 'CALCULATED' RETURNING schedule`, id).Scan(&schedJSON)
		if errors.Is(err, pgx.ErrNoRows) {
			var status string
			if err := tx.QueryRow(ctx, `SELECT status FROM settlement_batches WHERE id = $1`, id).Scan(&status); errors.Is(err, pgx.ErrNoRows) {
				return notFound()
			} else if err != nil {
				return err
			}
			return statusConflict("run", status, StatusCalculated)
		}
		if err != nil {
			return err
		}
		if err := audit.Record(ctx, tx, audit.Event{Actor: actor, Action: "BATCH_RUN_STARTED", EntityType: "settlement_batch",
			EntityID: id, Before: map[string]any{"status": StatusCalculated}, After: map[string]any{"status": StatusRunning}}); err != nil {
			return err
		}
		d, err = Get(ctx, tx, id)
		return err
	})
	if err != nil {
		return Detail{}, err
	}
	var schedule []string
	if err := json.Unmarshal(schedJSON, &schedule); err != nil {
		// The batch is RUNNING: finish it as FAILED rather than leave it stuck.
		handedOver = true
		go r.finish(lockConn, id, actor, nil, fmt.Errorf("decode schedule: %w", err))
		return d, nil
	}

	handedOver = true
	go r.finish(lockConn, id, actor, schedule, nil)
	return d, nil
}

// finish runs the passes (unless startErr is set), writes the final status,
// then releases the run lock, the connection and the slot.
func (r *Runner) finish(lockConn *pgxpool.Conn, id, actor string, schedule []string, startErr error) {
	defer r.wg.Done()
	defer func() { <-r.slots }()
	defer lockConn.Release()
	defer r.unlock(lockConn, id)

	runErr := startErr
	if runErr == nil {
		runErr = r.runPasses(id, schedule)
	}
	final, reason := StatusCompleted, (*string)(nil)
	if runErr != nil {
		final = StatusFailed
		var s string
		var intr errInterrupted
		var internal errInternal
		switch {
		case errors.As(runErr, &intr):
			s = intr.Error()
			r.logger.Warn("settlement batch interrupted", "batch_id", id, "pass", intr.pass)
		case errors.As(runErr, &internal):
			// The API shows only the sanitized text; the raw error is logged
			// under the same ref so an operator can find it (M1).
			s = internal.Error()
			r.logger.Error("settlement batch failed", "batch_id", id, "ref", internal.ref, "error", internal.cause)
		default:
			ref := newRef()
			s = fmt.Sprintf("INTERNAL_ERROR: unexpected error (ref %s); see server logs", ref)
			r.logger.Error("settlement batch failed", "batch_id", id, "ref", ref, "error", runErr)
		}
		s = truncateRunes(s, maxFailureReason)
		reason = &s
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.base), finalizeTimeout)
	defer cancel()
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE settlement_batches SET status = $2, completed_at = now(), failure_reason = $3
			WHERE id = $1 AND status = 'RUNNING'`, id, final, reason); err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{Actor: actor, Action: "BATCH_RUN_FINISHED", EntityType: "settlement_batch",
			EntityID: id, Before: map[string]any{"status": StatusRunning}, After: map[string]any{"status": final, "failure_reason": reason}})
	})
	if err != nil {
		// The batch stays RUNNING; once the lock is released below,
		// mark-failed can close it.
		r.logger.Error("settlement batch: could not record the final status", "batch_id", id, "status", final, "error", err)
	}
}

func (r *Runner) unlock(conn *pgxpool.Conn, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), finalizeTimeout)
	defer cancel()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock(`+RunLockSQL+`)`, id); err != nil {
		r.logger.Error("release batch run lock", "batch_id", id, "error", err)
		conn.Conn().Close(ctx) // closing the session releases the lock
	}
}

// errInterrupted: the server began shutting down; the run stopped between attempts.
type errInterrupted struct{ pass int }

func (e errInterrupted) Error() string {
	return fmt.Sprintf("RUN_INTERRUPTED: server shut down during pass %d; settled payments stay settled", e.pass)
}

// errInternal: an attempt failed for a reason other than a busy lock. Error()
// is the sanitized text stored as the batch's failure_reason and returned by
// the API; cause (the raw error, which may name tables, constraints or SQL) is
// only logged, under ref.
type errInternal struct {
	pass      int
	paymentID string
	ref       string
	cause     error
}

func (e errInternal) Error() string {
	return fmt.Sprintf("INTERNAL_ERROR: pass %d, payment %s: unexpected error (ref %s); see server logs", e.pass, e.paymentID, e.ref)
}

func (e errInternal) Unwrap() error { return e.cause }

// newRef returns a short random id that ties a sanitized API message to its log line.
func newRef() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "unavailable"
	}
	return hex.EncodeToString(b)
}

// maxFailureReason caps settlement_batches.failure_reason, in characters.
const maxFailureReason = 1000

// truncateRunes cuts s to at most n characters without splitting a UTF-8
// sequence (review finding M2: s[:1000] could cut a multi-byte character and
// PostgreSQL rejects invalid UTF-8). Invalid bytes already in s become U+FFFD.
func truncateRunes(s string, n int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if n <= 0 {
		return ""
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// runPasses attempts the remaining payments in schedule order, pass after
// pass, until a pass settles nothing or nothing remains. A payment leaves the
// run when it settles or is SKIPPED (no longer eligible); one that cannot
// settle yet (QUEUED) is retried in the next pass. At most len(schedule)+1
// passes: every pass except the last settles at least one payment.
//
// Shutdown is checked between attempts only: an attempt in progress is one
// DB transaction and finishes (or rolls back) as a whole.
func (r *Runner) runPasses(batchID string, remaining []string) error {
	for pass := 1; len(remaining) > 0; pass++ {
		settled := 0
		var next []string
		for _, pid := range remaining {
			if r.base.Err() != nil {
				return errInterrupted{pass: pass}
			}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.base), r.cfg.AttemptTimeout)
			req := settlement.Request{BatchID: batchID, PaymentID: pid, PassNo: pass, LockTimeout: r.cfg.LockTimeout}
			a, err := settlement.SettleOne(ctx, r.pool, req)
			if reason, busy := settlement.LockErrorReason(err); busy {
				// Busy, not broken (M1): record a not-settled attempt and keep
				// going. The payment stays in the run for the next pass.
				a, err = settlement.RecordLockConflict(ctx, r.pool, req, reason)
				if err == nil {
					r.logger.Warn("settlement attempt gave up waiting for a lock", "batch_id", batchID, "payment_id", pid, "pass", pass, "reason", reason)
				}
			}
			cancel()
			if err != nil {
				return errInternal{pass: pass, paymentID: pid, ref: newRef(), cause: err}
			}
			switch a.Result {
			case settlement.ResultSettled:
				settled++
			case settlement.ResultQueued:
				next = append(next, pid)
			}
		}
		if settled == 0 {
			return nil
		}
		remaining = next
	}
	return nil
}

// Shutdown refuses new runs, stops running ones between attempts (each ends
// FAILED with RUN_INTERRUPTED) and waits for them, at most until ctx ends.
func (r *Runner) Shutdown(ctx context.Context) error {
	r.mu.Lock()
	r.closing = true
	r.mu.Unlock()
	r.cancel()
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("batch runs still finishing: %w", ctx.Err())
	}
}
