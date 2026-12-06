# Database design (Phases 1–2)

PostgreSQL 16 is the source of truth. Schema lives in `backend/migrations/`
(golang-migrate, each file wrapped in `BEGIN … COMMIT`, with matching `down`).

## Conventions

- IDs: `UUID DEFAULT gen_random_uuid()` (built into PostgreSQL 13+).
- Money: `BIGINT` integer minor units (paise). Never floating point.
- Enumerations: `TEXT` + `CHECK (… IN (…))` rather than PostgreSQL ENUM types,
  because CHECK lists are simpler to change in later migrations.
- Timestamps: `TIMESTAMPTZ`.
- Foreign keys: `ON DELETE RESTRICT` — financial history can't be deleted by cascade.

## Tables

| Migration | Tables |
|---|---|
| 000001 | `banks`, `accounts` |
| 000002 | `payments`, `idempotency_keys` |
| 000003 | `ledger_transactions`, `ledger_entries` (+ ledger and SETTLED triggers) |
| 000004 | `settlement_batches`, `settlement_attempts` |
| 000005 | `reconciliation_records` |
| 000006 | `scenarios`, `scenario_results` |
| 000007 | `audit_events` |
| 000008 | Phase 2 payment core: `audit_events.seq`, `payments.status_reason`, `banks.updated_at`, transition graph, guards (below) |

Columns added beyond the spec list: `settlement_batches.created_at` (ordering
before a batch starts); `audit_events.seq`, `payments.status_reason`,
`banks.updated_at` (migration 000008).

## Database-enforced invariants

| Invariant | Mechanism |
|---|---|
| Balances never negative | `CHECK (available_balance >= 0)`, `CHECK (reserved_balance >= 0)` |
| One account per bank per currency | `UNIQUE (bank_id, currency)` |
| Duplicate payment detection | `UNIQUE (payer_bank_id, external_ref)` |
| Positive amounts, payer ≠ payee, priority 1–5, valid status | CHECK constraints on `payments` |
| Ledger entry is one-sided | `CHECK` exactly one of debit/credit is > 0 |
| Ledger is append-only | `BEFORE UPDATE OR DELETE` and `BEFORE TRUNCATE` triggers raise |
| Audit log is append-only | same triggers on `audit_events` |
| Ledger time can't be backdated | `BEFORE INSERT` trigger sets `created_at := now()` |
| Every ledger transaction balanced, ≥ 2 entries | `DEFERRABLE INITIALLY DEFERRED` constraint triggers, checked at COMMIT |
| No double settlement | partial unique index: one `SETTLEMENT` ledger transaction per payment |
| `SETTLED` ⇒ ledger in the same DB transaction | deferred constraint trigger on `payments` (below) |
| Only allowed status transitions | `BEFORE UPDATE` trigger calls `payment_transition_allowed(from, to)`; the same graph as `internal/payment/statemachine.go`, compared by a test for all 64 pairs |
| New payments start at RECEIVED | `BEFORE INSERT` trigger (`payments_initial_status`) |
| Payment identity immutable (external_ref, payer, payee, amount, currency, created_at) | `BEFORE UPDATE` trigger (`payments_immutable_fields`) |
| `bank_code` immutable | `BEFORE UPDATE` trigger (`banks_immutable_fields`) |
| REJECTED / HELD / DELAYED / FAILED say why | `CHECK` `payments_status_reason_required` |
| Amount ≤ 10¹⁵ minor units | `CHECK` `payments_amount_max` |
| `updated_at` always current | `BEFORE UPDATE` trigger `set_updated_at()` on `payments` and `banks` |
| History has a strict order | `audit_events.seq BIGINT GENERATED ALWAYS AS IDENTITY` |

### Why deferred triggers for balancing

A transfer is written as several rows (a transaction header and ≥ 2 entries).
Checking balance after each row would reject every valid transfer half-way.
Deferring the check to COMMIT lets the application insert rows one by one while
guaranteeing that no unbalanced transaction can ever be committed.

### How "same DB transaction" is detected

`now()` in PostgreSQL returns the transaction start time and is constant for the
whole transaction. Ledger `created_at` is forced to `now()` by a trigger, so
`ledger_transactions.created_at = now()` inside the deferred check means "written
by this transaction". This also works inside savepoints (unlike comparing
`xmin` to the current transaction ID). The check also requires the settlement
debits to equal `payments.amount_minor`.

## Known gaps (scheduled)

- `scenarios.base_snapshot_id` is a plain UUID; the `snapshots` table and FK come in Phase 6.
- `batch_payments` (batch membership) and the simulated funding-source account come in Phase 3.
- `audit_events.actor` is plain text until users/auth exist.

## Phase 2 notes

- **Why `seq`:** `now()` is identical for every row written in one transaction, so a payment's
  creation history (PAYMENT_CREATED, RECEIVED→VALIDATED, VALIDATED→QUEUED) all share one timestamp.
  `seq` (identity, cannot be set by clients) gives their exact order.
- **Two layers for transitions:** Go checks the graph first so the client gets a clear 409; the DB
  trigger is defence in depth, so even a bug or a manual SQL change cannot make an illegal transition.
- **Concurrent status changes:** `UPDATE … WHERE id = $1 AND status = $expected`. If another
  transaction changed the status first, 0 rows match and the request gets 409 `stale_status`.
- **Idempotency and duplicates under concurrency:** both use `INSERT … ON CONFLICT DO NOTHING`.
  PostgreSQL makes a conflicting insert wait for the other transaction to finish, so the outcome
  is decided by the database, not by a check-then-insert race in Go.
