package tests

// Phase 3 concurrency tests (docs/phase3-summary.md): written BEFORE the real
// executor and first run against a deliberately naive settler.
//   A  L4  no negative balance, no DB errors: 30 × ₹100 against ₹1,000
//   B  L5  no double settlement: 20 settlers on one payment
//   C  L6  no deadlocks: payments in opposite directions between 4 banks
//   L9     attempt numbers 1..n without gaps or duplicates under concurrency

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/clearset/backend/internal/api"
	"github.com/clearset/backend/internal/settlement"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// simBank creates an ACTIVE simulated bank with an INR account funded through the ledger.
func simBank(t *testing.T, pool *pgxpool.Pool, fund int64) (bankID, accountID string) {
	t.Helper()
	ctx := context.Background()
	if err := pool.QueryRow(ctx, `INSERT INTO banks (bank_code, name) VALUES ($1, 'Simulated Concurrency Bank') RETURNING id`,
		uniqueBankCode()).Scan(&bankID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO accounts (bank_id, currency) VALUES ($1, 'INR') RETURNING id`, bankID).Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	if fund > 0 {
		topUp(t, pool, accountID, fund)
	}
	return bankID, accountID
}

// queuedPayment inserts a payment and moves it RECEIVED -> VALIDATED -> QUEUED.
func queuedPayment(t *testing.T, pool *pgxpool.Pool, payer, payee string, amount int64) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := pool.QueryRow(ctx, `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency)
		VALUES ($1, $2, $3, $4, 'INR') RETURNING id`, "SIM-CC-"+uniqueBankCode(), payer, payee, amount).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"VALIDATED", "QUEUED"} {
		if _, err := pool.Exec(ctx, `UPDATE payments SET status = $2 WHERE id = $1`, id, s); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func newBatch(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(), `INSERT INTO settlement_batches (batch_ref, strategy) VALUES ($1, 'FIFO') RETURNING id`,
		"SIM-BATCH-"+uniqueBankCode()).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// runConcurrently calls SettleOne for every payment id at once (all goroutines
// released together) and returns the attempts and the errors.
func runConcurrently(pool *pgxpool.Pool, batch string, paymentIDs []string) ([]settlement.Attempt, []error) {
	attempts := make([]settlement.Attempt, len(paymentIDs))
	errs := make([]error, len(paymentIDs))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, pid := range paymentIDs {
		wg.Go(func() {
			<-start
			attempts[i], errs[i] = settlement.SettleOne(context.Background(), pool, settlement.Request{BatchID: batch, PaymentID: pid, PassNo: 1})
		})
	}
	close(start)
	wg.Wait()
	return attempts, errs
}

// errorTally counts errors by kind, e.g. "23514 accounts_available_non_negative".
func errorTally(errs []error) map[string]int {
	out := map[string]int{}
	for _, err := range errs {
		if err == nil {
			continue
		}
		var pgErr *pgconn.PgError
		var apiE *api.Error
		switch {
		case errors.As(err, &pgErr):
			out[strings.TrimSpace(pgErr.Code+" "+pgErr.ConstraintName)]++
		case errors.As(err, &apiE):
			out["api "+apiE.Code]++
		default:
			out["other: "+err.Error()]++
		}
	}
	return out
}

func describeTally(m map[string]int) string {
	if len(m) == 0 {
		return "none"
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		parts = append(parts, fmt.Sprintf("%d × %s", m[k], k))
	}
	return strings.Join(parts, ", ")
}

func resultCounts(attempts []settlement.Attempt, errs []error) map[string]int {
	out := map[string]int{}
	for i, a := range attempts {
		if errs[i] == nil {
			out[a.Result]++
		}
	}
	return out
}

// attemptNumbers returns the attempt_no values recorded for a payment, sorted.
func attemptNumbers(t *testing.T, pool *pgxpool.Pool, paymentID string) []int {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT attempt_no FROM settlement_attempts WHERE payment_id = $1 ORDER BY attempt_no`, paymentID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func statusCounts(t *testing.T, pool *pgxpool.Pool, ids []string) map[string]int {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT status, count(*) FROM payments WHERE id = ANY($1) GROUP BY status`, ids)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			t.Fatal(err)
		}
		out[s] = n
	}
	return out
}

// A — L4: payer has ₹1,000 (100,000 paise); 30 concurrent ₹100 settlements.
func TestConcurrencyA_NoOverdraft(t *testing.T) {
	pool := migratedPool(t)
	payer, payerAcc := simBank(t, pool, 100_000)
	payee, _ := simBank(t, pool, 0)
	batch := newBatch(t, pool)
	var ids []string
	for range 30 {
		ids = append(ids, queuedPayment(t, pool, payer, payee, 10_000))
	}

	attempts, errs := runConcurrently(pool, batch, ids)
	tally, results := errorTally(errs), resultCounts(attempts, errs)
	t.Logf("database/API errors: %s", describeTally(tally))
	t.Logf("attempt results: %v; payment statuses: %v; payer balance: %d", results, statusCounts(t, pool, ids), balance(t, pool, payerAcc))

	if len(tally) != 0 {
		t.Errorf("want zero errors, got %s", describeTally(tally))
	}
	if results[settlement.ResultSettled] != 10 || results[settlement.ResultQueued] != 20 {
		t.Errorf("want 10 SETTLED + 20 QUEUED attempts, got %v", results)
	}
	if st := statusCounts(t, pool, ids); st["SETTLED"] != 10 || st["DELAYED"] != 20 {
		t.Errorf("want 10 SETTLED + 20 DELAYED payments, got %v", st)
	}
	for i, a := range attempts {
		if errs[i] == nil && a.Result == settlement.ResultQueued && (a.Reason == nil || !strings.HasPrefix(*a.Reason, "INSUFFICIENT_LIQUIDITY")) {
			t.Errorf("queued attempt without liquidity reason: %+v", a)
		}
	}
	if b := balance(t, pool, payerAcc); b != 0 {
		t.Errorf("payer balance = %d, want 0", b)
	}
	assertLedgerConsistent(t, pool)
}

// B — L5 + L9: 20 goroutines settle the same payment.
func TestConcurrencyB_NoDoubleSettlement(t *testing.T) {
	pool := migratedPool(t)
	payer, payerAcc := simBank(t, pool, 1_000_000)
	payee, payeeAcc := simBank(t, pool, 0)
	batch := newBatch(t, pool)
	pid := queuedPayment(t, pool, payer, payee, 50_000)
	ids := make([]string, 20)
	for i := range ids {
		ids[i] = pid
	}

	attempts, errs := runConcurrently(pool, batch, ids)
	tally, results := errorTally(errs), resultCounts(attempts, errs)
	nums := attemptNumbers(t, pool, pid)
	t.Logf("database/API errors: %s", describeTally(tally))
	t.Logf("attempt results: %v; recorded attempt numbers: %v", results, nums)

	if len(tally) != 0 {
		t.Errorf("want zero errors, got %s", describeTally(tally))
	}
	if results[settlement.ResultSettled] != 1 || results[settlement.ResultSkipped] != 19 {
		t.Errorf("want 1 SETTLED + 19 SKIPPED, got %v", results)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM ledger_transactions WHERE payment_id = $1 AND transaction_type = 'SETTLEMENT'`, pid); n != 1 {
		t.Errorf("%d SETTLEMENT ledger transactions, want 1", n)
	}
	if a, b := balance(t, pool, payerAcc), balance(t, pool, payeeAcc); a != 950_000 || b != 50_000 {
		t.Errorf("balances %d / %d, want 950000 / 50000 (money moved exactly once)", a, b)
	}
	if !slices.Equal(nums, seqInts(20)) {
		t.Errorf("L9: attempt numbers %v, want 1..20", nums)
	}
	assertLedgerConsistent(t, pool)
}

