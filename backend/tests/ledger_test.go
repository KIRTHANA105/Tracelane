package tests

// Phase 3 step 1: ledger core. Invariants L2, L3, L7, L10, L10a, L11, L18 (DB part)
// and the system funding bank. See docs/phase3-summary.md.

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/audit"
	"github.com/clearset/backend/internal/db"
	"github.com/clearset/backend/internal/ledger"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ---- helpers -------------------------------------------------------------------

func fundingAccount(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	id, err := ledger.FundingAccountID(context.Background(), pool, "INR")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func adjust(pool *pgxpool.Pool, accountID, direction string, amount int64) (ledger.Transaction, error) {
	var out ledger.Transaction
	err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		out, err = ledger.AdjustLiquidity(context.Background(), tx, ledger.LiquidityChange{
			AccountID: accountID, Direction: direction, AmountMinor: amount, Reason: "simulated test liquidity"})
		return err
	})
	return out, err
}

func topUp(t *testing.T, pool *pgxpool.Pool, accountID string, amount int64) ledger.Transaction {
	t.Helper()
	tx, err := adjust(pool, accountID, ledger.TopUp, amount)
	if err != nil {
		t.Fatalf("top up %d: %v", amount, err)
	}
	return tx
}

func compensate(pool *pgxpool.Pool, id string) (ledger.Transaction, error) {
	var out ledger.Transaction
	err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		out, err = ledger.Compensate(context.Background(), tx, id, "simulated correction", audit.ActorUnauthenticated)
		return err
	})
	return out, err
}

func balance(t *testing.T, pool *pgxpool.Pool, accountID string) int64 {
	t.Helper()
	var b int64
	if err := pool.QueryRow(context.Background(), `SELECT available_balance FROM accounts WHERE id = $1`, accountID).Scan(&b); err != nil {
		t.Fatal(err)
	}
	return b
}

