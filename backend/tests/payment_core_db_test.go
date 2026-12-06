package tests

import (
	"context"
	"testing"
	"time"

	"github.com/clearset/backend/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// migratedPool returns a pool on the test database with all migrations applied.
func migratedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := testDatabaseURL(t)
	if err := db.MigrateUp(dsn); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

var allStatuses = []string{"RECEIVED", "VALIDATED", "QUEUED", "SETTLED", "REJECTED", "HELD", "FAILED", "DELAYED"}

// expectedTransitions is the approved Phase 2 graph (docs/api.md). The Go
// state machine is compared against the same SQL function in Chunk B tests.
var expectedTransitions = map[string][]string{
	"RECEIVED":  {"VALIDATED", "REJECTED"},
	"VALIDATED": {"QUEUED", "REJECTED"},
	"QUEUED":    {"SETTLED", "HELD", "DELAYED", "FAILED", "REJECTED"},
	"HELD":      {"QUEUED", "FAILED", "REJECTED"},
	"DELAYED":   {"QUEUED", "HELD", "SETTLED", "FAILED"},
	"SETTLED":   {},
	"REJECTED":  {},
	"FAILED":    {},
}

func expectedAllowed(from, to string) bool {
	for _, s := range expectedTransitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

func TestPaymentCoreSchema(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()

	t.Run("transition function matches approved graph for all 64 pairs", func(t *testing.T) {
		for _, from := range allStatuses {
			for _, to := range allStatuses {
				var got bool
				if err := pool.QueryRow(ctx, `SELECT payment_transition_allowed($1, $2)`, from, to).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if want := expectedAllowed(from, to); got != want {
					t.Errorf("%s -> %s: db allows=%v, approved graph=%v", from, to, got, want)
				}
			}
		}
	})

	t.Run("new payment must start at RECEIVED", func(t *testing.T) {
		f := newFixture(t, pool)
		for _, s := range []string{"VALIDATED", "QUEUED", "SETTLED", "HELD"} {
			expectConstraint(t, pool, "payments_initial_status", func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency, status, status_reason)
					VALUES ($1, $2, $3, 100, 'INR', $4, 'r')`, "init-"+s+f.externalRef, f.payerBank, f.payeeBank, s)
				return err
			})
		}
	})

	t.Run("trigger rejects disallowed transitions", func(t *testing.T) {
		f := newFixture(t, pool) // payment is QUEUED
		for _, to := range []string{"RECEIVED", "VALIDATED"} {
			expectConstraint(t, pool, "payments_status_transition", func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE payments SET status = $2 WHERE id = $1`, f.payment, to)
				return err
			})
		}
	})

	t.Run("terminal states cannot change", func(t *testing.T) {
		f := newFixture(t, pool)
		if _, err := pool.Exec(ctx, `UPDATE payments SET status = 'REJECTED', status_reason = 'test' WHERE id = $1`, f.payment); err != nil {
			t.Fatal(err)
		}
		expectConstraint(t, pool, "payments_status_transition", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE payments SET status = 'QUEUED', status_reason = NULL WHERE id = $1`, f.payment)
			return err
		})

		settled := newFixture(t, pool)
		settled.settle(t, pool)
		expectConstraint(t, pool, "payments_status_transition", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE payments SET status = 'QUEUED' WHERE id = $1`, settled.payment)
			return err
		})
	})

	t.Run("allowed transition with reason succeeds; reason required", func(t *testing.T) {
		f := newFixture(t, pool)
		expectConstraint(t, pool, "payments_status_reason_required", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE payments SET status = 'HELD' WHERE id = $1`, f.payment)
			return err
		})
		if _, err := pool.Exec(ctx, `UPDATE payments SET status = 'HELD', status_reason = 'operator hold' WHERE id = $1`, f.payment); err != nil {
			t.Fatalf("QUEUED -> HELD with reason should succeed: %v", err)
		}
	})

	t.Run("payment identity fields are immutable", func(t *testing.T) {
		f := newFixture(t, pool)
		for name, sql := range map[string]string{
			"amount":       `UPDATE payments SET amount_minor = amount_minor + 1 WHERE id = $1`,
			"external_ref": `UPDATE payments SET external_ref = 'changed' WHERE id = $1`,
			"payee":        `UPDATE payments SET payee_bank_id = payer_bank_id WHERE id = $1`,
			"currency":     `UPDATE payments SET currency = 'USD' WHERE id = $1`,
			"created_at":   `UPDATE payments SET created_at = created_at - interval '1 day' WHERE id = $1`,
		} {
			t.Run(name, func(t *testing.T) {
				expectConstraint(t, pool, "payments_immutable_fields", func(tx pgx.Tx) error {
					_, err := tx.Exec(ctx, sql, f.payment)
					return err
				})
			})
		}
	})

	t.Run("bank_code is immutable", func(t *testing.T) {
		f := newFixture(t, pool)
		expectConstraint(t, pool, "banks_immutable_fields", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE banks SET bank_code = 'CHANGED1' WHERE id = $1`, f.payerBank)
			return err
		})
	})

	t.Run("amount cap is 10^15 minor units", func(t *testing.T) {
		f := newFixture(t, pool)
		if _, err := pool.Exec(ctx, `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency)
			VALUES ($1, $2, $3, 1000000000000000, 'INR')`, "cap-ok-"+f.externalRef, f.payerBank, f.payeeBank); err != nil {
			t.Fatalf("amount at cap should be accepted: %v", err)
		}
		expectConstraint(t, pool, "payments_amount_max", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency)
				VALUES ($1, $2, $3, 1000000000000001, 'INR')`, "cap-over-"+f.externalRef, f.payerBank, f.payeeBank)
			return err
		})
	})

	t.Run("updated_at is maintained by the database", func(t *testing.T) {
		f := newFixture(t, pool)
		time.Sleep(5 * time.Millisecond)
		// Client tries to set an old updated_at; the trigger must override it.
		if _, err := pool.Exec(ctx, `UPDATE payments SET status = 'HELD', status_reason = 'x', updated_at = '2000-01-01' WHERE id = $1`, f.payment); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE banks SET name = 'Renamed Simulated Bank', updated_at = '2000-01-01' WHERE id = $1`, f.payerBank); err != nil {
			t.Fatal(err)
		}
		for table, id := range map[string]string{"payments": f.payment, "banks": f.payerBank} {
			var created, updated time.Time
			if err := pool.QueryRow(ctx, `SELECT created_at, updated_at FROM `+table+` WHERE id = $1`, id).Scan(&created, &updated); err != nil {
				t.Fatal(err)
			}
			if !updated.After(created) {
				t.Errorf("%s: updated_at %v not after created_at %v", table, updated, created)
			}
		}
	})

	t.Run("audit seq orders rows written in one transaction", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		entity := "seq-test-" + time.Now().Format("150405.000000000")
		for _, action := range []string{"FIRST", "SECOND", "THIRD"} {
			if _, err := tx.Exec(ctx, `INSERT INTO audit_events (actor, action, entity_type, entity_id, after_json)
				VALUES ('test', $1, 'payment', $2, '{}')`, action, entity); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		rows, err := pool.Query(ctx, `SELECT action, created_at FROM audit_events WHERE entity_id = $1 ORDER BY seq`, entity)
		if err != nil {
			t.Fatal(err)
		}
		var actions []string
		var stamps []time.Time
		for rows.Next() {
			var a string
			var ts time.Time
			if err := rows.Scan(&a, &ts); err != nil {
				t.Fatal(err)
			}
			actions = append(actions, a)
			stamps = append(stamps, ts)
		}
		if len(actions) != 3 || actions[0] != "FIRST" || actions[1] != "SECOND" || actions[2] != "THIRD" {
			t.Fatalf("order by seq = %v", actions)
		}
		if !stamps[0].Equal(stamps[2]) {
			t.Logf("note: created_at differs within a transaction (%v vs %v)", stamps[0], stamps[2])
		} else {
			t.Log("created_at is identical for all three rows; seq is what orders them")
		}
	})

	t.Run("seq cannot be set by clients", func(t *testing.T) {
		err := runTx(pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO audit_events (seq, actor, action, entity_type, entity_id, after_json)
				VALUES (1, 'test', 'X', 'payment', 'x', '{}')`)
			return err
		})
		if err == nil {
			t.Fatal("explicit seq was accepted; it must be GENERATED ALWAYS")
		}
	})
}
