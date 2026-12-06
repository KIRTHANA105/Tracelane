package payment

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/audit"
	"github.com/jackc/pgx/v5"
)

const (
	// MaxAmountMinor matches the payments_amount_max DB check: far below int64
	// overflow when amounts are summed, and below 2^53 so JavaScript clients
	// never lose precision.
	MaxAmountMinor  = 1_000_000_000_000_000
	DefaultPriority = 3
)

var idempotencyKeyRe = regexp.MustCompile(`^[\x21-\x7E]{1,255}$`)

// createRequest is the wire format. Pointers distinguish "missing" from zero.
type createRequest struct {
	ExternalRef string  `json:"external_ref"`
	PayerBankID string  `json:"payer_bank_id"`
	PayeeBankID string  `json:"payee_bank_id"`
	AmountMinor *int64  `json:"amount_minor"`
	Currency    string  `json:"currency"`
	Priority    *int64  `json:"priority"`
	DeadlineAt  *string `json:"deadline_at"`
}

// NewPayment is a validated, normalised create request. Its JSON form (fixed
// field order) is what the idempotency fingerprint is computed over.
type NewPayment struct {
	ExternalRef string     `json:"external_ref"`
	PayerBankID string     `json:"payer_bank_id"`
	PayeeBankID string     `json:"payee_bank_id"`
	AmountMinor int64      `json:"amount_minor"`
	Currency    string     `json:"currency"`
	Priority    int        `json:"priority"`
	DeadlineAt  *time.Time `json:"deadline_at"`
}

// normalize validates the request shape and returns the canonical form. The
// time-dependent rule "deadline must be in the future" is checked later, only
// for new payments, so that retrying an already-created payment still replays
// after its deadline has passed.
func normalize(req createRequest) (NewPayment, error) {
	var v api.Validator
	np := NewPayment{
		ExternalRef: strings.TrimSpace(req.ExternalRef),
		PayerBankID: strings.ToLower(strings.TrimSpace(req.PayerBankID)),
		PayeeBankID: strings.ToLower(strings.TrimSpace(req.PayeeBankID)),
		Currency:    strings.ToUpper(strings.TrimSpace(req.Currency)),
		Priority:    DefaultPriority,
	}

	n := utf8.RuneCountInString(np.ExternalRef)
	v.Check(n >= 1 && n <= 100, "external_ref", "must be 1 to 100 characters")
	v.Check(!strings.ContainsFunc(np.ExternalRef, unicode.IsControl), "external_ref", "must not contain control characters")

	v.Check(api.IsUUID(np.PayerBankID), "payer_bank_id", "must be a UUID")
	v.Check(api.IsUUID(np.PayeeBankID), "payee_bank_id", "must be a UUID")
	if api.IsUUID(np.PayerBankID) && np.PayerBankID == np.PayeeBankID {
		v.Add("payee_bank_id", "must be different from payer_bank_id")
	}

	switch {
	case req.AmountMinor == nil:
		v.Add("amount_minor", "is required (integer minor units, e.g. paise)")
	case *req.AmountMinor <= 0:
		v.Add("amount_minor", "must be greater than 0")
	case *req.AmountMinor > MaxAmountMinor:
		v.Add("amount_minor", fmt.Sprintf("must not exceed %d", int64(MaxAmountMinor)))
	default:
		np.AmountMinor = *req.AmountMinor
	}

	v.Check(np.Currency == "INR", "currency", "only INR is supported")

	if req.Priority != nil {
		if *req.Priority < 1 || *req.Priority > 5 {
			v.Add("priority", "must be between 1 (lowest) and 5 (most urgent)")
		} else {
			np.Priority = int(*req.Priority)
		}
	}

	if req.DeadlineAt != nil {
		t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*req.DeadlineAt))
		if err != nil {
			v.Add("deadline_at", "must be an RFC 3339 timestamp, e.g. 2026-12-31T17:00:00+05:30")
		} else {
			t = t.UTC().Truncate(time.Microsecond) // PostgreSQL precision
			np.DeadlineAt = &t
		}
	}
	return np, v.Err()
}

