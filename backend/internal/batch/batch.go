// Package batch manages simulated clearing/settlement batches
// (docs/phase3-plan.md §3–§5, step 5a):
//
//		create (CREATED) -> calculate (CALCULATED) -> run (RUNNING) -> COMPLETED | FAILED
//
//	  - L12: a payment is in at most one open batch (CREATED, CALCULATED,
//	    RUNNING). Batch creation is serialised by one transaction-level advisory
//	    lock, so two creations cannot both pick the same payment.
//	  - L14: each step is a conditional UPDATE from the expected status; the
//	    database also enforces the status graph (migration 000010).
//	  - Calculate stores the clearing figures and freezes the planner's
//	    schedule; run executes that stored schedule, so a run is deterministic
//	    for the same batch and balances (L15).
//	  - Run: repeated passes over the payments still waiting, until a pass
//	    settles nothing (each attempt records its pass_no).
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
	"time"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/audit"
	"github.com/clearset/backend/internal/clearing"
	"github.com/clearset/backend/internal/db"
	"github.com/clearset/backend/internal/planner"
	"github.com/clearset/backend/internal/settlement"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	StatusCreated    = "CREATED"
	StatusCalculated = "CALCULATED"
	StatusRunning    = "RUNNING"
	StatusCompleted  = "COMPLETED"
	StatusFailed     = "FAILED"
	StatusCancelled  = "CANCELLED"
)

var Statuses = []string{StatusCreated, StatusCalculated, StatusRunning, StatusCompleted, StatusFailed, StatusCancelled}

// RunLockSQL is the advisory-lock key of a batch's run ($1 = batch id). A
// running batch holds it as a session lock on a dedicated connection for the
// whole run; if the process dies, PostgreSQL closes the connection and
// releases it. MarkFailed takes the same key to prove no runner is alive.
const RunLockSQL = `hashtextextended('settlement_batch_run:' || $1::text, 0)`

// openStatuses: a payment in a batch with one of these statuses cannot join another batch.
const openStatuses = `('CREATED', 'CALCULATED', 'RUNNING')`

// MaxPayments bounds a batch, because a run is synchronous. Without explicit
// payment_ids, a new batch takes the oldest eligible payments up to this limit.
const MaxPayments = 1000

// createLockKey is the pg_advisory_xact_lock key that serialises batch
// creation (L12). Any constant works; it only has to be the same everywhere.
const createLockKey int64 = 0x436C53_6574_4231 // "ClSetB1"

// Batch is a settlement batch with its member count and total.
type Batch struct {
	ID               string     `json:"id"`
	BatchRef         string     `json:"batch_ref"`
	Strategy         string     `json:"strategy"`
	Status           string     `json:"status"`
	PaymentCount     int        `json:"payment_count"`
	TotalAmountMinor int64      `json:"total_amount_minor"`
	CreatedAt        time.Time  `json:"created_at"`
	CalculatedAt     *time.Time `json:"calculated_at"`
	StartedAt        *time.Time `json:"started_at"`
	CompletedAt      *time.Time `json:"completed_at"`
	FailureReason    *string    `json:"failure_reason"`
	CancelReason     *string    `json:"cancel_reason"`
}

const batchColumns = `b.id, b.batch_ref, b.strategy, b.status,
	(SELECT count(*) FROM batch_payments bp WHERE bp.batch_id = b.id),
	(SELECT COALESCE(sum(p.amount_minor), 0) FROM batch_payments bp JOIN payments p ON p.id = bp.payment_id WHERE bp.batch_id = b.id),
	b.created_at, b.calculated_at, b.started_at, b.completed_at, b.failure_reason, b.cancel_reason`

func scanBatch(row pgx.Row) (Batch, error) {
	var b Batch
	err := row.Scan(&b.ID, &b.BatchRef, &b.Strategy, &b.Status, &b.PaymentCount, &b.TotalAmountMinor,
		&b.CreatedAt, &b.CalculatedAt, &b.StartedAt, &b.CompletedAt, &b.FailureReason, &b.CancelReason)
	return b, err
}

