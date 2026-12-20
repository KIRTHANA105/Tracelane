// Package ledger writes and reads the simulated double-entry ledger.
//
// The database enforces the invariants (migrations 000003 and 000009):
// entries are append-only, every transaction balances, balances change only
// through entries, and SETTLEMENT / LIQUIDITY_ADJUSTMENT / COMPENSATION
// transactions have a fixed shape. This package adds the checks that need a
// clear API error (insufficient balance, already compensated) and the lock
// order: accounts are always locked in ascending id order.
package ledger

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/db"
	"github.com/clearset/backend/internal/payment"
	"github.com/jackc/pgx/v5"
)

const (
	TypeSettlement   = "SETTLEMENT"
	TypeCompensation = "COMPENSATION"
	TypeLiquidity    = "LIQUIDITY_ADJUSTMENT"

	KindParticipant   = "PARTICIPANT"
	KindFundingSource = "FUNDING_SOURCE"
)

// Types lists every ledger transaction type.
var Types = []string{TypeSettlement, TypeCompensation, TypeLiquidity}

// Entry is one side of a ledger transaction: exactly one of DebitMinor and
// CreditMinor is positive.
type Entry struct {
	ID          string `json:"id,omitempty"`
	AccountID   string `json:"account_id"`
	DebitMinor  int64  `json:"debit_minor"`
	CreditMinor int64  `json:"credit_minor"`
}

// Transaction is a stored ledger transaction with its entries.
type Transaction struct {
	ID              string    `json:"id"`
	Type            string    `json:"transaction_type"`
	PaymentID       *string   `json:"payment_id"`
	CompensatesID   *string   `json:"compensates_id"`
	CompensatedByID *string   `json:"compensated_by_id"`
	Description     *string   `json:"description"`
	CreatedAt       time.Time `json:"created_at"`
	Entries         []Entry   `json:"entries"`
}

// Posting is a ledger transaction to write.
type Posting struct {
	Type          string
	PaymentID     *string
	CompensatesID *string
	Description   *string
	Entries       []Entry
}

// Post inserts a transaction and its entries inside tx. Balances are applied
// by the database trigger; validity is checked by PostgreSQL at COMMIT.
// Callers must already hold the account locks (LockAccounts).
func Post(ctx context.Context, tx pgx.Tx, p Posting) (Transaction, error) {
	t := Transaction{Type: p.Type, PaymentID: p.PaymentID, CompensatesID: p.CompensatesID, Description: p.Description}
	err := tx.QueryRow(ctx, `INSERT INTO ledger_transactions (transaction_type, payment_id, compensates_id, description)
		VALUES ($1, $2, $3, $4) RETURNING id, created_at`, p.Type, p.PaymentID, p.CompensatesID, p.Description).
		Scan(&t.ID, &t.CreatedAt)
	if err != nil {
		return Transaction{}, fmt.Errorf("insert ledger transaction: %w", err)
	}
	for _, e := range p.Entries {
		if err := tx.QueryRow(ctx, `INSERT INTO ledger_entries (ledger_transaction_id, account_id, debit_minor, credit_minor)
			VALUES ($1, $2, $3, $4) RETURNING id`, t.ID, e.AccountID, e.DebitMinor, e.CreditMinor).Scan(&e.ID); err != nil {
			return Transaction{}, fmt.Errorf("insert ledger entry: %w", err)
		}
		t.Entries = append(t.Entries, e)
	}
	return t, nil
}

// Get returns one ledger transaction with its entries, or a 404.
func Get(ctx context.Context, q db.DBTX, id string) (Transaction, error) {
	ts, err := List(ctx, q, `t.id = $1`, []any{id})
	if err != nil {
		return Transaction{}, err
	}
	if len(ts) == 0 {
		return Transaction{}, api.NotFound("ledger_transaction_not_found", "ledger transaction not found")
	}
	return ts[0], nil
}