func countRows(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// apiErr asserts err is an *api.Error with the given status and code.
func apiErr(t *testing.T, err error, status int, code string) *api.Error {
	t.Helper()
	var e *api.Error
	if !errors.As(err, &e) || e.Status != status || e.Code != code {
		t.Fatalf("want %d %s, got %v", status, code, err)
	}
	return e
}

// assertLedgerConsistent checks L1, L2, L3 and L17 over the whole test database.
func assertLedgerConsistent(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	checks := map[string]string{
		"L1 unbalanced ledger transactions": `SELECT count(*) FROM (SELECT t.id FROM ledger_transactions t
			LEFT JOIN ledger_entries e ON e.ledger_transaction_id = t.id GROUP BY t.id
			HAVING count(e.id) < 2 OR sum(e.debit_minor) <> sum(e.credit_minor)) x`,
		"L2 balances that differ from their ledger history": `SELECT count(*) FROM accounts a
			WHERE a.available_balance <> COALESCE((SELECT sum(e.credit_minor - e.debit_minor) FROM ledger_entries e WHERE e.account_id = a.id), 0)`,
		"L3 currencies whose balances do not sum to 0": `SELECT count(*) FROM (SELECT currency FROM accounts GROUP BY currency HAVING sum(available_balance) <> 0) x`,
		"L4 negative participant balances":             `SELECT count(*) FROM accounts WHERE kind = 'PARTICIPANT' AND available_balance < 0`,
		"L17 SETTLED payments without a SETTLEMENT":    `SELECT count(*) FROM payments p WHERE p.status = 'SETTLED' AND NOT EXISTS (SELECT 1 FROM ledger_transactions t WHERE t.payment_id = p.id AND t.transaction_type = 'SETTLEMENT')`,
		"L17 SETTLEMENTs whose payment is not SETTLED": `SELECT count(*) FROM ledger_transactions t JOIN payments p ON p.id = t.payment_id
			WHERE t.transaction_type = 'SETTLEMENT' AND p.status <> 'SETTLED'`,
	}
	for name, sql := range checks {
		if n := countRows(t, pool, sql); n != 0 {
			t.Errorf("%s: %d", name, n)
		}
	}
}

// legacyCarryOver: called by TestMigrationsAndInvariants on an empty schema.
// Writes a balance directly at version 8, then proves migration 9 records an
// opening ledger transaction for it, and that down/up with data still works.
func legacyCarryOver(t *testing.T, dsn string, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	if err := db.MigrateTo(dsn, 8); err != nil {
		t.Fatalf("migrate to 8: %v", err)
	}
	var acc string
	if err := pool.QueryRow(ctx, `WITH b AS (INSERT INTO banks (bank_code, name) VALUES ('LEGACY01', 'Simulated Legacy Bank') RETURNING id)
		INSERT INTO accounts (bank_id, currency, available_balance) SELECT id, 'INR', 700 FROM b RETURNING id`).Scan(&acc); err != nil {
		t.Fatal(err)
	}
	for round := 1; round <= 2; round++ { // 8 -> 9, then 9 -> 8 -> 9 with data present
		if round == 2 {
			if err := db.MigrateTo(dsn, 8); err != nil {
				t.Fatalf("round 2 migrate down to 8: %v", err)
			}
		}
		if err := db.MigrateTo(dsn, 9); err != nil {
			t.Fatalf("round %d migrate to 9: %v", round, err)
		}
		if b := balance(t, pool, acc); b != 700 {
			t.Fatalf("round %d: legacy balance = %d, want 700 (unchanged)", round, b)
		}
		if n := countRows(t, pool, `SELECT count(*) FROM ledger_transactions WHERE transaction_type = 'LIQUIDITY_ADJUSTMENT'`); n != 1 {
			t.Fatalf("round %d: %d opening transactions, want exactly 1", round, n)
		}
		if b := balance(t, pool, fundingAccount(t, pool)); b != -700 {
			t.Fatalf("round %d: funding balance = %d, want -700", round, b)
		}
		assertLedgerConsistent(t, pool)
	}
	if err := db.MigrateDown(dsn); err != nil {
		t.Fatalf("migrate down after carry-over: %v", err)
	}
}

// ---- tests ---------------------------------------------------------------------

func TestLedgerCore(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	fund := fundingAccount(t, pool)

	t.Run("funding source is a system bank with one INR account", func(t *testing.T) {
		var code, kind string
		var system bool
		if err := pool.QueryRow(ctx, `SELECT b.bank_code, b.is_system, a.kind FROM accounts a JOIN banks b ON b.id = a.bank_id WHERE a.id = $1`,
			fund).Scan(&code, &system, &kind); err != nil {
			t.Fatal(err)
		}
		if code != "SIMFUND" || !system || kind != "FUNDING_SOURCE" {
			t.Fatalf("got %s system=%v kind=%s", code, system, kind)
		}
	})

	t.Run("L2 accounts must open at zero", func(t *testing.T) {
		var bankID string
		if err := pool.QueryRow(ctx, `INSERT INTO banks (bank_code, name) VALUES ($1, 'Simulated Bank') RETURNING id`, uniqueBankCode()).Scan(&bankID); err != nil {
			t.Fatal(err)
		}
		expectConstraint(t, pool, "accounts_opening_balance_zero", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO accounts (bank_id, currency, available_balance) VALUES ($1, 'INR', 1)`, bankID)
			return err
		})
	})

	t.Run("L2 account identity is immutable", func(t *testing.T) {
		f := newFixture(t, pool)
		expectConstraint(t, pool, "accounts_immutable_fields", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE accounts SET kind = 'FUNDING_SOURCE' WHERE id = $1`, f.payerAccount)
			return err
		})
	})

	t.Run("system bank rules in the database", func(t *testing.T) {
		f := newFixture(t, pool)
		var sys string
		if err := pool.QueryRow(ctx, `SELECT id FROM banks WHERE bank_code = 'SIMFUND'`).Scan(&sys); err != nil {
			t.Fatal(err)
		}
		cases := []struct{ constraint, sql string }{
			{"banks_system_immutable", `UPDATE banks SET status = 'PAUSED' WHERE id = '` + sys + `'`},
			{"banks_system_immutable", `INSERT INTO banks (bank_code, name, is_system) VALUES ('SYS2X', 'Second system bank', true)`},
			{"payments_no_system_bank", `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency) VALUES ('sys-1', '` + sys + `', '` + f.payeeBank + `', 100, 'INR')`},
			{"accounts_kind_matches_bank", `INSERT INTO accounts (bank_id, currency) VALUES ('` + sys + `', 'USD')`},
			{"accounts_kind_matches_bank", `INSERT INTO accounts (bank_id, currency, kind) VALUES ('` + f.payerBank + `', 'EUR', 'FUNDING_SOURCE')`},
		}
		for _, c := range cases {
			expectConstraint(t, pool, c.constraint, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, c.sql)
				return err
			})
		}
	})

	t.Run("L11 top-up and withdrawal are balanced against the funding source", func(t *testing.T) {
		f := newFixture(t, pool)
		fundBefore := balance(t, pool, fund)
		tx := topUp(t, pool, f.payerAccount, 250)
		if tx.Type != "LIQUIDITY_ADJUSTMENT" || len(tx.Entries) != 2 {
			t.Fatalf("unexpected transaction %+v", tx)
		}
		if b := balance(t, pool, f.payerAccount); b != fixtureFunding+250 {
			t.Fatalf("payer balance = %d", b)
		}
		if _, err := adjust(pool, f.payerAccount, ledger.Withdraw, 1000); err != nil {
			t.Fatal(err)
		}
		if b := balance(t, pool, f.payerAccount); b != fixtureFunding-750 {
			t.Fatalf("payer balance after withdraw = %d", b)
		}
		if d := balance(t, pool, fund) - fundBefore; d != 750 {
			t.Fatalf("funding source moved by %d, want +750", d)
		}
		assertLedgerConsistent(t, pool)
	})

	t.Run("L11 withdrawal beyond balance refused and writes nothing", func(t *testing.T) {
		f := newFixture(t, pool)
		before := countRows(t, pool, `SELECT count(*) FROM ledger_entries WHERE account_id = $1`, f.payerAccount)
		_, err := adjust(pool, f.payerAccount, ledger.Withdraw, fixtureFunding+1)
		apiErr(t, err, http.StatusConflict, "insufficient_balance")
		if after := countRows(t, pool, `SELECT count(*) FROM ledger_entries WHERE account_id = $1`, f.payerAccount); after != before {
			t.Fatalf("ledger entries %d -> %d", before, after)
		}
		if b := balance(t, pool, f.payerAccount); b != fixtureFunding {
			t.Fatalf("balance changed to %d", b)
		}
	})

	t.Run("L11 funding source itself cannot be adjusted", func(t *testing.T) {
		_, err := adjust(pool, fund, ledger.TopUp, 10)
		apiErr(t, err, http.StatusUnprocessableEntity, "funding_source_not_adjustable")
	})

	t.Run("L11 liquidity between two participants rejected by the database", func(t *testing.T) {
		f := newFixture(t, pool)
		expectConstraint(t, pool, "ledger_liquidity_shape", func(tx pgx.Tx) error {
			id := insertLedgerTx(t, tx, "LIQUIDITY_ADJUSTMENT", nil)
			insertEntry(t, tx, id, f.payerAccount, 10, 0)
			insertEntry(t, tx, id, f.payeeAccount, 0, 10)
			return nil
		})
	})

	t.Run("L7 settlement legs must be payer debit and payee credit", func(t *testing.T) {
		f := newFixture(t, pool)
		other := newFixture(t, pool)
		bad := map[string]func(tx pgx.Tx, id string){
			"credit to a third bank": func(tx pgx.Tx, id string) {
				insertEntry(t, tx, id, f.payerAccount, f.amount, 0)
				insertEntry(t, tx, id, other.payeeAccount, 0, f.amount)
			},
			"reversed direction": func(tx pgx.Tx, id string) {
				insertEntry(t, tx, id, f.payeeAccount, f.amount, 0)
				insertEntry(t, tx, id, f.payerAccount, 0, f.amount)
			},
			"three legs": func(tx pgx.Tx, id string) {
				insertEntry(t, tx, id, f.payerAccount, f.amount, 0)
				insertEntry(t, tx, id, f.payeeAccount, 0, f.amount-1)
				insertEntry(t, tx, id, other.payeeAccount, 0, 1)
			},
		}
		for name, legs := range bad {
			t.Run(name, func(t *testing.T) {
				expectConstraint(t, pool, "ledger_settlement_legs", func(tx pgx.Tx) error {
					id := insertLedgerTx(t, tx, "SETTLEMENT", &f.payment)
					legs(tx, id)
					_, err := tx.Exec(ctx, `UPDATE payments SET status = 'SETTLED' WHERE id = $1`, f.payment)
					return err
				})
			})
		}
	})

	t.Run("L10 compensation mirrors the original and restores balances", func(t *testing.T) {
		f := newFixture(t, pool)
		settleTx, _ := f.settle(t, pool)
		comp, err := compensate(pool, settleTx)
		if err != nil {
			t.Fatal(err)
		}
		if comp.Type != "COMPENSATION" || *comp.CompensatesID != settleTx || *comp.PaymentID != f.payment {
			t.Fatalf("unexpected compensation %+v", comp)
		}
		if a, b := balance(t, pool, f.payerAccount), balance(t, pool, f.payeeAccount); a != fixtureFunding || b != fixtureFunding {
			t.Fatalf("balances after reversal = %d / %d, want %d each", a, b, fixtureFunding)
		}
		// Decision 3: payment stays SETTLED, reversed is derived, history shows it.
		c := newAPI(t)
		p := c.mustStatus(c.do("GET", "/api/v1/payments/"+f.payment, nil, nil), 200)
		if p.str("status") != "SETTLED" || p.Body["reversed"] != true {
			t.Fatalf("payment after reversal: %s", p.Raw)
		}
		h := c.mustStatus(c.do("GET", "/api/v1/payments/"+f.payment+"/history", nil, nil), 200)
		events := h.Body["events"].([]any)
		last := events[len(events)-1].(map[string]any)
		if last["action"] != "SETTLEMENT_REVERSED" || last["from_status"] != "SETTLED" || last["to_status"] != "SETTLED" ||
			last["trigger"] != "LEDGER_COMPENSATION" || last["note"] == nil {
			t.Fatalf("last history event = %v", last)
		}
		assertLedgerConsistent(t, pool)

		_, err = compensate(pool, settleTx)
		apiErr(t, err, http.StatusConflict, "already_compensated")
		_, err = compensate(pool, comp.ID)
		apiErr(t, err, http.StatusConflict, "cannot_compensate_compensation")
	})

	t.Run("L10 concurrent compensations of one transaction: exactly one succeeds", func(t *testing.T) {
		f := newFixture(t, pool)
		settleTx, _ := f.settle(t, pool)
		var wg sync.WaitGroup
		errs := make([]error, 10)
		for i := range errs {
			wg.Go(func() { _, errs[i] = compensate(pool, settleTx) })
		}
		wg.Wait()
		ok, already := 0, 0
		for _, err := range errs {
			var e *api.Error
			switch {
			case err == nil:
				ok++
			case errors.As(err, &e) && e.Code == "already_compensated":
				already++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}
		if ok != 1 || already != 9 {
			t.Fatalf("ok=%d already_compensated=%d, want 1 and 9", ok, already)
		}
		assertLedgerConsistent(t, pool)
	})

	t.Run("L10 database rejects non-mirroring and chained compensations", func(t *testing.T) {
		f := newFixture(t, pool)
		settleTx, _ := f.settle(t, pool)
		insertComp := func(tx pgx.Tx, target string, payment *string) string {
			var id string
			if err := tx.QueryRow(ctx, `INSERT INTO ledger_transactions (transaction_type, compensates_id, payment_id, description)
				VALUES ('COMPENSATION', $1, $2, 'simulated') RETURNING id`, target, payment).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return id
		}
		expectConstraint(t, pool, "ledger_compensation_mirror", func(tx pgx.Tx) error {
			id := insertComp(tx, settleTx, &f.payment)
			insertEntry(t, tx, id, f.payeeAccount, f.amount-1, 0) // wrong amount
			insertEntry(t, tx, id, f.payerAccount, 0, f.amount-1)
			return nil
		})
		expectConstraint(t, pool, "ledger_compensation_mirror", func(tx pgx.Tx) error {
			id := insertComp(tx, settleTx, nil) // payment link dropped
			insertEntry(t, tx, id, f.payeeAccount, f.amount, 0)
			insertEntry(t, tx, id, f.payerAccount, 0, f.amount)
			return nil
		})
		expectConstraint(t, pool, "ledger_transactions_compensates_iff_compensation", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO ledger_transactions (transaction_type, description) VALUES ('COMPENSATION', 'x')`)
			return err
		})
		comp, err := compensate(pool, settleTx)
		if err != nil {
			t.Fatal(err)
		}
		expectConstraint(t, pool, "ledger_transactions_compensates_key", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO ledger_transactions (transaction_type, compensates_id, payment_id, description)
				VALUES ('COMPENSATION', $1, $2, 'again')`, settleTx, f.payment)
			return err
		})
		expectConstraint(t, pool, "ledger_compensation_target", func(tx pgx.Tx) error {
			id := insertComp(tx, comp.ID, &f.payment)
			insertEntry(t, tx, id, f.payerAccount, f.amount, 0)
			insertEntry(t, tx, id, f.payeeAccount, 0, f.amount)
			return nil
		})
	})

	// Approval item (a): a compensation must not push a participant below zero.
	t.Run("L10a compensation refused when the payee has spent the money", func(t *testing.T) {
		f := newFixture(t, pool)
		settleTx, _ := f.settle(t, pool) // payee: 5,000,000 + 1,000,000
		// The payee moves most of it out (simulated: withdraws 5,500,000), leaving 500,000.
		if _, err := adjust(pool, f.payeeAccount, ledger.Withdraw, fixtureFunding+f.amount-500_000); err != nil {
			t.Fatal(err)
		}
		ledgerBefore := countRows(t, pool, `SELECT count(*) FROM ledger_transactions`)
		auditBefore := countRows(t, pool, `SELECT count(*) FROM audit_events WHERE entity_id = $1`, f.payment)

		_, err := compensate(pool, settleTx)
		e := apiErr(t, err, http.StatusConflict, "compensation_insufficient_balance")
		accounts := e.Details["accounts"].([]ledger.Shortfall)
		if len(accounts) != 1 || accounts[0].AccountID != f.payeeAccount ||
			accounts[0].RequiredMinor != f.amount || accounts[0].AvailableMinor != 500_000 {
			t.Fatalf("details = %+v", accounts)
		}
		t.Logf("409 message: %s", e.Message)
		if n := countRows(t, pool, `SELECT count(*) FROM ledger_transactions`); n != ledgerBefore {
			t.Fatalf("ledger transactions %d -> %d: refusal must write nothing", ledgerBefore, n)
		}
		if n := countRows(t, pool, `SELECT count(*) FROM audit_events WHERE entity_id = $1`, f.payment); n != auditBefore {
			t.Fatal("refusal wrote a history row")
		}
		if a, b := balance(t, pool, f.payerAccount), balance(t, pool, f.payeeAccount); a != fixtureFunding-f.amount || b != 500_000 {
			t.Fatalf("balances changed: %d / %d", a, b)
		}

		// After the payee is topped up, the same correction succeeds.
		topUp(t, pool, f.payeeAccount, 500_000)
		if _, err := compensate(pool, settleTx); err != nil {
			t.Fatalf("compensation after top-up: %v", err)
		}
		if a, b := balance(t, pool, f.payerAccount), balance(t, pool, f.payeeAccount); a != fixtureFunding || b != 0 {
			t.Fatalf("balances after reversal = %d / %d, want %d / 0", a, b, fixtureFunding)
		}
		assertLedgerConsistent(t, pool)
	})

	t.Run("L10a compensating a spent top-up is refused too", func(t *testing.T) {
		f := newFixture(t, pool)
		var topUpTx string
		if err := pool.QueryRow(ctx, `SELECT e.ledger_transaction_id FROM ledger_entries e
			JOIN ledger_transactions t ON t.id = e.ledger_transaction_id
			WHERE e.account_id = $1 AND t.transaction_type = 'LIQUIDITY_ADJUSTMENT'`, f.payerAccount).Scan(&topUpTx); err != nil {
			t.Fatal(err)
		}
		f.settle(t, pool) // payer spends 1,000,000 of its 5,000,000
		_, err := compensate(pool, topUpTx)
		apiErr(t, err, http.StatusConflict, "compensation_insufficient_balance")
	})

	t.Run("L10a database backstop: a mirror that overdraws is rejected", func(t *testing.T) {
		f := newFixture(t, pool)
		settleTx, _ := f.settle(t, pool)
		if _, err := adjust(pool, f.payeeAccount, ledger.Withdraw, fixtureFunding+f.amount); err != nil {
			t.Fatal(err)
		}
		expectConstraint(t, pool, "accounts_available_non_negative", func(tx pgx.Tx) error {
			var id string
			if err := tx.QueryRow(ctx, `INSERT INTO ledger_transactions (transaction_type, compensates_id, payment_id, description)
				VALUES ('COMPENSATION', $1, $2, 'simulated') RETURNING id`, settleTx, f.payment).Scan(&id); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO ledger_entries (ledger_transaction_id, account_id, debit_minor) VALUES ($1, $2, $3)`,
				id, f.payeeAccount, f.amount)
			return err
		})
	})

	// Approval item (b), database part: reason-only changes only while DELAYED.
	t.Run("L18 reason may change without a status change only while DELAYED", func(t *testing.T) {
		f := newFixture(t, pool)
		if _, err := pool.Exec(ctx, `UPDATE payments SET status = 'HELD', status_reason = 'simulated hold' WHERE id = $1`, f.payment); err != nil {
			t.Fatal(err)
		}
		expectConstraint(t, pool, "payments_reason_change", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE payments SET status_reason = 'rewritten' WHERE id = $1`, f.payment)
			return err
		})
		g := newFixture(t, pool)
		if _, err := pool.Exec(ctx, `UPDATE payments SET status = 'DELAYED', status_reason = 'INSUFFICIENT_LIQUIDITY: x' WHERE id = $1`, g.payment); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE payments SET status_reason = 'PAYER_BANK_NOT_ACTIVE: y' WHERE id = $1`, g.payment); err != nil {
			t.Fatalf("DELAYED reason change should be allowed: %v", err)
		}
	})

	t.Run("L1-L3 whole ledger consistent", func(t *testing.T) {
		assertLedgerConsistent(t, pool)
	})
}

func TestSystemBankAPI(t *testing.T) {
	c := newAPI(t)
	var sys string
	if err := c.pool.QueryRow(context.Background(), `SELECT id FROM banks WHERE bank_code = 'SIMFUND'`).Scan(&sys); err != nil {
		t.Fatal(err)
	}
	b := c.mustStatus(c.do("GET", "/api/v1/banks/"+sys, nil, nil), 200)
	if b.Body["is_system"] != true {
		t.Fatalf("GET system bank: %s", b.Raw)
	}
	if r := c.do("PATCH", "/api/v1/banks/"+sys, map[string]any{"status": "PAUSED"}, nil); r.Status != 409 || r.errCode() != "system_bank_immutable" {
		t.Fatalf("PATCH system bank: %d %s", r.Status, r.Raw)
	}
	if r := c.do("POST", "/api/v1/accounts", map[string]any{"bank_id": sys, "currency": "INR"}, nil); r.Status != 422 || r.errCode() != "system_bank_not_allowed" {
		t.Fatalf("POST account on system bank: %d %s", r.Status, r.Raw)
	}
	other := c.createBank("", true)
	r := c.do("POST", "/api/v1/payments", map[string]any{"external_ref": "SIM-SYS-" + uniqueBankCode(), "payer_bank_id": sys,
		"payee_bank_id": other, "amount_minor": 100, "currency": "INR"}, map[string]string{"Idempotency-Key": "sys-" + uniqueBankCode()})
	if r.Status != 422 || r.errCode() != "system_bank_not_allowed" {
		t.Fatalf("POST payment from system bank: %d %s", r.Status, r.Raw)
	}
}
