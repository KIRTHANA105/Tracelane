// Package analysis exposes the Python graph analysis service: it reads a
// consistent snapshot of the simulated payment network from PostgreSQL, sends
// it to the service over HTTP and returns the service's findings. It never
// writes to the database. Findings are potential exposure, never proof that
// one payment depends on another.
package analysis

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/payment"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	SnapshotVersion = 1
	// Currency of every snapshot: the simulation has INR only.
	Currency = "INR"

	// Limits of the analysis service (analysis-service/app/schemas.py).
	DefaultMaxBanks    = 5_000
	DefaultMaxPayments = 20_000
)

// OpenStatuses are the payments that still have to move money; only these
// carry potential exposure (graph/build.py uses the same set).
var OpenStatuses = []string{payment.StatusValidated, payment.StatusQueued, payment.StatusHeld, payment.StatusDelayed}

// Snapshot is the network at one instant: the request contract with the
// Python service (snapshot v1), reusable by Phase 6 simulations.
type Snapshot struct {
	Version  int       `json:"snapshot_version"`
	AsOf     time.Time `json:"as_of"`
	Currency string    `json:"currency"`
	Banks    []Bank    `json:"banks"`
	Balances []Balance `json:"balances"`
	Payments []Payment `json:"payments"`
}

type Bank struct {
	ID       string `json:"id"`
	BankCode string `json:"bank_code"`
	Name     string `json:"name"`
	Status   string `json:"status"`
}

type Balance struct {
	BankID         string `json:"bank_id"`
	Currency       string `json:"currency"`
	AvailableMinor int64  `json:"available_minor"`
}

type Payment struct {
	ID          string     `json:"id"`
	ExternalRef string     `json:"external_ref"`
	PayerBankID string     `json:"payer_bank_id"`
	PayeeBankID string     `json:"payee_bank_id"`
	AmountMinor int64      `json:"amount_minor"`
	Currency    string     `json:"currency"`
	Priority    int        `json:"priority"`
	Status      string     `json:"status"`
	DeadlineAt  *time.Time `json:"deadline_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

// Selection says which payments a snapshot contains: those with one of
// Statuses, plus PaymentID (whatever its status) if set. Zero limits take the
// defaults.
type Selection struct {
	Statuses    []string
	PaymentID   string
	MaxBanks    int
	MaxPayments int
}

// InSnapshotTx runs fn in a REPEATABLE READ, READ ONLY transaction: every
// query in fn sees the database at one instant (so balances and payment
// statuses agree, even while batches settle), and PostgreSQL itself rejects
// any write.
func InSnapshotTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}

func tooLarge(what string, max int) error {
	return api.NewError(http.StatusUnprocessableEntity, "network_too_large",
		"the network is too large to analyze").WithDetails(map[string]any{"max_" + what: max})
}

// ReadSnapshot reads banks, balances and the selected payments. Call it
// inside InSnapshotTx. The simulated funding source (SIMFUND) is left out: it
// never sends or receives payments.
func ReadSnapshot(ctx context.Context, tx pgx.Tx, sel Selection) (Snapshot, error) {
	if sel.MaxBanks <= 0 {
		sel.MaxBanks = DefaultMaxBanks
	}
	if sel.MaxPayments <= 0 {
		sel.MaxPayments = DefaultMaxPayments
	}
	s := Snapshot{Version: SnapshotVersion, Currency: Currency}
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&s.AsOf); err != nil {
		return Snapshot{}, err
	}
	s.AsOf = s.AsOf.UTC()

	// One row more than the limit tells "exactly at the limit" from "over it".
	rows, err := tx.Query(ctx, `SELECT id, bank_code, name, status FROM banks WHERE NOT is_system ORDER BY id LIMIT $1`, sel.MaxBanks+1)
	if err != nil {
		return Snapshot{}, err
	}
	if s.Banks, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Bank]); err != nil {
		return Snapshot{}, err
	}
	if len(s.Banks) > sel.MaxBanks {
		return Snapshot{}, tooLarge("banks", sel.MaxBanks)
	}

	rows, err = tx.Query(ctx, `SELECT bank_id, currency, available_balance FROM accounts
		WHERE kind = 'PARTICIPANT' AND currency = $1 ORDER BY bank_id`, Currency)
	if err != nil {
		return Snapshot{}, err
	}
	if s.Balances, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Balance]); err != nil {
		return Snapshot{}, err
	}

	var extra *string
	if sel.PaymentID != "" {
		extra = &sel.PaymentID
	}
	rows, err = tx.Query(ctx, `SELECT id, external_ref, payer_bank_id, payee_bank_id, amount_minor, currency, priority,
			status, deadline_at, created_at
		FROM payments WHERE currency = $1 AND (status = ANY($2) OR id = $3) ORDER BY id LIMIT $4`,
		Currency, sel.Statuses, extra, sel.MaxPayments+1)
	if err != nil {
		return Snapshot{}, err
	}
	if s.Payments, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Payment]); err != nil {
		return Snapshot{}, err
	}
	if len(s.Payments) > sel.MaxPayments {
		return Snapshot{}, tooLarge("payments", sel.MaxPayments)
	}
	for i := range s.Payments {
		p := &s.Payments[i]
		p.CreatedAt = p.CreatedAt.UTC()
		if p.DeadlineAt != nil {
			d := p.DeadlineAt.UTC()
			p.DeadlineAt = &d
		}
	}
	return s, nil
}

// triggerStatuses: a payment that may not arrive. A SETTLED one already has,
// a REJECTED one was never going to (graph/analyses.py uses the same set).
var triggerStatuses = []string{payment.StatusDelayed, payment.StatusFailed, payment.StatusHeld, payment.StatusQueued}

// checkTrigger returns 404 if the payment does not exist and 422 if a missing
// arrival of it makes no sense.
func checkTrigger(ctx context.Context, tx pgx.Tx, id string) error {
	p, err := payment.Get(ctx, tx, id)
	if err != nil {
		return err
	}
	if !slices.Contains(triggerStatuses, p.Status) {
		return api.NewError(http.StatusUnprocessableEntity, "payment_not_analyzable",
			"only a payment that may not arrive can be analyzed; this one is "+p.Status).
			WithDetails(map[string]any{"status": p.Status, "allowed_statuses": triggerStatuses})
	}
	return nil
}

// checkBank returns 404 if the bank does not exist and 422 for the simulated
// funding source.
func checkBank(ctx context.Context, tx pgx.Tx, id string) error {
	var system bool
	err := tx.QueryRow(ctx, `SELECT is_system FROM banks WHERE id = $1`, id).Scan(&system)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.NotFound("bank_not_found", "bank not found")
	}
	if err != nil {
		return err
	}
	if system {
		return api.NewError(http.StatusUnprocessableEntity, "system_bank_not_allowed",
			"the simulated funding source never sends or receives payments")
	}
	return nil
}
