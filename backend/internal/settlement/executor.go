// Package settlement settles simulated payments one at a time, each in its own
// short database transaction. See docs/phase3-plan.md §2–§3.
//
// Lock order, the same on every code path that touches these rows:
//
//	payment row (FOR NO KEY UPDATE) -> banks (FOR SHARE, ascending id) -> accounts (FOR UPDATE, ascending id)
//
// Because every transaction requests locks in this one global order, a cycle
// of waits (a deadlock) cannot form, even when A->B and B->A settle at once.
package settlement

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/clearset/backend/internal/ledger"
	"github.com/clearset/backend/internal/payment"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Actor recorded in payment history for changes made by the settlement engine.
const Actor = "system:settlement"

// DefaultLockTimeout bounds how long one settlement waits for a row lock
// (SETTLEMENT_LOCK_TIMEOUT overrides it). A stuck lock then fails that attempt
// with SQLSTATE 55P03 instead of hanging the run; the batch runner records it
// as a not-settled attempt (RecordLockConflict) and moves on.
const DefaultLockTimeout = 5 * time.Second

// Attempt results (settlement_attempts.result).
const (
	ResultSettled = "SETTLED"
	ResultQueued  = "QUEUED" // not settled; the payment stays in the queue (DELAYED)
	ResultSkipped = "SKIPPED"
)

// Reason codes. PAYER/PAYEE_BANK_NOT_ACTIVE are shared with payment creation.
const (
	ReasonInsufficientLiquidity = "INSUFFICIENT_LIQUIDITY"
	ReasonNotEligible           = "PAYMENT_NOT_ELIGIBLE"
	ReasonLockTimeout           = "LOCK_TIMEOUT"
	ReasonLockConflict          = "LOCK_CONFLICT"
)

// Attempt is one recorded settlement attempt.
type Attempt struct {
	ID        string    `json:"id"`
	Seq       int64     `json:"seq"` // strict execution order across all attempts
	BatchID   string    `json:"batch_id"`
	PaymentID string    `json:"payment_id"`
	AttemptNo int       `json:"attempt_no"`
	PassNo    int       `json:"pass_no"`
	Result    string    `json:"result"`
	Reason    *string   `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
}

// Request identifies one settlement attempt.
type Request struct {
	BatchID   string
	PaymentID string
	PassNo    int
	// LockTimeout for this attempt's row locks; zero means DefaultLockTimeout.
	LockTimeout time.Duration
}

// SettleOne attempts to settle one payment in its own DB transaction and
// records the attempt in that same transaction. "Cannot settle" is a normal
// outcome (an Attempt with result QUEUED or SKIPPED), not an error; an error
// means the transaction rolled back and nothing was recorded.
func SettleOne(ctx context.Context, pool *pgxpool.Pool, req Request) (Attempt, error) {
	var out Attempt
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		out, err = SettleInTx(ctx, tx, req)
		return err
	})
	return out, err
}

// SettleInTx runs one settlement attempt inside the caller's transaction (the
// caller commits). Exported so tests can interleave it with other
// transactions in a fixed order. Use it in a transaction of its own.
func SettleInTx(ctx context.Context, tx pgx.Tx, req Request) (Attempt, error) {
	if err := setLockTimeout(ctx, tx, req.LockTimeout); err != nil {
		return Attempt{}, err
	}
	return settle(ctx, tx, req)
}

func setLockTimeout(ctx context.Context, tx pgx.Tx, d time.Duration) error {
	if d <= 0 {
		d = DefaultLockTimeout
	}
	// SET cannot take a bind parameter; the value is an integer we format.
	_, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", d.Milliseconds()))
	return err
}

func settle(ctx context.Context, tx pgx.Tx, req Request) (Attempt, error) {
	// 1. Lock the payment: concurrent settlers of the same payment queue up
	//    here, and each re-reads the status after the previous one committed (L5, L16).
	p, err := payment.GetForUpdate(ctx, tx, req.PaymentID)
	if err != nil {
		return Attempt{}, err
	}
	if p.Status != payment.StatusQueued && p.Status != payment.StatusDelayed {
		return recordAttempt(ctx, tx, req, ResultSkipped, fmt.Sprintf("%s: status %s", ReasonNotEligible, p.Status))
	}

	// 2. Both banks must be ACTIVE now. FOR SHARE blocks a concurrent status
	//    change until this transaction ends; ascending id order.
	banks, err := lockBanks(ctx, tx, p.PayerBankID, p.PayeeBankID)
	if err != nil {
		return Attempt{}, err
	}
	payerBank, payeeBank := banks[p.PayerBankID], banks[p.PayeeBankID]
	if payerBank.status != "ACTIVE" {
		r := fmt.Sprintf("%s: payer bank %s is %s", payment.ReasonPayerNotActive, payerBank.code, payerBank.status)
		return delay(ctx, tx, req, p, r, r)
	}
	if payeeBank.status != "ACTIVE" {
		r := fmt.Sprintf("%s: payee bank %s is %s", payment.ReasonPayeeNotActive, payeeBank.code, payeeBank.status)
		return delay(ctx, tx, req, p, r, r)
	}

	// 3. Lock both accounts, lower id first (ledger.LockAccounts sorts).
	payerAccID, err := accountID(ctx, tx, p.PayerBankID, p.Currency)
	if err != nil {
		return Attempt{}, err
	}
	payeeAccID, err := accountID(ctx, tx, p.PayeeBankID, p.Currency)
	if err != nil {
		return Attempt{}, err
	}
	accounts, err := ledger.LockAccounts(ctx, tx, payerAccID, payeeAccID)
	if err != nil {
		return Attempt{}, err
	}

	// 4. Liquidity check on the locked balance: nobody can change it before we commit (L4).
	if avail := accounts[payerAccID].Available; avail < p.AmountMinor {
		stable := fmt.Sprintf("%s: payer %s needs %d", ReasonInsufficientLiquidity, payerBank.code, p.AmountMinor)
		return delay(ctx, tx, req, p, stable, fmt.Sprintf("%s, available %d", stable, avail))
	}

	// 5. Ledger and status in the same transaction: debit payer, credit payee
	//    (the trigger moves the balances), then SETTLED. PostgreSQL checks the
	//    legs (L7) and the balance (L1) at COMMIT.
	if _, err := ledger.Post(ctx, tx, ledger.Posting{Type: ledger.TypeSettlement, PaymentID: &p.ID, Entries: []ledger.Entry{
		{AccountID: payerAccID, DebitMinor: p.AmountMinor},
		{AccountID: payeeAccID, CreditMinor: p.AmountMinor},
	}}); err != nil {
		return Attempt{}, err
	}
	if _, err := payment.Transition(ctx, tx, p.ID, p.Status, payment.StatusSettled, nil, payment.TriggerSettlement, Actor); err != nil {
		return Attempt{}, err
	}
	return recordAttempt(ctx, tx, req, ResultSettled, "")
}

// delay keeps the payment in the queue with a reason (L8): QUEUED -> DELAYED,
// or, if already DELAYED, a reason update without a status change (§3b).
// paymentReason is the stable cause; attemptReason adds the detail seen now.
func delay(ctx context.Context, tx pgx.Tx, req Request, p payment.Payment, paymentReason, attemptReason string) (Attempt, error) {
	var err error
	if p.Status == payment.StatusQueued {
		_, err = payment.Transition(ctx, tx, p.ID, p.Status, payment.StatusDelayed, &paymentReason, payment.TriggerSettlement, Actor)
	} else {
		_, err = payment.UpdateReason(ctx, tx, p.ID, paymentReason, payment.TriggerSettlement, Actor)
	}
	if err != nil {
		return Attempt{}, err
	}
	return recordAttempt(ctx, tx, req, ResultQueued, attemptReason)
}

type bankState struct{ code, status string }

func lockBanks(ctx context.Context, tx pgx.Tx, ids ...string) (map[string]bankState, error) {
	rows, err := tx.Query(ctx, `SELECT id, bank_code, status FROM banks WHERE id = ANY($1) ORDER BY id FOR SHARE`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bankState{}
	for rows.Next() {
		var id string
		var b bankState
		if err := rows.Scan(&id, &b.code, &b.status); err != nil {
			return nil, err
		}
		out[id] = b
	}
	return out, rows.Err()
}

func accountID(ctx context.Context, tx pgx.Tx, bankID, currency string) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM accounts WHERE bank_id = $1 AND currency = $2`, bankID, currency).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// Payment creation requires both accounts and accounts are never deleted.
		return "", fmt.Errorf("bank %s has no %s account", bankID, currency)
	}
	return id, err
}

