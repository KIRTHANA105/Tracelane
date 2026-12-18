// Package tests holds integration tests that need a real PostgreSQL.
//
// They run only when TEST_DATABASE_URL is set, and only against a database
// whose name ends in "_test", because they drop and recreate the whole schema.
package tests

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/clearset/backend/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func testDatabaseURL(t *testing.T) string {
	t.Helper()
	raw := os.Getenv("TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping PostgreSQL integration tests")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse TEST_DATABASE_URL: %v", err)
	}
	if !strings.HasSuffix(strings.TrimPrefix(u.Path, "/"), "_test") {
		t.Fatalf("refusing to run destructive tests: database %q does not end in _test", u.Path)
	}
	return raw
}

// TestMigrationsAndInvariants applies migrations up/down/up, then proves the
// database itself rejects every forbidden financial state.
func TestMigrationsAndInvariants(t *testing.T) {
	dsn := testDatabaseURL(t)
	ctx := context.Background()

	// Up -> down -> up proves both directions work and are repeatable.
	for i, step := range []func(string) error{db.MigrateDown, db.MigrateUp, db.MigrateDown} {
		if err := step(dsn); err != nil {
			t.Fatalf("migration step %d: %v", i, err)
		}
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	var leftover int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables
		WHERE table_schema = 'public' AND table_name <> 'schema_migrations'`).Scan(&leftover); err != nil {
		t.Fatal(err)
	}
	if leftover != 0 {
		t.Fatalf("after migrate down, %d tables remain", leftover)
	}
	// Migration 9 must carry over balances written directly before it existed.
	legacyCarryOver(t, dsn, pool)
	if err := db.MigrateUp(dsn); err != nil {
		t.Fatalf("final migrate up: %v", err)
	}

	t.Run("all 13 tables exist", func(t *testing.T) {
		want := []string{"banks", "accounts", "payments", "idempotency_keys", "ledger_transactions",
			"ledger_entries", "settlement_batches", "settlement_attempts", "reconciliation_records",
			"scenarios", "scenario_results", "audit_events", "snapshots"}
		for _, tbl := range want {
			var exists bool
			if err := pool.QueryRow(ctx, `SELECT to_regclass('public.' || $1) IS NOT NULL`, tbl).Scan(&exists); err != nil {
				t.Fatal(err)
			}
			if !exists {
				t.Errorf("table %s missing", tbl)
			}
		}
	})

	t.Run("schema check reports expected version", func(t *testing.T) {
		if err := db.SchemaCheck(pool, 12).Run(ctx); err != nil {
			t.Fatalf("SchemaCheck: %v", err)
		}
		if err := db.SchemaCheck(pool, 13).Run(ctx); err == nil {
			t.Fatal("SchemaCheck with wrong expected version should fail")
		}
	})

	t.Run("negative available balance rejected (debit beyond balance)", func(t *testing.T) {
		f := newFixture(t, pool)
		expectConstraint(t, pool, "accounts_available_non_negative", func(tx pgx.Tx) error {
			id := insertLedgerTx(t, tx, "LIQUIDITY_ADJUSTMENT", nil)
			_, err := tx.Exec(ctx, `INSERT INTO ledger_entries (ledger_transaction_id, account_id, debit_minor) VALUES ($1, $2, $3)`,
				id, f.payerAccount, fixtureFunding+1)
			return err
		})
	})

	t.Run("direct balance writes rejected", func(t *testing.T) {
		f := newFixture(t, pool)
		for _, sql := range []string{
			`UPDATE accounts SET available_balance = -1 WHERE id = $1`,
			`UPDATE accounts SET available_balance = available_balance + 1 WHERE id = $1`,
			`UPDATE accounts SET reserved_balance = 5 WHERE id = $1`,
		} {
			expectConstraint(t, pool, "accounts_balance_via_ledger", func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, sql, f.payerAccount)
				return err
			})
		}
	})

	t.Run("balanced ledger transaction commits and time is DB-stamped", func(t *testing.T) {
		f := newFixture(t, pool)
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		txID := insertLedgerTx(t, tx, "LIQUIDITY_ADJUSTMENT", nil)
		// Client tries to backdate; trigger must overwrite with now().
		if _, err := tx.Exec(ctx, `INSERT INTO ledger_entries (ledger_transaction_id, account_id, debit_minor, created_at)
			VALUES ($1, $2, 500, '2000-01-01')`, txID, fundingAccount(t, pool)); err != nil {
			t.Fatal(err)
		}
		insertEntry(t, tx, txID, f.payerAccount, 0, 500)
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("balanced transaction should commit: %v", err)
		}
		var oldest time.Time
		if err := pool.QueryRow(ctx, `SELECT min(created_at) FROM ledger_entries WHERE ledger_transaction_id = $1`, txID).Scan(&oldest); err != nil {
			t.Fatal(err)
		}
		if oldest.Year() < 2020 {
			t.Fatalf("client-supplied created_at %v was accepted; ledger time must be DB-stamped", oldest)
		}
	})

	t.Run("unbalanced ledger transaction rejected at commit", func(t *testing.T) {
		f := newFixture(t, pool)
		expectConstraint(t, pool, "ledger_transaction_balanced", func(tx pgx.Tx) error {
			id := insertLedgerTx(t, tx, "LIQUIDITY_ADJUSTMENT", nil)
			insertEntry(t, tx, id, f.payerAccount, 100, 0)
			insertEntry(t, tx, id, f.payeeAccount, 0, 90)
			return nil
		})
	})

	t.Run("single-entry ledger transaction rejected", func(t *testing.T) {
		f := newFixture(t, pool)
		expectConstraint(t, pool, "ledger_transaction_balanced", func(tx pgx.Tx) error {
			id := insertLedgerTx(t, tx, "LIQUIDITY_ADJUSTMENT", nil)
			insertEntry(t, tx, id, f.payerAccount, 100, 0)
			return nil
		})
	})

	t.Run("ledger transaction with no entries rejected", func(t *testing.T) {
		expectConstraint(t, pool, "ledger_transaction_balanced", func(tx pgx.Tx) error {
			insertLedgerTx(t, tx, "LIQUIDITY_ADJUSTMENT", nil)
			return nil
		})
	})

	t.Run("ledger entry with both debit and credit rejected", func(t *testing.T) {
		f := newFixture(t, pool)
		expectConstraint(t, pool, "ledger_entries_one_sided", func(tx pgx.Tx) error {
			id := insertLedgerTx(t, tx, "LIQUIDITY_ADJUSTMENT", nil)
			_, err := tx.Exec(ctx, `INSERT INTO ledger_entries (ledger_transaction_id, account_id, debit_minor, credit_minor)
				VALUES ($1, $2, 10, 10)`, id, f.payerAccount)
			return err
		})
	})

	t.Run("SETTLEMENT without payment rejected", func(t *testing.T) {
		expectConstraint(t, pool, "ledger_transactions_payment_link", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO ledger_transactions (transaction_type) VALUES ('SETTLEMENT')`)
			return err
		})
	})

	t.Run("ledger rows are append-only", func(t *testing.T) {
		f := newFixture(t, pool)
		txID, entryID := f.settle(t, pool)
		for name, sql := range map[string]string{
			"update entry":       `UPDATE ledger_entries SET debit_minor = 1 WHERE id = '` + entryID + `'`,
			"delete entry":       `DELETE FROM ledger_entries WHERE id = '` + entryID + `'`,
			"update transaction": `UPDATE ledger_transactions SET transaction_type = 'COMPENSATION' WHERE id = '` + txID + `'`,
			"delete transaction": `DELETE FROM ledger_transactions WHERE id = '` + txID + `'`,
			"truncate entries":   `TRUNCATE ledger_entries`,
		} {
			t.Run(name, func(t *testing.T) {
				expectAppendOnly(t, pool, sql)
			})
		}
	})

	t.Run("audit events are append-only", func(t *testing.T) {
		var id string
		if err := pool.QueryRow(ctx, `INSERT INTO audit_events (actor, action, entity_type, entity_id, after_json)
			VALUES ('test', 'CREATE', 'bank', 'x', '{}') RETURNING id`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		expectAppendOnly(t, pool, `UPDATE audit_events SET actor = 'mallory' WHERE id = '`+id+`'`)
		expectAppendOnly(t, pool, `DELETE FROM audit_events WHERE id = '`+id+`'`)
	})

	t.Run("SETTLED with same-transaction balanced ledger commits", func(t *testing.T) {
		f := newFixture(t, pool)
		f.settle(t, pool)
		var status string
		if err := pool.QueryRow(ctx, `SELECT status FROM payments WHERE id = $1`, f.payment).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != "SETTLED" {
			t.Fatalf("status = %s, want SETTLED", status)
		}
	})

	t.Run("SETTLED without ledger rejected", func(t *testing.T) {
		f := newFixture(t, pool)
		expectConstraint(t, pool, "payment_settled_requires_ledger", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE payments SET status = 'SETTLED' WHERE id = $1`, f.payment)
			return err
		})
	})

	t.Run("SETTLEMENT ledger without SETTLED in the same transaction rejected", func(t *testing.T) {
		// Migration 9: a SETTLEMENT ledger transaction cannot be committed on
		// its own, so a ledger record from an earlier transaction cannot exist.
		f := newFixture(t, pool)
		expectConstraint(t, pool, "ledger_settlement_requires_settled", func(tx pgx.Tx) error {
			writeSettlementLedger(t, tx, f, f.amount)
			return nil
		})
	})

	t.Run("SETTLED with ledger amount different from payment rejected", func(t *testing.T) {
		f := newFixture(t, pool)
		expectConstraint(t, pool, "ledger_settlement_legs", func(tx pgx.Tx) error {
			writeSettlementLedger(t, tx, f, f.amount-1)
			_, err := tx.Exec(ctx, `UPDATE payments SET status = 'SETTLED' WHERE id = $1`, f.payment)
			return err
		})
	})

	t.Run("second SETTLEMENT for the same payment rejected", func(t *testing.T) {
		f := newFixture(t, pool)
		f.settle(t, pool)
		expectConstraint(t, pool, "ledger_transactions_one_settlement_per_payment", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO ledger_transactions (payment_id, transaction_type) VALUES ($1, 'SETTLEMENT')`, f.payment)
			return err
		})
	})

	t.Run("duplicate external_ref from the same payer rejected", func(t *testing.T) {
		f := newFixture(t, pool)
		expectConstraint(t, pool, "payments_payer_external_ref_key", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency)
				VALUES ($1, $2, $3, 100, 'INR')`, f.externalRef, f.payerBank, f.payeeBank)
			return err
		})
	})

	t.Run("same external_ref from a different payer allowed", func(t *testing.T) {
		f := newFixture(t, pool)
		if _, err := pool.Exec(ctx, `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency)
			VALUES ($1, $2, $3, 100, 'INR')`, f.externalRef, f.payeeBank, f.payerBank); err != nil {
			t.Fatalf("expected insert to succeed: %v", err)
		}
	})

	t.Run("payment field checks", func(t *testing.T) {
		f := newFixture(t, pool)
		cases := []struct{ constraint, sql string }{
			{"payments_distinct_banks", `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency) VALUES ('c1', $1, $1, 100, 'INR')`},
			{"payments_amount_positive", `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency) VALUES ('c2', $1, $2, 0, 'INR')`},
			{"payments_priority_range", `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency, priority) VALUES ('c3', $1, $2, 100, 'INR', 6)`},
			{"payments_initial_status", `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency, status) VALUES ('c4', $1, $2, 100, 'INR', 'QUEUED')`},
			{"payments_currency_format", `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency) VALUES ('c5', $1, $2, 100, 'inr')`},
		}
		for _, c := range cases {
			t.Run(c.constraint, func(t *testing.T) {
				expectConstraint(t, pool, c.constraint, func(tx pgx.Tx) error {
					args := []any{f.payerBank}
					if strings.Contains(c.sql, "$2") {
						args = append(args, f.payeeBank)
					}
					_, err := tx.Exec(ctx, c.sql, args...)
					return err
				})
			})
		}
	})

	t.Run("other table checks", func(t *testing.T) {
		f := newFixture(t, pool)
		cases := []struct{ constraint, sql string }{
			{"banks_bank_code_format", `INSERT INTO banks (bank_code, name) VALUES ('bad code', 'Sim Bank')`},
			{"banks_status_valid", `INSERT INTO banks (bank_code, name, status) VALUES ('ZZZZ9999', 'Sim Bank', 'CLOSED')`},
			{"accounts_bank_currency_key", `INSERT INTO accounts (bank_id, currency) VALUES ('` + f.payerBank + `', 'INR')`},
			{"idempotency_keys_hash_format", `INSERT INTO idempotency_keys (key, request_hash) VALUES ('k1', 'not-a-hash')`},
			{"settlement_batches_strategy_valid", `INSERT INTO settlement_batches (batch_ref, strategy) VALUES ('b-bad', 'RANDOM')`},
			{"settlement_batches_completion_consistent", `INSERT INTO settlement_batches (batch_ref, strategy, status, calculated_at, clearing_result, schedule, started_at)
				VALUES ('b-done', 'FIFO', 'COMPLETED', now(), '{}', '[]', now())`},
			{"reconciliation_records_discrepancy_consistent", `INSERT INTO reconciliation_records (source_system, matched_status) VALUES ('SIM-EXT', 'MISMATCHED')`},
			{"scenarios_disruption_config_obj", `INSERT INTO scenarios (name, base_snapshot_id, seed, disruption_config) VALUES ('s', gen_random_uuid(), 1, '[]')`},
		}
		for _, c := range cases {
			t.Run(c.constraint, func(t *testing.T) {
				expectConstraint(t, pool, c.constraint, func(tx pgx.Tx) error {
					_, err := tx.Exec(ctx, c.sql)
					return err
				})
			})
		}
	})

	t.Run("settlement attempt without reason rejected unless SETTLED", func(t *testing.T) {
		f := newFixture(t, pool)
		var batch string
		if err := pool.QueryRow(ctx, `INSERT INTO settlement_batches (batch_ref, strategy) VALUES ($1, 'FIFO') RETURNING id`,
			"batch-"+f.externalRef).Scan(&batch); err != nil {
			t.Fatal(err)
		}
		expectConstraint(t, pool, "settlement_attempts_reason_required", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO settlement_attempts (batch_id, payment_id, attempt_no, result) VALUES ($1, $2, 1, 'QUEUED')`, batch, f.payment)
			return err
		})
	})
}

