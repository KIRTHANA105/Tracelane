package tests

// L16 race: an operator HOLD interleaved with a settlement of the same payment,
// driven as two explicit transactions in a fixed order (not left to goroutine
// scheduling). The second transaction is started only after the first has done
// its work, and the first commits only after PostgreSQL reports the second as
// waiting on a lock (pg_stat_activity), so the interleaving is the same every run.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/clearset/backend/internal/payment"
	"github.com/clearset/backend/internal/settlement"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type txResult[T any] struct {
	val T
	err error
}

// runInOwnTx starts fn in its own transaction on a dedicated connection, in a
// goroutine. It returns that connection's backend PID and a channel that
// receives the result after COMMIT (or ROLLBACK on error).
func runInOwnTx[T any](t *testing.T, pool *pgxpool.Pool, fn func(ctx context.Context, tx pgx.Tx) (T, error)) (int, <-chan txResult[T]) {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid := int(conn.Conn().PgConn().PID())
	done := make(chan txResult[T], 1)
	go func() {
		defer conn.Release()
		tx, err := conn.Begin(ctx)
		if err != nil {
			done <- txResult[T]{err: err}
			return
		}
		v, err := fn(ctx, tx)
		if err != nil {
			_ = tx.Rollback(ctx)
			done <- txResult[T]{v, err}
			return
		}
		done <- txResult[T]{v, tx.Commit(ctx)}
	}()
	return pid, done
}

// waitForLockWait polls until backend pid is waiting on a lock and returns the
// statement it is blocked in. It fails the test if the transaction finishes
// without ever waiting (then the interleaving did not happen as intended).
func waitForLockWait[T any](t *testing.T, pool *pgxpool.Pool, pid int, done <-chan txResult[T]) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(done) > 0 {
			t.Fatalf("second transaction finished without waiting for the first one's lock")
		}
		var waitType, query *string
		if err := pool.QueryRow(context.Background(),
			`SELECT wait_event_type, query FROM pg_stat_activity WHERE pid = $1`, pid).Scan(&waitType, &query); err != nil {
			t.Fatal(err)
		}
		if waitType != nil && *waitType == "Lock" {
			return strings.Join(strings.Fields(deref(query)), " ")
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("second transaction never waited on a lock")
	return ""
}

func TestL16HoldSettlementRace(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	const actor = "simulated-operator"

	// Order 1: HOLD has changed the row but not committed; the settlement
	// starts; HOLD commits. Required: the settlement waits for the HOLD, then
	// re-reads the payment, sees HELD and records SKIPPED. No error, no money.
	t.Run("hold first, settlement second: settlement waits, re-checks, SKIPPED", func(t *testing.T) {
		payer, payerAcc := simBank(t, pool, 50_000)
		payee, payeeAcc := simBank(t, pool, 0)
		batch := newBatch(t, pool)
		pid := queuedPayment(t, pool, payer, payee, 10_000)

		holdTx, err := pool.Begin(ctx) // transaction 1
		if err != nil {
			t.Fatal(err)
		}
		defer holdTx.Rollback(ctx)
		if _, err := payment.ApplyAction(ctx, holdTx, pid, payment.ActionHold, "simulated compliance review", actor); err != nil {
			t.Fatalf("HOLD in transaction 1: %v", err)
		}

		backend, done := runInOwnTx(t, pool, func(ctx context.Context, tx pgx.Tx) (settlement.Attempt, error) { // transaction 2
			return settlement.SettleInTx(ctx, tx, settlement.Request{BatchID: batch, PaymentID: pid, PassNo: 1})
		})
		blockedIn := waitForLockWait(t, pool, backend, done)
		t.Logf("settlement (tx 2) is waiting for the HOLD (tx 1) in: %s", headTail(blockedIn))

		if err := holdTx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		r := <-done
		if r.err != nil {
			t.Fatalf("settlement must not fail; got %v", r.err)
		}
		if r.val.Result != settlement.ResultSkipped || deref(r.val.Reason) != "PAYMENT_NOT_ELIGIBLE: status HELD" {
			t.Fatalf("attempt %+v reason %q, want SKIPPED / PAYMENT_NOT_ELIGIBLE: status HELD", r.val, deref(r.val.Reason))
		}
		t.Logf("settlement result: %s (%s)", r.val.Result, deref(r.val.Reason))
		if s, _ := paymentStatus(t, pool, pid); s != "HELD" {
			t.Fatalf("payment status %s, want HELD", s)
		}
		if n := countRows(t, pool, `SELECT count(*) FROM ledger_transactions WHERE payment_id = $1`, pid); n != 0 {
			t.Fatalf("%d ledger transactions for a held payment", n)
		}
		if a, b := balance(t, pool, payerAcc), balance(t, pool, payeeAcc); a != 50_000 || b != 0 {
			t.Fatalf("balances %d / %d: money moved", a, b)
		}
		assertLedgerConsistent(t, pool)
	})

	// Order 2: the settlement has settled but not committed; HOLD starts;
	// settlement commits. Required: HOLD waits, then fails with stale_status
	// (409); the payment stays SETTLED with the money moved exactly once.
	t.Run("settlement first, hold second: hold waits, then 409 stale_status", func(t *testing.T) {
		payer, payerAcc := simBank(t, pool, 50_000)
		payee, payeeAcc := simBank(t, pool, 0)
		batch := newBatch(t, pool)
		pid := queuedPayment(t, pool, payer, payee, 10_000)

		settleTx, err := pool.Begin(ctx) // transaction 1
		if err != nil {
			t.Fatal(err)
		}
		defer settleTx.Rollback(ctx)
		a, err := settlement.SettleInTx(ctx, settleTx, settlement.Request{BatchID: batch, PaymentID: pid, PassNo: 1})
		if err != nil || a.Result != settlement.ResultSettled {
			t.Fatalf("settlement in transaction 1: %+v %v", a, err)
		}

		backend, done := runInOwnTx(t, pool, func(ctx context.Context, tx pgx.Tx) (payment.Payment, error) { // transaction 2
			return payment.ApplyAction(ctx, tx, pid, payment.ActionHold, "simulated compliance review", actor)
		})
		blockedIn := waitForLockWait(t, pool, backend, done)
		t.Logf("HOLD (tx 2) is waiting for the settlement (tx 1) in: %s", headTail(blockedIn))

		if err := settleTx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		r := <-done
		e := apiErr(t, r.err, http.StatusConflict, "stale_status")
		t.Logf("HOLD result: %d %s: %s", e.Status, e.Code, e.Message)
		if s, _ := paymentStatus(t, pool, pid); s != "SETTLED" {
			t.Fatalf("payment status %s, want SETTLED", s)
		}
		if a, b := balance(t, pool, payerAcc), balance(t, pool, payeeAcc); a != 40_000 || b != 10_000 {
			t.Fatalf("balances %d / %d, want 40000 / 10000", a, b)
		}
		assertLedgerConsistent(t, pool)
	})
}

// headTail shortens a SQL statement to its first and last words for logs.
func headTail(s string) string {
	if len(s) <= 90 {
		return s
	}
	return s[:40] + " … " + s[len(s)-40:]
}