// recordAttempt inserts the attempt with the next attempt number. max()+1 is
// safe when the caller holds the payment row lock (L9); RecordLockConflict,
// which cannot hold it, relies on the UNIQUE constraint and retries.
func recordAttempt(ctx context.Context, tx pgx.Tx, req Request, result, reason string) (Attempt, error) {
	a := Attempt{BatchID: req.BatchID, PaymentID: req.PaymentID, PassNo: req.PassNo, Result: result}
	if reason != "" {
		a.Reason = &reason
	}
	err := tx.QueryRow(ctx, `INSERT INTO settlement_attempts (batch_id, payment_id, attempt_no, pass_no, result, reason)
		VALUES ($1, $2, (SELECT COALESCE(max(attempt_no), 0) + 1 FROM settlement_attempts WHERE payment_id = $2), $3, $4, $5)
		RETURNING id, seq, attempt_no, created_at`, req.BatchID, req.PaymentID, req.PassNo, result, a.Reason).
		Scan(&a.ID, &a.Seq, &a.AttemptNo, &a.CreatedAt)
	return a, err
}

// LockErrorReason reports whether err is a lock wait that gave up (55P03
// lock_not_available, from lock_timeout) or a deadlock victim (40P01), and the
// attempt reason to record for it. Either one means "busy now", not "broken":
// the transaction rolled back as a whole, so nothing about the payment changed.
func LockErrorReason(err error) (string, bool) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return "", false
	}
	switch pgErr.Code {
	case "55P03":
		return ReasonLockTimeout + ": payment or account busy", true
	case "40P01":
		return ReasonLockConflict + ": deadlock detected", true
	}
	return "", false
}

// RecordLockConflict records a QUEUED attempt for a payment whose settlement
// gave up waiting for a lock (review finding M1). It runs in a new transaction
// and deliberately does NOT lock the payment row: that lock is the thing that
// was busy. The payment's status and reason are left unchanged.
//
// Without the payment lock, max(attempt_no)+1 can collide with a settlement
// that commits at the same moment; the UNIQUE (payment_id, attempt_no)
// constraint rejects the duplicate and we retry once with a fresh max.
func RecordLockConflict(ctx context.Context, pool *pgxpool.Pool, req Request, reason string) (Attempt, error) {
	var out Attempt
	var err error
	for try := 0; try < 2; try++ {
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			// The insert takes only FOR KEY SHARE on the payment row, which a
			// settler's FOR NO KEY UPDATE does not block; bounded anyway.
			if err := setLockTimeout(ctx, tx, req.LockTimeout); err != nil {
				return err
			}
			var err error
			out, err = recordAttempt(ctx, tx, req, ResultQueued, reason)
			return err
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "settlement_attempts_payment_attempt_key" {
			continue
		}
		return out, err
	}
	return out, err
}