// List returns transactions matching where (SQL over alias t), with entries,
// newest first. The caller adds any LIMIT to where's trailing SQL.
func List(ctx context.Context, q db.DBTX, where string, args []any) ([]Transaction, error) {
	rows, err := q.Query(ctx, `SELECT t.id, t.transaction_type, t.payment_id, t.compensates_id,
			(SELECT c.id FROM ledger_transactions c WHERE c.compensates_id = t.id), t.description, t.created_at
		FROM ledger_transactions t WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	out := []Transaction{}
	index := map[string]int{}
	for rows.Next() {
		var t Transaction
		if err := rows.Scan(&t.ID, &t.Type, &t.PaymentID, &t.CompensatesID, &t.CompensatedByID, &t.Description, &t.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		t.Entries = []Entry{}
		index[t.ID] = len(out)
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	ids := make([]string, 0, len(out))
	for _, t := range out {
		ids = append(ids, t.ID)
	}
	erows, err := q.Query(ctx, `SELECT id, ledger_transaction_id, account_id, debit_minor, credit_minor
		FROM ledger_entries WHERE ledger_transaction_id = ANY($1) ORDER BY ledger_transaction_id, debit_minor DESC, id`, ids)
	if err != nil {
		return nil, err
	}
	defer erows.Close()
	for erows.Next() {
		var e Entry
		var txID string
		if err := erows.Scan(&e.ID, &txID, &e.AccountID, &e.DebitMinor, &e.CreditMinor); err != nil {
			return nil, err
		}
		i := index[txID]
		out[i].Entries = append(out[i].Entries, e)
	}
	return out, erows.Err()
}

// FundingAccountID returns the simulated funding source account for a currency.
func FundingAccountID(ctx context.Context, q db.DBTX, currency string) (string, error) {
	var id string
	err := q.QueryRow(ctx, `SELECT id FROM accounts WHERE kind = 'FUNDING_SOURCE' AND currency = $1`, currency).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("no funding source account for currency %s", currency)
	}
	return id, err
}

// LockedAccount is an account row locked FOR UPDATE in the caller's transaction.
type LockedAccount struct {
	ID, BankID, BankCode, Kind, Currency string
	Available                            int64
}

// LockAccounts locks the given accounts FOR UPDATE in ascending id order.
// Every code path that locks more than one account goes through here, so two
// transactions always request the same rows in the same order and cannot
// deadlock on each other (docs/phase3-summary.md). Missing ids are absent from the map.
func LockAccounts(ctx context.Context, tx pgx.Tx, ids ...string) (map[string]LockedAccount, error) {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	out := make(map[string]LockedAccount, len(sorted))
	// One row at a time, so the lock order is explicit rather than left to the planner.
	for _, id := range sorted {
		var a LockedAccount
		err := tx.QueryRow(ctx, `SELECT a.id, a.bank_id, b.bank_code, a.kind, a.currency, a.available_balance
			FROM accounts a JOIN banks b ON b.id = a.bank_id WHERE a.id = $1 FOR UPDATE OF a`, id).
			Scan(&a.ID, &a.BankID, &a.BankCode, &a.Kind, &a.Currency, &a.Available)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[id] = a
	}
	return out, nil
}

// MaxAmountMinor matches the payment amount cap (10^15 minor units).
const MaxAmountMinor = 1_000_000_000_000_000

// Liquidity directions.
const (
	TopUp    = "TOP_UP"
	Withdraw = "WITHDRAW"
)

// LiquidityChange is a top-up or withdrawal of simulated liquidity.
type LiquidityChange struct {
	AccountID   string
	Direction   string
	AmountMinor int64
	Reason      string
}

// AdjustLiquidity moves simulated money between a participant account and the
// funding source as one balanced LIQUIDITY_ADJUSTMENT. A withdrawal larger
// than the available balance is refused with 409 and writes nothing.
func AdjustLiquidity(ctx context.Context, tx pgx.Tx, c LiquidityChange) (Transaction, error) {
	if c.AmountMinor <= 0 || c.AmountMinor > MaxAmountMinor {
		return Transaction{}, api.Validation([]api.FieldError{{Field: "amount_minor", Message: "must be 1 to 10^15"}})
	}
	var currency string
	err := tx.QueryRow(ctx, `SELECT currency FROM accounts WHERE id = $1`, c.AccountID).Scan(&currency)
	if errors.Is(err, pgx.ErrNoRows) {
		return Transaction{}, api.NotFound("account_not_found", "account not found")
	}
	if err != nil {
		return Transaction{}, err
	}
	fund, err := FundingAccountID(ctx, tx, currency)
	if err != nil {
		return Transaction{}, err
	}
	locked, err := LockAccounts(ctx, tx, c.AccountID, fund)
	if err != nil {
		return Transaction{}, err
	}
	acc := locked[c.AccountID]
	if acc.Kind != KindParticipant {
		return Transaction{}, api.NewError(http.StatusUnprocessableEntity, "funding_source_not_adjustable",
			"liquidity is added to or withdrawn from participant accounts, not the funding source")
	}
	var entries []Entry
	switch c.Direction {
	case TopUp:
		entries = []Entry{{AccountID: fund, DebitMinor: c.AmountMinor}, {AccountID: acc.ID, CreditMinor: c.AmountMinor}}
	case Withdraw:
		if acc.Available < c.AmountMinor {
			return Transaction{}, api.NewError(http.StatusConflict, "insufficient_balance",
				fmt.Sprintf("account of %s has %d available; cannot withdraw %d", acc.BankCode, acc.Available, c.AmountMinor)).
				WithDetails(map[string]any{"available_minor": acc.Available, "requested_minor": c.AmountMinor})
		}
		entries = []Entry{{AccountID: acc.ID, DebitMinor: c.AmountMinor}, {AccountID: fund, CreditMinor: c.AmountMinor}}
	default:
		return Transaction{}, api.Validation([]api.FieldError{{Field: "direction", Message: "must be TOP_UP or WITHDRAW"}})
	}
	desc := fmt.Sprintf("%s: %s", c.Direction, c.Reason)
	return Post(ctx, tx, Posting{Type: TypeLiquidity, Description: &desc, Entries: entries})
}

// Shortfall describes one participant account that a compensation would make negative.
type Shortfall struct {
	AccountID      string `json:"account_id"`
	BankCode       string `json:"bank_code"`
	RequiredMinor  int64  `json:"required_minor"`
	AvailableMinor int64  `json:"available_minor"`
}

// Compensate writes the exact mirror of ledger transaction id (debits and
// credits swapped) as a COMPENSATION, inside tx. Rules (docs/phase3-summary.md):
//   - a COMPENSATION cannot itself be compensated (409);
//   - each transaction is compensated at most once (409);
//   - the mirror must not push any participant account below zero (409
//     compensation_insufficient_balance, nothing written). The funding source
//     is exempt: it may be negative by design.
//
// The original row is locked first, so concurrent compensations of the same
// transaction are serialised; then its accounts, in ascending id order.
func Compensate(ctx context.Context, tx pgx.Tx, id, reason, actor string) (Transaction, error) {
	var typ string
	var paymentID *string
	err := tx.QueryRow(ctx, `SELECT transaction_type, payment_id FROM ledger_transactions WHERE id = $1 FOR UPDATE`, id).
		Scan(&typ, &paymentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Transaction{}, api.NotFound("ledger_transaction_not_found", "ledger transaction not found")
	}
	if err != nil {
		return Transaction{}, err
	}
	if typ == TypeCompensation {
		return Transaction{}, api.NewError(http.StatusConflict, "cannot_compensate_compensation",
			"a compensating transaction cannot itself be compensated")
	}
	original, err := Get(ctx, tx, id)
	if err != nil {
		return Transaction{}, err
	}
	if original.CompensatedByID != nil {
		return Transaction{}, api.NewError(http.StatusConflict, "already_compensated",
			"this ledger transaction has already been compensated").
			WithDetails(map[string]any{"compensated_by_id": *original.CompensatedByID})
	}

	accountIDs := make([]string, 0, len(original.Entries))
	delta := map[string]int64{} // effect of the mirror on each account
	for _, e := range original.Entries {
		accountIDs = append(accountIDs, e.AccountID)
		delta[e.AccountID] += e.DebitMinor - e.CreditMinor
	}
	locked, err := LockAccounts(ctx, tx, accountIDs...)
	if err != nil {
		return Transaction{}, err
	}
	var short []Shortfall
	for _, accID := range slices.Sorted(maps.Keys(delta)) {
		a := locked[accID]
		if a.Kind == KindParticipant && a.Available+delta[accID] < 0 {
			short = append(short, Shortfall{AccountID: accID, BankCode: a.BankCode, RequiredMinor: -delta[accID], AvailableMinor: a.Available})
		}
	}
	if len(short) > 0 {
		s := short[0]
		return Transaction{}, api.NewError(http.StatusConflict, "compensation_insufficient_balance",
			fmt.Sprintf("reversing this transaction would make the account of %s negative: it needs %d but has %d available; add liquidity first",
				s.BankCode, s.RequiredMinor, s.AvailableMinor)).
			WithDetails(map[string]any{"accounts": short})
	}

	mirror := make([]Entry, 0, len(original.Entries))
	for _, e := range original.Entries {
		mirror = append(mirror, Entry{AccountID: e.AccountID, DebitMinor: e.CreditMinor, CreditMinor: e.DebitMinor})
	}
	comp, err := Post(ctx, tx, Posting{Type: TypeCompensation, PaymentID: paymentID, CompensatesID: &id,
		Description: &reason, Entries: mirror})
	if err != nil {
		return Transaction{}, err
	}
	// Decision 3: a reversed settlement stays SETTLED; the reversal is in its history.
	if typ == TypeSettlement && paymentID != nil {
		if err := payment.RecordSettlementReversed(ctx, tx, *paymentID, comp.ID, reason, actor); err != nil {
			return Transaction{}, err
		}
	}
	return comp, nil
}
