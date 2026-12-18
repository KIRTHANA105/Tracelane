# Database design (Phases 1–3)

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
| 000009 | Phase 3 financial engine: `banks.is_system`, `accounts.kind`, `SIMFUND` funding source, balance trigger, ledger shape checks, `ledger_transactions.compensates_id` / `description`, `batch_payments`, `settlement_attempts.pass_no` |
| 000010 | Batch runs: `settlement_batches.calculated_at` / `clearing_result` / `schedule` / `failure_reason`, batch status graph, fixed membership, `settlement_attempts.seq`, attempts append-only |
| 000011 | Batch cancel: `CANCELLED` status, `cancel_reason` |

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

## Phase 3 notes

### Database-enforced invariants (added in 000009–000011)

| Invariant | Mechanism |
|---|---|
| Balances change only through ledger entries (L2) | `AFTER INSERT` trigger `ledger_entries_apply_balance` adds `credit − debit` to the account; `accounts_guard_update` rejects any other balance write (it allows only writes made from inside a trigger, `pg_trigger_depth() >= 2`) |
| Accounts open at 0 | `accounts_guard_insert` |
| Money is conserved (L3) | the `SIMFUND` system bank has one `FUNDING_SOURCE` account per currency (`accounts_one_funding_source_per_currency`), the only account allowed to go negative; every transaction balances, so all balances sum to 0 |
| Participant balances ≥ 0 (L4) | `accounts_available_non_negative`: `kind = 'FUNDING_SOURCE' OR available_balance >= 0` |
| Ledger shape (L1, L7, L10, L11) | deferred function `ledger_assert_valid`, run at COMMIT for every new ledger transaction: balanced with ≥ 2 entries; `SETTLEMENT` = exactly a payer debit and a payee credit of the payment amount, payment SETTLED; `LIQUIDITY_ADJUSTMENT` = one participant account against the funding source; `COMPENSATION` = the exact mirror of a non-compensation original, same payment |
| At most one correction per transaction | `UNIQUE (compensates_id)`; `compensates_id` set ⇔ type `COMPENSATION` |
| System bank cannot pay or be paid | `payments_guard_insert`; `banks_guard_system` keeps `SIMFUND` immutable and stops new system banks |
| DELAYED reason changes without a status change (L18) | `payments_guard_update` allows a reason-only update only while DELAYED; the app writes a `STATUS_REASON_CHANGED` history row |
| Batch status graph | `settlement_batch_transition_allowed` + `settlement_batches_guard_update` (identity fields immutable, every update a graph step); CHECKs tie timestamps, `clearing_result`, `schedule`, `failure_reason` and `cancel_reason` to the status |
| Batch membership fixed after creation | `batch_payments_guard_insert` (only while CREATED); `batch_payments` and `settlement_attempts` are append-only |
| Attempts have a global order | `settlement_attempts.seq` identity; `(payment_id, attempt_no)` unique |

**Not enforced in the database:** "a payment is in at most one open batch" (L12). A partial unique index
cannot express it, because "open" is a property of the batch row, not of `batch_payments`. Batch creation
serialises on a transaction advisory lock and then checks with a query. See `docs/assumptions.md`.

### Lock order
Every code path that locks more than one kind of row uses one global order:
**payment (`FOR UPDATE`) → banks (`FOR SHARE`, ascending id) → accounts (`FOR UPDATE`, ascending id)**.
Liquidity and compensation lock only accounts (compensation first locks the original ledger row). Because
everyone requests locks in the same order, a cycle of waits cannot form; the concurrency test with crossing
A→B / B→A settlements sees zero deadlocks. Each settlement sets `lock_timeout = '5s'`.

### Legacy balances
000009 found balances written before the ledger existed and posted an opening `LIQUIDITY_ADJUSTMENT` for each
from the funding source, so every balance equals Σcredits − Σdebits afterwards. Down/up cycles do not duplicate it.

### Advisory locks
- Batch creation: `pg_advisory_xact_lock` on one fixed key, so two creations never pick the same payments.
- Batch run: a session lock on `hashtextextended('settlement_batch_run:' || batch_id, 0)`, held on a dedicated
  pooled connection for the whole run. PostgreSQL releases it if the process dies, which is how
  `mark-failed` tells a crashed run from a slow one.

## Phase 6 notes (migration 000012)

- `snapshots`: `content` is the exact JSON as BYTEA (JSONB would reorder keys) and `content_sha256`, which a CHECK
  constraint compares with `sha256(content)`. A BEFORE INSERT trigger checks the shape (version 1, counts that match).
  Size 2 bytes to 4 MiB. Append-only: UPDATE, DELETE and TRUNCATE are refused by trigger.
- `scenarios`: `seed`, `horizon_slots` (1–50), `slot_minutes` (1–1440) added; `base_snapshot_id` is a foreign key
  `ON DELETE RESTRICT`; `disruption_config` is `{"disruptions": [...]}` with at most 20 entries. DELETE and TRUNCATE are
  refused. The only change allowed after creation is `disruption_config`, and only while the scenario has no result
  (`scenario_config_locked`, SQLSTATE 55000). The migration refuses to run if `scenarios` or `scenario_results` hold rows.
- `scenario_results`: engine version, the exact result bytes (at most 32 MiB), `result_hash` (checked against the bytes) and
  `config_sha256` (SHA-256 of the canonical config, from `scenario_config_sha256(jsonb)`). A BEFORE INSERT trigger locks
  the scenario `FOR SHARE` and refuses a result whose `config_sha256` is not the scenario's current one (S11).
  Append-only. Advisory lock per (scenario, strategy) while a result is saved; another one counts snapshots under the cap.