// fingerprint is the SHA-256 of method, path and the normalised request.
func fingerprint(method, path string, np NewPayment) string {
	body, _ := json.Marshal(np)
	sum := sha256.Sum256([]byte(method + " " + path + "\n" + string(body)))
	return hex.EncodeToString(sum[:])
}

// Rejection reason codes for valid requests that fail a business rule.
const (
	ReasonPayerNotActive = "PAYER_BANK_NOT_ACTIVE"
	ReasonPayeeNotActive = "PAYEE_BANK_NOT_ACTIVE"
	ReasonNoPayerAccount = "NO_PAYER_ACCOUNT"
	ReasonNoPayeeAccount = "NO_PAYEE_ACCOUNT"
)

type bankInfo struct {
	code, status string
	system       bool
}

// create runs the whole creation in one DB transaction. See docs/phase2-plan.md.
func create(ctx context.Context, tx pgx.Tx, key, hash string, np NewPayment, now time.Time) (Payment, bool, error) {
	// 1. Claim the idempotency key. A concurrent request with the same key
	//    blocks here until this transaction commits or rolls back.
	tag, err := tx.Exec(ctx, `INSERT INTO idempotency_keys (key, request_hash) VALUES ($1, $2)
		ON CONFLICT (key) DO NOTHING`, key, hash)
	if err != nil {
		return Payment{}, false, err
	}
	if tag.RowsAffected() == 0 {
		var storedHash string
		var ref *string
		if err := tx.QueryRow(ctx, `SELECT request_hash, response_reference FROM idempotency_keys WHERE key = $1`,
			key).Scan(&storedHash, &ref); err != nil {
			return Payment{}, false, err
		}
		if storedHash != hash {
			return Payment{}, false, api.NewError(http.StatusUnprocessableEntity, "idempotency_key_reused",
				"this Idempotency-Key was already used with a different request")
		}
		if ref == nil {
			// Keys are only committed together with their payment, so this is a bug.
			return Payment{}, false, fmt.Errorf("idempotency key %q has no response reference", key)
		}
		p, err := Get(ctx, tx, *ref)
		return p, true, err
	}

	// 2. Time-dependent validation, for new payments only.
	if np.DeadlineAt != nil && !np.DeadlineAt.After(now) {
		return Payment{}, false, api.Validation([]api.FieldError{{Field: "deadline_at", Message: "must be in the future"}})
	}

	// 3. Banks must exist. FOR SHARE blocks a concurrent status change until we commit.
	banks := map[string]bankInfo{}
	rows, err := tx.Query(ctx, `SELECT id, bank_code, status, is_system FROM banks WHERE id = ANY($1) ORDER BY id FOR SHARE`,
		[]string{np.PayerBankID, np.PayeeBankID})
	if err != nil {
		return Payment{}, false, err
	}
	for rows.Next() {
		var id string
		var b bankInfo
		if err := rows.Scan(&id, &b.code, &b.status, &b.system); err != nil {
			rows.Close()
			return Payment{}, false, err
		}
		banks[id] = b
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Payment{}, false, err
	}
	var missing []api.FieldError
	if _, ok := banks[np.PayerBankID]; !ok {
		missing = append(missing, api.FieldError{Field: "payer_bank_id", Message: "bank does not exist"})
	}
	if _, ok := banks[np.PayeeBankID]; !ok {
		missing = append(missing, api.FieldError{Field: "payee_bank_id", Message: "bank does not exist"})
	}
	if len(missing) > 0 {
		return Payment{}, false, &api.Error{Status: http.StatusUnprocessableEntity, Code: "bank_not_found",
			Message: "a referenced bank does not exist", Fields: missing}
	}
	var system []api.FieldError
	if banks[np.PayerBankID].system {
		system = append(system, api.FieldError{Field: "payer_bank_id", Message: "is the simulated funding source"})
	}
	if banks[np.PayeeBankID].system {
		system = append(system, api.FieldError{Field: "payee_bank_id", Message: "is the simulated funding source"})
	}
	if len(system) > 0 {
		return Payment{}, false, &api.Error{Status: http.StatusUnprocessableEntity, Code: "system_bank_not_allowed",
			Message: "the simulated funding source bank cannot send or receive payments", Fields: system}
	}

	// 4. Insert at RECEIVED. Duplicate (payer, external_ref) -> 409. A concurrent
	//    insert of the same pair waits here for the other transaction.
	var id string
	err = tx.QueryRow(ctx, `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency, priority, deadline_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT ON CONSTRAINT payments_payer_external_ref_key DO NOTHING RETURNING id`,
		np.ExternalRef, np.PayerBankID, np.PayeeBankID, np.AmountMinor, np.Currency, np.Priority, np.DeadlineAt).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		var existing string
		if err := tx.QueryRow(ctx, `SELECT id FROM payments WHERE payer_bank_id = $1 AND external_ref = $2`,
			np.PayerBankID, np.ExternalRef).Scan(&existing); err != nil {
			return Payment{}, false, err
		}
		return Payment{}, false, api.NewError(http.StatusConflict, "duplicate_payment",
			"this payer bank already submitted a payment with this external_ref").
			WithDetails(map[string]any{"existing_payment_id": existing})
	}
	if err != nil {
		return Payment{}, false, err
	}
	p, err := Get(ctx, tx, id)
	if err != nil {
		return Payment{}, false, err
	}
	if err := audit.Record(ctx, tx, audit.Event{Actor: audit.ActorUnauthenticated, Action: auditCreated,
		EntityType: auditEntity, EntityID: id, After: p}); err != nil {
		return Payment{}, false, err
	}

	// 5. Business rules: RECEIVED -> VALIDATED -> QUEUED, or RECEIVED -> REJECTED.
	reason, err := rejectionReason(ctx, tx, np, banks)
	if err != nil {
		return Payment{}, false, err
	}
	if reason != "" {
		p, err = Transition(ctx, tx, id, StatusReceived, StatusRejected, &reason, TriggerCreateValidation, audit.ActorUnauthenticated)
	} else {
		if _, err = Transition(ctx, tx, id, StatusReceived, StatusValidated, nil, TriggerCreateValidation, audit.ActorUnauthenticated); err == nil {
			p, err = Transition(ctx, tx, id, StatusValidated, StatusQueued, nil, TriggerCreateEnqueue, audit.ActorUnauthenticated)
		}
	}
	if err != nil {
		return Payment{}, false, err
	}

	// 6. Link the key to the payment; both commit together.
	if _, err := tx.Exec(ctx, `UPDATE idempotency_keys SET response_reference = $2 WHERE key = $1`, key, id); err != nil {
		return Payment{}, false, err
	}
	return p, false, nil
}