// C — L6: every round settles all 12 ordered pairs of 4 banks at once, so each
// pair of banks has settlements running in both directions simultaneously.
func TestConcurrencyC_NoDeadlocks(t *testing.T) {
	pool := migratedPool(t)
	const rounds, amount, fund = 50, 1_000, 10_000_000
	banks := make([]string, 4)
	accs := make([]string, 4)
	for i := range banks {
		banks[i], accs[i] = simBank(t, pool, fund)
	}
	batch := newBatch(t, pool)
	allTally := map[string]int{}
	var all []string
	for range rounds {
		var ids []string
		for i := range banks {
			for j := range banks {
				if i != j {
					ids = append(ids, queuedPayment(t, pool, banks[i], banks[j], amount))
				}
			}
		}
		_, errs := runConcurrently(pool, batch, ids)
		for k, v := range errorTally(errs) {
			allTally[k] += v
		}
		all = append(all, ids...)
	}
	t.Logf("%d rounds × 12 payments; database/API errors: %s", rounds, describeTally(allTally))
	t.Logf("payment statuses: %v", statusCounts(t, pool, all))

	if n := allTally["40P01"]; n != 0 {
		t.Errorf("%d deadlocks (40P01), want 0", n)
	}
	if len(allTally) != 0 {
		t.Errorf("want zero errors, got %s", describeTally(allTally))
	}
	if st := statusCounts(t, pool, all); st["SETTLED"] != len(all) {
		t.Errorf("want all %d SETTLED, got %v", len(all), st)
	}
	// Each bank pays and receives 3 × amount per round: balances must be unchanged.
	for i, acc := range accs {
		if b := balance(t, pool, acc); b != fund {
			t.Errorf("bank %d balance = %d, want %d", i, b, fund)
		}
	}
	assertLedgerConsistent(t, pool)
}

