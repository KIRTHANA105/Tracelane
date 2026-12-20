package tests

// Phase 3 step 3: settlement executor behaviour (single-threaded).
// L7, L8, L16, L18 (§3b) and L10a with a real onward payment. docs/phase3-summary.md.

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/clearset/backend/internal/settlement"
	"github.com/jackc/pgx/v5/pgxpool"
)

func settleOnce(t *testing.T, pool *pgxpool.Pool, batch, pid string) settlement.Attempt {
	t.Helper()
	a, err := settlement.SettleOne(context.Background(), pool, settlement.Request{BatchID: batch, PaymentID: pid, PassNo: 1})
	if err != nil {
		t.Fatalf("SettleOne: %v", err)
	}
	return a
}

func paymentStatus(t *testing.T, pool *pgxpool.Pool, id string) (status, reason string) {
	t.Helper()
	var r *string
	if err := pool.QueryRow(context.Background(), `SELECT status, status_reason FROM payments WHERE id = $1`, id).Scan(&status, &r); err != nil {
		t.Fatal(err)
	}
	if r != nil {
		reason = *r
	}
	return status, reason
}

func setBankStatus(t *testing.T, pool *pgxpool.Pool, bankID, status string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `UPDATE banks SET status = $2 WHERE id = $1`, bankID, status); err != nil {
		t.Fatal(err)
	}
}