// rejectionReason returns "" if the payment may be queued, or "CODE: explanation".
// Checks run in a fixed order so the reported reason is deterministic.
func rejectionReason(ctx context.Context, tx pgx.Tx, np NewPayment, banks map[string]bankInfo) (string, error) {
	payer, payee := banks[np.PayerBankID], banks[np.PayeeBankID]
	if payer.status != "ACTIVE" {
		return fmt.Sprintf("%s: payer bank %s is %s", ReasonPayerNotActive, payer.code, payer.status), nil
	}
	if payee.status != "ACTIVE" {
		return fmt.Sprintf("%s: payee bank %s is %s", ReasonPayeeNotActive, payee.code, payee.status), nil
	}
	has := map[string]bool{}
	rows, err := tx.Query(ctx, `SELECT bank_id FROM accounts WHERE bank_id = ANY($1) AND currency = $2`,
		[]string{np.PayerBankID, np.PayeeBankID}, np.Currency)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", err
		}
		has[id] = true
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if !has[np.PayerBankID] {
		return fmt.Sprintf("%s: payer bank %s has no %s account", ReasonNoPayerAccount, payer.code, np.Currency), nil
	}
	if !has[np.PayeeBankID] {
		return fmt.Sprintf("%s: payee bank %s has no %s account", ReasonNoPayeeAccount, payee.code, np.Currency), nil
	}
	return "", nil
}