// Member is one payment of a batch, with its current status.
type Member struct {
	PaymentID   string     `json:"payment_id"`
	ExternalRef string     `json:"external_ref"`
	PayerBankID string     `json:"payer_bank_id"`
	PayeeBankID string     `json:"payee_bank_id"`
	PayerCode   string     `json:"payer_bank_code"`
	PayeeCode   string     `json:"payee_bank_code"`
	AmountMinor int64      `json:"amount_minor"`
	Priority    int        `json:"priority"`
	DeadlineAt  *time.Time `json:"deadline_at"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
}

// Excluded is a member left out of the clearing figures because it was no
// longer QUEUED or DELAYED when the batch was calculated.
type Excluded struct {
	PaymentID string `json:"payment_id"`
	Status    string `json:"status"`
}

// Calculation is what calculate stores: the clearing figures over the
// eligible members, plus the members that were excluded.
type Calculation struct {
	clearing.Result
	ExcludedPayments []Excluded `json:"excluded_payments"`
}

// Detail is a batch with its members, and once calculated its clearing
// figures and frozen schedule (null before).
type Detail struct {
	Batch
	Members  []Member     `json:"members"`
	Clearing *Calculation `json:"clearing"`
	Schedule []string     `json:"schedule"`
}

func notFound() error { return api.NotFound("batch_not_found", "settlement batch not found") }

func statusConflict(action, status, need string) error {
	return api.NewError(http.StatusConflict, "batch_status_conflict",
		fmt.Sprintf("cannot %s a batch in status %s; it must be %s", action, status, need)).
		WithDetails(map[string]any{"status": status, "required_status": need})
}

// Get returns a batch with members and stored calculation.
func Get(ctx context.Context, q db.DBTX, id string) (Detail, error) {
	b, err := scanBatch(q.QueryRow(ctx, `SELECT `+batchColumns+` FROM settlement_batches b WHERE b.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Detail{}, notFound()
	}
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Batch: b}
	if d.Members, err = members(ctx, q, id); err != nil {
		return Detail{}, err
	}
	var calc, sched []byte
	if err := q.QueryRow(ctx, `SELECT clearing_result, schedule FROM settlement_batches WHERE id = $1`, id).Scan(&calc, &sched); err != nil {
		return Detail{}, err
	}
	if calc != nil {
		d.Clearing = &Calculation{}
		// Stored as JSONB (keys reordered); decoded and re-encoded by Go so the
		// API output has a stable field order.
		if err := json.Unmarshal(calc, d.Clearing); err != nil {
			return Detail{}, fmt.Errorf("batch %s clearing_result: %w", id, err)
		}
		if err := json.Unmarshal(sched, &d.Schedule); err != nil {
			return Detail{}, fmt.Errorf("batch %s schedule: %w", id, err)
		}
	}
	return d, nil
}

