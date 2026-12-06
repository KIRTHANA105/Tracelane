# Database design (Phase 1)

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

Columns added beyond the spec list: `settlement_batches.created_at` (ordering
before a batch starts).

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
- Payment state-transition rules (e.g. no `SETTLED → QUEUED`) are Phase 2 application logic.
- `audit_events.actor` is plain text until users/auth exist.
