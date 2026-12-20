package payment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/audit"
	"github.com/clearset/backend/internal/db"
	"github.com/jackc/pgx/v5"
)

type Payment struct {
	ID           string     `json:"id"`
	ExternalRef  string     `json:"external_ref"`
	PayerBankID  string     `json:"payer_bank_id"`
	PayeeBankID  string     `json:"payee_bank_id"`
	AmountMinor  int64      `json:"amount_minor"`
	Currency     string     `json:"currency"`
	Priority     int        `json:"priority"`
	DeadlineAt   *time.Time `json:"deadline_at"`
	Status       string     `json:"status"`
	StatusReason *string    `json:"status_reason"`
	// Reversed is derived from the ledger: true when the payment's settlement
	// was corrected by a compensating transaction. The status stays SETTLED.
	Reversed  bool      `json:"reversed"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

const columns = `id, external_ref, payer_bank_id, payee_bank_id, amount_minor, currency, priority,
	deadline_at, status, status_reason,
	EXISTS (SELECT 1 FROM ledger_transactions lt WHERE lt.payment_id = payments.id AND lt.transaction_type = 'COMPENSATION'),
	created_at, updated_at`

// Columns is the SELECT list for Payment over table payments (unaliased);
// pair it with Scan. Used by other packages that list payments.
const Columns = columns

// Scan reads one row selected with Columns.
func Scan(row pgx.Row) (Payment, error) { return scan(row) }

func scan(row pgx.Row) (Payment, error) {
	var p Payment
	err := row.Scan(&p.ID, &p.ExternalRef, &p.PayerBankID, &p.PayeeBankID, &p.AmountMinor, &p.Currency,
		&p.Priority, &p.DeadlineAt, &p.Status, &p.StatusReason, &p.Reversed, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

// Get returns one payment or a 404.
func Get(ctx context.Context, q db.DBTX, id string) (Payment, error) {
	p, err := scan(q.QueryRow(ctx, `SELECT `+columns+` FROM payments WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Payment{}, api.NotFound("payment_not_found", "payment not found")
	}
	return p, err
}

// GetForUpdate reads a payment and locks its row until the caller's
// transaction ends (settlement: one settler per payment).
//
// FOR NO KEY UPDATE, not FOR UPDATE: it still conflicts with itself (and with
// any UPDATE of the row), so settlers of one payment queue up, but it does not
// block the FOR KEY SHARE lock that inserting a child row (an attempt or a
// history row, which reference payments) takes. Settlement never changes the
// payment's key. This lets the batch runner record "lock busy" for a payment
// while another transaction holds the payment lock (review finding M1).
func GetForUpdate(ctx context.Context, tx pgx.Tx, id string) (Payment, error) {
	p, err := scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM payments WHERE id = $1 FOR NO KEY UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Payment{}, api.NotFound("payment_not_found", "payment not found")
	}
	return p, err
}

// Audit entity type and actions for payments.
const (
	auditEntity        = "payment"
	auditCreated       = "PAYMENT_CREATED"
	auditStatusChanged = "STATUS_CHANGED"
	// auditReasonChanged: a DELAYED payment's reason changed, status unchanged (docs/phase3-summary.md).
	auditReasonChanged = "STATUS_REASON_CHANGED"
	// auditSettlementReversed: the settlement was corrected by a compensating
	// ledger transaction; the payment stays SETTLED (decision 3).
	auditSettlementReversed = "SETTLEMENT_REVERSED"
)

// Triggers recorded in history explain what caused a status change.
const (
	TriggerCreateValidation = "CREATE_VALIDATION"
	TriggerCreateEnqueue    = "CREATE_ENQUEUE"
	TriggerOperatorAction   = "OPERATOR_ACTION"
	TriggerSettlement       = "SETTLEMENT_ATTEMPT"
	TriggerCompensation     = "LEDGER_COMPENSATION"
)

type statusSnapshot struct {
	Status       string  `json:"status"`
	StatusReason *string `json:"status_reason"`
	Trigger      string  `json:"trigger,omitempty"`
	Note         string  `json:"note,omitempty"`
}

// Transition is the ONLY code path that changes a payment's status. Within the
// caller's transaction it: checks the graph, applies a conditional UPDATE that
// succeeds only if the status is still `from` (so two concurrent changes
// cannot both apply), and writes the history row. If the caller's
// transaction rolls back, the status change and its history roll back together.
func Transition(ctx context.Context, tx pgx.Tx, id, from, to string, reason *string, trigger, actor string) (Payment, error) {
	if !CanTransition(from, to) {
		return Payment{}, api.NewError(http.StatusConflict, "transition_not_allowed",
			fmt.Sprintf("a payment cannot move from %s to %s", from, to)).
			WithDetails(map[string]any{"from": from, "to": to})
	}
	var prevReason *string
	err := tx.QueryRow(ctx, `SELECT status_reason FROM payments WHERE id = $1`, id).Scan(&prevReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return Payment{}, api.NotFound("payment_not_found", "payment not found")
	}
	if err != nil {
		return Payment{}, err
	}
	p, err := scan(tx.QueryRow(ctx, `UPDATE payments SET status = $3, status_reason = $4
		WHERE id = $1 AND status = $2 RETURNING `+columns, id, from, to, reason))
	if errors.Is(err, pgx.ErrNoRows) {
		return Payment{}, api.NewError(http.StatusConflict, "stale_status",
			fmt.Sprintf("the payment is no longer %s; it was changed by another request", from)).
			WithDetails(map[string]any{"expected_status": from})
	}
	if err != nil {
		return Payment{}, err
	}
	err = audit.Record(ctx, tx, audit.Event{
		Actor: actor, Action: auditStatusChanged, EntityType: auditEntity, EntityID: id,
		Before: statusSnapshot{Status: from, StatusReason: prevReason},
		After:  statusSnapshot{Status: to, StatusReason: reason, Trigger: trigger},
	})
	return p, err
}