func members(ctx context.Context, q db.DBTX, batchID string) ([]Member, error) {
	rows, err := q.Query(ctx, `SELECT p.id, p.external_ref, p.payer_bank_id, p.payee_bank_id, pb.bank_code, eb.bank_code,
			p.amount_minor, p.priority, p.deadline_at, p.status, p.created_at
		FROM batch_payments bp
		JOIN payments p ON p.id = bp.payment_id
		JOIN banks pb ON pb.id = p.payer_bank_id
		JOIN banks eb ON eb.id = p.payee_bank_id
		WHERE bp.batch_id = $1
		ORDER BY p.created_at, p.id`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.PaymentID, &m.ExternalRef, &m.PayerBankID, &m.PayeeBankID, &m.PayerCode, &m.PayeeCode,
			&m.AmountMinor, &m.Priority, &m.DeadlineAt, &m.Status, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// CreateRequest is a validated batch creation request.
type CreateRequest struct {
	Strategy   string
	BatchRef   *string
	PaymentIDs []string // empty: every eligible payment not in an open batch (oldest first, up to MaxPayments)
}

// Create creates a batch in status CREATED, inside tx.
func Create(ctx context.Context, tx pgx.Tx, req CreateRequest, actor string) (Detail, error) {
	if _, err := planner.For(req.Strategy); err != nil {
		if errors.Is(err, planner.ErrNotAvailable) {
			return Detail{}, api.NewError(http.StatusUnprocessableEntity, "strategy_not_available",
				fmt.Sprintf("strategy %s is not available yet (planned for Phase 7); use FIFO or PRIORITY", req.Strategy)).
				WithDetails(map[string]any{"strategy": req.Strategy, "available": []string{planner.FIFO, planner.Priority}})
		}
		return Detail{}, api.Validation([]api.FieldError{{Field: "strategy", Message: err.Error()}})
	}

	// L12: one batch creation at a time. Held until this transaction ends, so the
	// next creation's "not in an open batch" check sees this batch's members.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, createLockKey); err != nil {
		return Detail{}, err
	}

	ids := req.PaymentIDs
	if len(ids) > 0 {
		if err := checkRequested(ctx, tx, ids); err != nil {
			return Detail{}, err
		}
	} else {
		var err error
		if ids, err = eligibleIDs(ctx, tx); err != nil {
			return Detail{}, err
		}
		if len(ids) == 0 {
			return Detail{}, api.NewError(http.StatusUnprocessableEntity, "no_eligible_payments",
				"there are no QUEUED or DELAYED payments outside an open batch")
		}
	}

	ref := defaultRef()
	if req.BatchRef != nil {
		ref = *req.BatchRef
	}
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO settlement_batches (batch_ref, strategy) VALUES ($1, $2) RETURNING id`, ref, req.Strategy).Scan(&id)
	if err != nil {
		if code, constraint, _ := api.PgConstraint(err); code == "23505" && constraint == "settlement_batches_batch_ref_key" {
			return Detail{}, api.NewError(http.StatusConflict, "batch_ref_taken", "a batch with this batch_ref already exists")
		}
		return Detail{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO batch_payments (batch_id, payment_id) SELECT $1, unnest($2::uuid[])`, id, ids); err != nil {
		return Detail{}, err
	}
	d, err := Get(ctx, tx, id)
	if err != nil {
		return Detail{}, err
	}
	return d, audit.Record(ctx, tx, audit.Event{Actor: actor, Action: "BATCH_CREATED", EntityType: "settlement_batch",
		EntityID: id, After: map[string]any{"batch_ref": ref, "strategy": req.Strategy, "payment_ids": ids}})
}

func defaultRef() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "SIM-BATCH-" + time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