// ---- fixtures ----------------------------------------------------------------

var seq atomic.Int64

type fixture struct {
	payerBank, payeeBank       string
	payerAccount, payeeAccount string
	payment, externalRef       string
	amount                     int64
}

// fixtureFunding is what newFixture tops up into each account (minor units).
const fixtureFunding = 5_000_000

// newFixture creates two simulated banks with INR accounts and one QUEUED payment.
func newFixture(t *testing.T, pool *pgxpool.Pool) fixture {
	t.Helper()
	ctx := context.Background()
	n := seq.Add(1)
	f := fixture{amount: 1_000_000, externalRef: fmt.Sprintf("SIM-REF-%d-%d", time.Now().UnixNano(), n)}
	for _, dst := range []*string{&f.payerBank, &f.payeeBank} {
		code := uniqueBankCode() // unique across runs: the fixture also runs before the schema reset
		if err := pool.QueryRow(ctx, `INSERT INTO banks (bank_code, name) VALUES ($1, $2) RETURNING id`,
			code, "Simulated Test Bank "+code).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []struct{ bank, dst *string }{{&f.payerBank, &f.payerAccount}, {&f.payeeBank, &f.payeeAccount}} {
		if err := pool.QueryRow(ctx, `INSERT INTO accounts (bank_id, currency) VALUES ($1, 'INR') RETURNING id`,
			*p.bank).Scan(p.dst); err != nil {
			t.Fatal(err)
		}
		// Migration 9: money enters only through the ledger, from the funding source.
		topUp(t, pool, *p.dst, fixtureFunding)
	}
	// Payments must start at RECEIVED (migration 000008) and follow the graph.
	if err := pool.QueryRow(ctx, `INSERT INTO payments (external_ref, payer_bank_id, payee_bank_id, amount_minor, currency)
		VALUES ($1, $2, $3, $4, 'INR') RETURNING id`, f.externalRef, f.payerBank, f.payeeBank, f.amount).Scan(&f.payment); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"VALIDATED", "QUEUED"} {
		if _, err := pool.Exec(ctx, `UPDATE payments SET status = $2 WHERE id = $1`, f.payment, status); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// settle performs a correct settlement in one transaction and returns the
// ledger transaction ID and one entry ID.
func (f fixture) settle(t *testing.T, pool *pgxpool.Pool) (txID, entryID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	txID, entryID = writeSettlementLedger(t, tx, f, f.amount)
	if _, err := tx.Exec(ctx, `UPDATE payments SET status = 'SETTLED', updated_at = now() WHERE id = $1`, f.payment); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("valid settlement should commit: %v", err)
	}
	return txID, entryID
}

func writeSettlementLedger(t *testing.T, tx pgx.Tx, f fixture, amount int64) (txID, entryID string) {
	t.Helper()
	txID = insertLedgerTx(t, tx, "SETTLEMENT", &f.payment)
	entryID = insertEntry(t, tx, txID, f.payerAccount, amount, 0)
	insertEntry(t, tx, txID, f.payeeAccount, 0, amount)
	return txID, entryID
}

func insertLedgerTx(t *testing.T, tx pgx.Tx, typ string, paymentID *string) string {
	t.Helper()
	var id string
	var desc *string
	if typ != "SETTLEMENT" {
		d := "simulated test " + typ
		desc = &d
	}
	if err := tx.QueryRow(context.Background(), `INSERT INTO ledger_transactions (payment_id, transaction_type, description) VALUES ($1, $2, $3) RETURNING id`,
		paymentID, typ, desc).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func insertEntry(t *testing.T, tx pgx.Tx, txID, account string, debit, credit int64) string {
	t.Helper()
	var id string
	if err := tx.QueryRow(context.Background(), `INSERT INTO ledger_entries (ledger_transaction_id, account_id, debit_minor, credit_minor)
		VALUES ($1, $2, $3, $4) RETURNING id`, txID, account, debit, credit).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// ---- assertions --------------------------------------------------------------

// expectConstraint runs fn in a transaction, commits, and requires the
// statement or the COMMIT (for deferred triggers) to fail on the named constraint.
func expectConstraint(t *testing.T, pool *pgxpool.Pool, constraint string, fn func(pgx.Tx) error) {
	t.Helper()
	err := runTx(pool, fn)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("expected violation of %s, got %v", constraint, err)
	}
	if pgErr.ConstraintName != constraint {
		t.Fatalf("expected violation of %s, got constraint=%q code=%s msg=%s", constraint, pgErr.ConstraintName, pgErr.Code, pgErr.Message)
	}
}

func expectAppendOnly(t *testing.T, pool *pgxpool.Pool, sql string) {
	t.Helper()
	err := runTx(pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), sql)
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Hint != "append_only_violation" {
		t.Fatalf("expected append-only violation for %q, got %v", sql, err)
	}
}

func runTx(pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}