// HistoryEvent is one entry of a payment's history, oldest first.
type HistoryEvent struct {
	Seq          int64     `json:"seq"`
	Action       string    `json:"action"`
	Actor        string    `json:"actor"`
	FromStatus   *string   `json:"from_status"`
	ToStatus     string    `json:"to_status"`
	StatusReason *string   `json:"status_reason"`
	Trigger      *string   `json:"trigger"`
	Note         *string   `json:"note"`
	At           time.Time `json:"at"`
}

// History returns the status history of a payment (404 if it does not exist).
func History(ctx context.Context, q db.DBTX, id string) ([]HistoryEvent, error) {
	if _, err := Get(ctx, q, id); err != nil {
		return nil, err
	}
	entries, err := audit.ListForEntity(ctx, q, auditEntity, id)
	if err != nil {
		return nil, err
	}
	out := make([]HistoryEvent, 0, len(entries))
	for _, e := range entries {
		ev := HistoryEvent{Seq: e.Seq, Action: e.Action, Actor: e.Actor, At: e.CreatedAt}
		var after statusSnapshot
		if err := json.Unmarshal(e.After, &after); err != nil {
			return nil, fmt.Errorf("history seq %d: %w", e.Seq, err)
		}
		ev.ToStatus, ev.StatusReason = after.Status, after.StatusReason
		if after.Trigger != "" {
			t := after.Trigger
			ev.Trigger = &t
		}
		if after.Note != "" {
			n := after.Note
			ev.Note = &n
		}
		if e.Action != auditCreated {
			var before statusSnapshot
			if err := json.Unmarshal(e.Before, &before); err != nil {
				return nil, fmt.Errorf("history seq %d: %w", e.Seq, err)
			}
			ev.FromStatus = &before.Status
		}
		out = append(out, ev)
	}
	return out, nil
}

// RecordSettlementReversed writes the history row for a settlement corrected
// by compensating ledger transaction compensationID. The status stays SETTLED.
func RecordSettlementReversed(ctx context.Context, tx pgx.Tx, id, compensationID, reason, actor string) error {
	snap := statusSnapshot{Status: StatusSettled}
	return audit.Record(ctx, tx, audit.Event{
		Actor: actor, Action: auditSettlementReversed, EntityType: auditEntity, EntityID: id,
		Before: snap,
		After: statusSnapshot{Status: StatusSettled, Trigger: TriggerCompensation,
			Note: fmt.Sprintf("settlement reversed by ledger transaction %s: %s", compensationID, reason)},
	})
}

// UpdateReason changes the reason of a DELAYED payment without changing its
// status (docs/phase3-summary.md). The status graph has no DELAYED -> DELAYED
// edge and none is needed: this is not a transition. It writes a
// STATUS_REASON_CHANGED history row in the same transaction, and does nothing
// (changed=false) when the reason is already the same, so repeated failures
// for the same cause do not flood the history. The database allows
// reason-only changes only while DELAYED (constraint payments_reason_change).
func UpdateReason(ctx context.Context, tx pgx.Tx, id, reason, trigger, actor string) (changed bool, err error) {
	var status string
	var prev *string
	err = tx.QueryRow(ctx, `SELECT status, status_reason FROM payments WHERE id = $1`, id).Scan(&status, &prev)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, api.NotFound("payment_not_found", "payment not found")
	}
	if err != nil {
		return false, err
	}
	if status != StatusDelayed {
		return false, api.NewError(http.StatusConflict, "transition_not_allowed",
			fmt.Sprintf("only a DELAYED payment's reason can change without a status change (status is %s)", status))
	}
	if prev != nil && *prev == reason {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE payments SET status_reason = $2 WHERE id = $1 AND status = 'DELAYED'`, id, reason)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, api.NewError(http.StatusConflict, "stale_status", "the payment is no longer DELAYED")
	}
	return true, audit.Record(ctx, tx, audit.Event{
		Actor: actor, Action: auditReasonChanged, EntityType: auditEntity, EntityID: id,
		Before: statusSnapshot{Status: StatusDelayed, StatusReason: prev},
		After:  statusSnapshot{Status: StatusDelayed, StatusReason: &reason, Trigger: trigger},
	})
}