// checkRequested validates explicit payment_ids: all exist (422), all QUEUED or
// DELAYED (409), none in an open batch (409). All or nothing.
func checkRequested(ctx context.Context, tx pgx.Tx, ids []string) error {
	rows, err := tx.Query(ctx, `SELECT p.id, p.status,
			(SELECT bp.batch_id FROM batch_payments bp JOIN settlement_batches b ON b.id = bp.batch_id
			  WHERE bp.payment_id = p.id AND b.status IN `+openStatuses+` LIMIT 1)
		FROM payments p WHERE p.id = ANY($1)`, ids)
	if err != nil {
		return err
	}
	found := map[string]bool{}
	notEligible := map[string]any{}
	inOpen := map[string]any{}
	for rows.Next() {
		var id, status string
		var open *string
		if err := rows.Scan(&id, &status, &open); err != nil {
			rows.Close()
			return err
		}
		found[id] = true
		if status != "QUEUED" && status != "DELAYED" {
			notEligible[id] = status
		} else if open != nil {
			inOpen[id] = *open
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var missing []string
	for _, id := range ids {
		if !found[id] {
			missing = append(missing, id)
		}
	}
	switch {
	case len(missing) > 0:
		return api.NewError(http.StatusUnprocessableEntity, "payment_not_found", "some payment_ids do not exist").
			WithDetails(map[string]any{"payment_ids": missing})
	case len(notEligible) > 0:
		return api.NewError(http.StatusConflict, "payment_not_eligible", "only QUEUED or DELAYED payments can join a batch").
			WithDetails(map[string]any{"statuses": notEligible})
	case len(inOpen) > 0:
		return api.NewError(http.StatusConflict, "payment_in_open_batch", "some payments are already in an open batch").
			WithDetails(map[string]any{"open_batches": inOpen})
	}
	return nil
}

func eligibleIDs(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT p.id FROM payments p
		WHERE p.status IN ('QUEUED', 'DELAYED')
		  AND NOT EXISTS (SELECT 1 FROM batch_payments bp JOIN settlement_batches b ON b.id = bp.batch_id
		                   WHERE bp.payment_id = p.id AND b.status IN `+openStatuses+`)
		ORDER BY p.created_at, p.id LIMIT $1`, MaxPayments)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Calculate moves CREATED -> CALCULATED: clearing figures over the members
// that are still QUEUED or DELAYED, with current balances, and the planner's
// schedule over all members (the run re-checks each one).
func Calculate(ctx context.Context, tx pgx.Tx, id, actor string) (Detail, error) {
	var status, strategy string
	err := tx.QueryRow(ctx, `SELECT status, strategy FROM settlement_batches WHERE id = $1 FOR UPDATE`, id).Scan(&status, &strategy)
	if errors.Is(err, pgx.ErrNoRows) {
		return Detail{}, notFound()
	}
	if err != nil {
		return Detail{}, err
	}
	if status != StatusCreated {
		return Detail{}, statusConflict("calculate", status, StatusCreated)
	}
	ms, err := members(ctx, tx, id)
	if err != nil {
		return Detail{}, err
	}
	all := make([]clearing.Payment, 0, len(ms))
	var eligible []clearing.Payment
	calc := Calculation{ExcludedPayments: []Excluded{}}
	bankIDs := map[string]bool{}
	for _, m := range ms {
		p := clearing.Payment{ID: m.PaymentID, PayerBankID: m.PayerBankID, PayeeBankID: m.PayeeBankID,
			PayerCode: m.PayerCode, PayeeCode: m.PayeeCode, AmountMinor: m.AmountMinor, Priority: m.Priority,
			DeadlineAt: m.DeadlineAt, CreatedAt: m.CreatedAt}
		all = append(all, p)
		bankIDs[m.PayerBankID], bankIDs[m.PayeeBankID] = true, true
		if m.Status == "QUEUED" || m.Status == "DELAYED" {
			eligible = append(eligible, p)
		} else {
			calc.ExcludedPayments = append(calc.ExcludedPayments, Excluded{PaymentID: m.PaymentID, Status: m.Status})
		}
	}
	balances, statuses, err := bankState(ctx, tx, bankIDs)
	if err != nil {
		return Detail{}, err
	}
	if calc.Result, err = clearing.Calculate(eligible, balances); err != nil {
		return Detail{}, err
	}
	pl, err := planner.For(strategy)
	if err != nil {
		return Detail{}, err
	}
	sched, err := pl.Plan(planner.Snapshot{Payments: all, Balances: balances, BankStatus: statuses})
	if err != nil {
		return Detail{}, err
	}
	calcJSON, err := json.Marshal(calc)
	if err != nil {
		return Detail{}, err
	}
	schedJSON, err := json.Marshal(sched.PaymentIDs)
	if err != nil {
		return Detail{}, err
	}
	tag, err := tx.Exec(ctx, `UPDATE settlement_batches SET status = 'CALCULATED', calculated_at = now(),
		clearing_result = $2, schedule = $3 WHERE id = $1 AND status = 'CREATED'`, id, calcJSON, schedJSON)
	if err != nil {
		return Detail{}, err
	}
	if tag.RowsAffected() != 1 { // cannot happen under the row lock; checked anyway
		return Detail{}, statusConflict("calculate", "changed concurrently", StatusCreated)
	}
	if err := audit.Record(ctx, tx, audit.Event{Actor: actor, Action: "BATCH_CALCULATED", EntityType: "settlement_batch",
		EntityID: id, Before: map[string]any{"status": StatusCreated},
		After: map[string]any{"status": StatusCalculated, "gross_total_minor": calc.GrossMinor,
			"multilateral_net_total_minor": calc.MultilateralNetMinor, "excluded": len(calc.ExcludedPayments)}}); err != nil {
		return Detail{}, err
	}
	return Get(ctx, tx, id)
}

func bankState(ctx context.Context, q db.DBTX, ids map[string]bool) (map[string]int64, map[string]string, error) {
	list := make([]string, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	rows, err := q.Query(ctx, `SELECT b.id, b.status, COALESCE(a.available_balance, 0)
		FROM banks b LEFT JOIN accounts a ON a.bank_id = b.id AND a.currency = 'INR'
		WHERE b.id = ANY($1)`, list)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	balances, statuses := map[string]int64{}, map[string]string{}
	for rows.Next() {
		var id, st string
		var bal int64
		if err := rows.Scan(&id, &st, &bal); err != nil {
			return nil, nil, err
		}
		balances[id], statuses[id] = bal, st
	}
	return balances, statuses, rows.Err()
}

// Run executes a CALCULATED batch: CALCULATED -> RUNNING (its own short
// transaction, so a concurrent second run gets 409), then repeated passes over
// the stored schedule, then COMPLETED, or FAILED if an attempt hits an error.
// Each attempt is its own transaction (settlement.SettleOne), so payments
// settled before a failure stay settled and consistent.
func Run(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, id, actor string) (Results, error) {
	// Liveness lock first, so a batch is never RUNNING without a live holder.
	lockConn, err := pool.Acquire(ctx)
	if err != nil {
		return Results{}, err
	}
	defer lockConn.Release()
	var locked bool
	if err := lockConn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+RunLockSQL+`)`, id).Scan(&locked); err != nil {
		return Results{}, err
	}
	if !locked {
		return Results{}, runInProgress()
	}
	defer func() {
		if _, err := lockConn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(`+RunLockSQL+`)`, id); err != nil {
			logger.Error("release batch run lock", "batch_id", id, "error", err)
			lockConn.Conn().Close(context.WithoutCancel(ctx)) // closing the session releases the lock
		}
	}()

	var schedJSON []byte
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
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
		return audit.Record(ctx, tx, audit.Event{Actor: actor, Action: "BATCH_RUN_STARTED", EntityType: "settlement_batch",
			EntityID: id, Before: map[string]any{"status": StatusCalculated}, After: map[string]any{"status": StatusRunning}})
	})
	if err != nil {
		return Results{}, err
	}
	var schedule []string
	if err := json.Unmarshal(schedJSON, &schedule); err != nil {
		return Results{}, err
	}

	runErr := runPasses(ctx, pool, id, schedule)

	final, reason := StatusCompleted, (*string)(nil)
	if runErr != nil {
		final = StatusFailed
		r := runErr.Error()
		if len(r) > 1000 {
			r = r[:1000]
		}
		reason = &r
		logger.Error("settlement batch failed", "batch_id", id, "error", runErr)
	}
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE settlement_batches SET status = $2, completed_at = now(), failure_reason = $3
			WHERE id = $1 AND status = 'RUNNING'`, id, final, reason); err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{Actor: actor, Action: "BATCH_RUN_FINISHED", EntityType: "settlement_batch",
			EntityID: id, Before: map[string]any{"status": StatusRunning}, After: map[string]any{"status": final, "failure_reason": reason}})
	})
	if err != nil {
		return Results{}, err
	}
	return GetResults(ctx, pool, id)
}

func runInProgress() error {
	return api.NewError(http.StatusConflict, "batch_run_in_progress", "a run of this batch is in progress")
}

// Cancel moves a CREATED or CALCULATED batch to CANCELLED. A cancelled batch is
// closed, so its payments are free to join another batch; they keep their
// status (QUEUED or DELAYED). The row lock serialises cancel with run.
func Cancel(ctx context.Context, tx pgx.Tx, id, reason, actor string) (Detail, error) {
	var status string
	err := tx.QueryRow(ctx, `SELECT status FROM settlement_batches WHERE id = $1 FOR UPDATE`, id).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return Detail{}, notFound()
	}
	if err != nil {
		return Detail{}, err
	}
	if status != StatusCreated && status != StatusCalculated {
		return Detail{}, statusConflict("cancel", status, "CREATED or CALCULATED")
	}
	if _, err := tx.Exec(ctx, `UPDATE settlement_batches SET status = 'CANCELLED', completed_at = now(), cancel_reason = $2
		WHERE id = $1`, id, reason); err != nil {
		return Detail{}, err
	}
	if err := audit.Record(ctx, tx, audit.Event{Actor: actor, Action: "BATCH_CANCELLED", EntityType: "settlement_batch",
		EntityID: id, Before: map[string]any{"status": status}, After: map[string]any{"status": StatusCancelled, "reason": reason}}); err != nil {
		return Detail{}, err
	}
	return Get(ctx, tx, id)
}

// MarkFailed closes a RUNNING batch whose runner is gone (for example, the
// server crashed mid-run) as FAILED with a reason. It refuses (409
// batch_run_in_progress) while a live runner holds the batch's run lock, so a
// slow but healthy run cannot be failed by mistake. Payments already settled
// stay settled (each attempt committed on its own); the rest keep their
// status and are released for other batches.
func MarkFailed(ctx context.Context, tx pgx.Tx, id, reason, actor string) (Detail, error) {
	var status string
	err := tx.QueryRow(ctx, `SELECT status FROM settlement_batches WHERE id = $1 FOR UPDATE`, id).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return Detail{}, notFound()
	}
	if err != nil {
		return Detail{}, err
	}
	if status != StatusRunning {
		return Detail{}, statusConflict("mark as failed", status, StatusRunning)
	}
	var free bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(`+RunLockSQL+`)`, id).Scan(&free); err != nil {
		return Detail{}, err
	}
	if !free {
		return Detail{}, runInProgress()
	}
	full := "MARKED_FAILED: " + reason
	if _, err := tx.Exec(ctx, `UPDATE settlement_batches SET status = 'FAILED', completed_at = now(), failure_reason = $2
		WHERE id = $1`, id, full); err != nil {
		return Detail{}, err
	}
	if err := audit.Record(ctx, tx, audit.Event{Actor: actor, Action: "BATCH_MARKED_FAILED", EntityType: "settlement_batch",
		EntityID: id, Before: map[string]any{"status": StatusRunning}, After: map[string]any{"status": StatusFailed, "failure_reason": full}}); err != nil {
		return Detail{}, err
	}
	return Get(ctx, tx, id)
}