func TestSettlementExecutor(t *testing.T) {
	pool := migratedPool(t)
	c := newAPI(t)

	t.Run("L7 settles with exactly a payer debit and a payee credit", func(t *testing.T) {
		payer, payerAcc := simBank(t, pool, 30_000)
		payee, payeeAcc := simBank(t, pool, 0)
		batch := newBatch(t, pool)
		pid := queuedPayment(t, pool, payer, payee, 12_345)
		a := settleOnce(t, pool, batch, pid)
		if a.Result != "SETTLED" || a.Reason != nil || a.AttemptNo != 1 || a.PassNo != 1 {
			t.Fatalf("attempt %+v", a)
		}
		if s, _ := paymentStatus(t, pool, pid); s != "SETTLED" {
			t.Fatalf("status %s", s)
		}
		var debitAcc, creditAcc string
		var debit, credit int64
		if err := pool.QueryRow(context.Background(), `SELECT
				max(e.account_id::text) FILTER (WHERE e.debit_minor > 0), max(e.debit_minor),
				max(e.account_id::text) FILTER (WHERE e.credit_minor > 0), max(e.credit_minor)
			FROM ledger_entries e JOIN ledger_transactions t ON t.id = e.ledger_transaction_id
			WHERE t.payment_id = $1 AND t.transaction_type = 'SETTLEMENT'`, pid).Scan(&debitAcc, &debit, &creditAcc, &credit); err != nil {
			t.Fatal(err)
		}
		if debitAcc != payerAcc || creditAcc != payeeAcc || debit != 12_345 || credit != 12_345 {
			t.Fatalf("legs: debit %s %d, credit %s %d", debitAcc, debit, creditAcc, credit)
		}
		if a, b := balance(t, pool, payerAcc), balance(t, pool, payeeAcc); a != 17_655 || b != 12_345 {
			t.Fatalf("balances %d / %d", a, b)
		}
		// History: QUEUED -> SETTLED by the settlement engine.
		h := c.mustStatus(c.do("GET", "/api/v1/payments/"+pid+"/history", nil, nil), 200)
		ev := h.Body["events"].([]any)
		last := ev[len(ev)-1].(map[string]any)
		if last["from_status"] != "QUEUED" || last["to_status"] != "SETTLED" || last["actor"] != settlement.Actor || last["trigger"] != "SETTLEMENT_ATTEMPT" {
			t.Fatalf("last history event %v", last)
		}
	})

	t.Run("L8 insufficient liquidity: DELAYED with reason, no money moves", func(t *testing.T) {
		payer, payerAcc := simBank(t, pool, 4_000)
		payee, payeeAcc := simBank(t, pool, 0)
		batch := newBatch(t, pool)
		pid := queuedPayment(t, pool, payer, payee, 10_000)
		ledgerBefore := countRows(t, pool, `SELECT count(*) FROM ledger_entries WHERE account_id IN ($1, $2)`, payerAcc, payeeAcc)
		a := settleOnce(t, pool, batch, pid)
		if a.Result != "QUEUED" || a.Reason == nil || !strings.HasPrefix(*a.Reason, "INSUFFICIENT_LIQUIDITY: payer ") ||
			!strings.HasSuffix(*a.Reason, "needs 10000, available 4000") {
			t.Fatalf("attempt %+v reason %v", a, deref(a.Reason))
		}
		s, r := paymentStatus(t, pool, pid)
		if s != "DELAYED" || !strings.HasPrefix(r, "INSUFFICIENT_LIQUIDITY: payer ") || !strings.HasSuffix(r, "needs 10000") {
			t.Fatalf("payment %s %q", s, r)
		}
		if n := countRows(t, pool, `SELECT count(*) FROM ledger_entries WHERE account_id IN ($1, $2)`, payerAcc, payeeAcc); n != ledgerBefore {
			t.Fatal("ledger entries were written for an unsettled payment")
		}
		if a, b := balance(t, pool, payerAcc), balance(t, pool, payeeAcc); a != 4_000 || b != 0 {
			t.Fatalf("balances changed: %d / %d", a, b)
		}
		t.Logf("payment reason: %q; attempt reason: %q", r, *a.Reason)
	})

	t.Run("L8 inactive payee bank: DELAYED with PAYEE_BANK_NOT_ACTIVE", func(t *testing.T) {
		payer, _ := simBank(t, pool, 50_000)
		payee, _ := simBank(t, pool, 0)
		batch := newBatch(t, pool)
		pid := queuedPayment(t, pool, payer, payee, 1_000)
		setBankStatus(t, pool, payee, "OFFLINE")
		a := settleOnce(t, pool, batch, pid)
		if _, r := paymentStatus(t, pool, pid); a.Result != "QUEUED" || !strings.HasPrefix(r, "PAYEE_BANK_NOT_ACTIVE: ") || !strings.HasSuffix(r, " is OFFLINE") {
			t.Fatalf("attempt %+v, reason %q", a, r)
		}
	})

	// Approval item (b): the cause changes while DELAYED -> reason update + history, no transition.
	t.Run("L18 reason change on a DELAYED payment, as it appears in history", func(t *testing.T) {
		payer, payerAcc := simBank(t, pool, 0)
		payee, _ := simBank(t, pool, 0)
		batch := newBatch(t, pool)
		pid := queuedPayment(t, pool, payer, payee, 5_000)

		settleOnce(t, pool, batch, pid) // 1: QUEUED -> DELAYED, liquidity
		setBankStatus(t, pool, payer, "PAUSED")
		settleOnce(t, pool, batch, pid) // 2: still DELAYED, cause is now the paused bank
		settleOnce(t, pool, batch, pid) // 3: same cause again: no new history row

		h := c.mustStatus(c.do("GET", "/api/v1/payments/"+pid+"/history", nil, nil), 200)
		events := h.Body["events"].([]any)
		var reasonChanges []map[string]any
		for _, e := range events {
			if m := e.(map[string]any); m["action"] == "STATUS_REASON_CHANGED" {
				reasonChanges = append(reasonChanges, m)
			}
		}
		if len(reasonChanges) != 1 {
			t.Fatalf("want exactly 1 STATUS_REASON_CHANGED, got %d: %v", len(reasonChanges), events)
		}
		rc := reasonChanges[0]
		if rc["from_status"] != "DELAYED" || rc["to_status"] != "DELAYED" || rc["trigger"] != "SETTLEMENT_ATTEMPT" ||
			!strings.HasPrefix(rc["status_reason"].(string), "PAYER_BANK_NOT_ACTIVE: ") || rc["actor"] != settlement.Actor {
			t.Fatalf("reason-change event %v", rc)
		}
		t.Logf("history event: action=%v from=%v to=%v trigger=%v reason=%q", rc["action"], rc["from_status"], rc["to_status"], rc["trigger"], rc["status_reason"])
		if nums := attemptNumbers(t, pool, pid); len(nums) != 3 {
			t.Fatalf("attempts %v, want 3", nums)
		}

		// Cause resolved: bank active again and funded -> DELAYED -> SETTLED.
		setBankStatus(t, pool, payer, "ACTIVE")
		topUp(t, pool, payerAcc, 5_000)
		if a := settleOnce(t, pool, batch, pid); a.Result != "SETTLED" || a.AttemptNo != 4 {
			t.Fatalf("attempt %+v", a)
		}
		if s, r := paymentStatus(t, pool, pid); s != "SETTLED" || r != "" {
			t.Fatalf("payment %s %q", s, r)
		}
	})

	t.Run("L16 a payment held after it was queued is SKIPPED, no money moves", func(t *testing.T) {
		payer, payerAcc := simBank(t, pool, 50_000)
		payee, _ := simBank(t, pool, 0)
		batch := newBatch(t, pool)
		pid := queuedPayment(t, pool, payer, payee, 1_000)
		c.mustStatus(c.do("POST", "/api/v1/payments/"+pid+"/actions", map[string]any{"action": "HOLD", "reason": "simulated review"}, nil), 200)
		a := settleOnce(t, pool, batch, pid)
		if a.Result != "SKIPPED" || deref(a.Reason) != "PAYMENT_NOT_ELIGIBLE: status HELD" {
			t.Fatalf("attempt %+v reason %q", a, deref(a.Reason))
		}
		if s, _ := paymentStatus(t, pool, pid); s != "HELD" {
			t.Fatalf("status %s", s)
		}
		if b := balance(t, pool, payerAcc); b != 50_000 {
			t.Fatalf("payer balance %d", b)
		}
	})

	// Approval item (a) with real settlements: A->B settles, B pays C onwards, A->B cannot be reversed.
	t.Run("L10a reversal refused after the payee paid the money onwards", func(t *testing.T) {
		a, aAcc := simBank(t, pool, 10_000)
		b, bAcc := simBank(t, pool, 0)
		cBank, _ := simBank(t, pool, 0)
		batch := newBatch(t, pool)
		ab := queuedPayment(t, pool, a, b, 10_000)
		bc := queuedPayment(t, pool, b, cBank, 10_000)
		settleOnce(t, pool, batch, ab)
		settleOnce(t, pool, batch, bc)
		if bal := balance(t, pool, bAcc); bal != 0 {
			t.Fatalf("B balance %d, want 0", bal)
		}
		var settleTx string
		if err := pool.QueryRow(context.Background(), `SELECT id FROM ledger_transactions WHERE payment_id = $1 AND transaction_type = 'SETTLEMENT'`, ab).Scan(&settleTx); err != nil {
			t.Fatal(err)
		}
		_, err := compensate(pool, settleTx)
		e := apiErr(t, err, http.StatusConflict, "compensation_insufficient_balance")
		t.Logf("409 %s: %s", e.Code, e.Message)
		if bal := balance(t, pool, aAcc); bal != 0 {
			t.Fatalf("A balance changed to %d", bal)
		}
		assertLedgerConsistent(t, pool)
	})
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}