// L9: 20 concurrent attempts on a payment that cannot settle (payer has no money).
func TestConcurrencyAttemptNumbering(t *testing.T) {
	pool := migratedPool(t)
	payer, _ := simBank(t, pool, 0)
	payee, _ := simBank(t, pool, 0)
	batch := newBatch(t, pool)
	pid := queuedPayment(t, pool, payer, payee, 10_000)
	ids := make([]string, 20)
	for i := range ids {
		ids[i] = pid
	}

	attempts, errs := runConcurrently(pool, batch, ids)
	tally, results := errorTally(errs), resultCounts(attempts, errs)
	nums := attemptNumbers(t, pool, pid)
	t.Logf("database/API errors: %s", describeTally(tally))
	t.Logf("attempt results: %v; recorded attempt numbers: %v", results, nums)

	if len(tally) != 0 {
		t.Errorf("want zero errors, got %s", describeTally(tally))
	}
	if results[settlement.ResultQueued] != 20 {
		t.Errorf("want 20 QUEUED attempts, got %v", results)
	}
	if !slices.Equal(nums, seqInts(20)) {
		t.Errorf("attempt numbers %v, want 1..20 with no gaps or duplicates", nums)
	}
	// One status change into DELAYED; the cause never changed, so no reason updates.
	h := historyActions(t, pool, pid)
	if h["STATUS_CHANGED->DELAYED"] != 1 || h["STATUS_REASON_CHANGED"] != 0 {
		t.Errorf("history %v, want exactly one change to DELAYED and no reason changes", h)
	}
}

func seqInts(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i + 1
	}
	return out
}

// historyActions counts a payment's audit events; status changes are keyed with their target.
func historyActions(t *testing.T, pool *pgxpool.Pool, paymentID string) map[string]int {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT action, after_json->>'status' FROM audit_events
		WHERE entity_type = 'payment' AND entity_id = $1`, paymentID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var action, status string
		if err := rows.Scan(&action, &status); err != nil {
			t.Fatal(err)
		}
		if action == "STATUS_CHANGED" {
			action += "->" + status
		}
		out[action]++
	}
	return out
}