// runPasses attempts the remaining payments in schedule order, pass after
// pass, until a pass settles nothing or nothing remains. A payment leaves the
// run when it settles or is SKIPPED (no longer eligible); one that cannot
// settle yet (QUEUED) is retried in the next pass. At most len(schedule)+1
// passes: every pass except the last settles at least one payment.
func runPasses(ctx context.Context, pool *pgxpool.Pool, batchID string, remaining []string) error {
	for pass := 1; len(remaining) > 0; pass++ {
		settled := 0
		var next []string
		for _, pid := range remaining {
			a, err := settlement.SettleOne(ctx, pool, settlement.Request{BatchID: batchID, PaymentID: pid, PassNo: pass})
			if err != nil {
				return fmt.Errorf("pass %d, payment %s: %w", pass, pid, err)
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

// Outcome is one member's result in a batch, in schedule order.
type Outcome struct {
	PaymentID     string     `json:"payment_id"`
	ExternalRef   string     `json:"external_ref"`
	AmountMinor   int64      `json:"amount_minor"`
	PaymentStatus string     `json:"payment_status"` // current
	Result        string     `json:"result"`         // last attempt in this batch, or NOT_ATTEMPTED
	Reason        *string    `json:"reason"`
	Attempts      int        `json:"attempts"`
	SettledInPass *int       `json:"settled_in_pass"`
	SettledAt     *time.Time `json:"settled_at"`
	// DelayMs is settled_at minus the payment's creation time.
	DelayMs *int64 `json:"delay_ms"`
}

// Summary totals a batch's outcomes.
type Summary struct {
	Payments             int   `json:"payments"`
	Passes               int   `json:"passes"`
	SettledCount         int   `json:"settled_count"`
	SettledAmountMinor   int64 `json:"settled_amount_minor"`
	UnsettledCount       int   `json:"unsettled_count"` // attempted, still waiting (DELAYED)
	UnsettledAmountMinor int64 `json:"unsettled_amount_minor"`
	SkippedCount         int   `json:"skipped_count"`
	NotAttemptedCount    int   `json:"not_attempted_count"`
}

// Results is the outcome of a batch run, with every attempt in execution order.
type Results struct {
	Batch    Batch                `json:"batch"`
	Summary  Summary              `json:"summary"`
	Outcomes []Outcome            `json:"outcomes"`
	Attempts []settlement.Attempt `json:"attempts"`
}

// GetResults returns a batch's results (empty before it has run).
func GetResults(ctx context.Context, q db.DBTX, id string) (Results, error) {
	d, err := Get(ctx, q, id)
	if err != nil {
		return Results{}, err
	}
	rows, err := q.Query(ctx, `SELECT id, seq, batch_id, payment_id, attempt_no, pass_no, result, reason, created_at
		FROM settlement_attempts WHERE batch_id = $1 ORDER BY seq`, id)
	if err != nil {
		return Results{}, err
	}
	attempts := []settlement.Attempt{}
	for rows.Next() {
		var a settlement.Attempt
		if err := rows.Scan(&a.ID, &a.Seq, &a.BatchID, &a.PaymentID, &a.AttemptNo, &a.PassNo, &a.Result, &a.Reason, &a.CreatedAt); err != nil {
			rows.Close()
			return Results{}, err
		}
		attempts = append(attempts, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Results{}, err
	}

	byID := map[string]Member{}
	for _, m := range d.Members {
		byID[m.PaymentID] = m
	}
	order := d.Schedule
	if order == nil { // not calculated yet: creation order
		for _, m := range d.Members {
			order = append(order, m.PaymentID)
		}
	}
	res := Results{Batch: d.Batch, Outcomes: []Outcome{}, Attempts: attempts}
	idx := map[string]int{}
	for _, pid := range order {
		m := byID[pid]
		idx[pid] = len(res.Outcomes)
		res.Outcomes = append(res.Outcomes, Outcome{PaymentID: pid, ExternalRef: m.ExternalRef, AmountMinor: m.AmountMinor,
			PaymentStatus: m.Status, Result: "NOT_ATTEMPTED"})
	}
	for _, a := range attempts {
		o := &res.Outcomes[idx[a.PaymentID]]
		o.Attempts++
		o.Result, o.Reason = a.Result, a.Reason
		res.Summary.Passes = max(res.Summary.Passes, a.PassNo)
		if a.Result == settlement.ResultSettled {
			pass, at := a.PassNo, a.CreatedAt
			delay := at.Sub(byID[a.PaymentID].CreatedAt).Milliseconds()
			o.SettledInPass, o.SettledAt, o.DelayMs = &pass, &at, &delay
		}
	}
	res.Summary.Payments = len(res.Outcomes)
	for _, o := range res.Outcomes {
		switch o.Result {
		case settlement.ResultSettled:
			res.Summary.SettledCount++
			res.Summary.SettledAmountMinor += o.AmountMinor
		case settlement.ResultQueued:
			res.Summary.UnsettledCount++
			res.Summary.UnsettledAmountMinor += o.AmountMinor
		case settlement.ResultSkipped:
			res.Summary.SkippedCount++
		default:
			res.Summary.NotAttemptedCount++
		}
	}
	return res, nil
}
