# Phase 3 (Financial engine): approved plan

Status: **done** (summary: [phase3-summary.md](phase3-summary.md)). Phase 4 not started.
Read with `CLAUDE.md`, `docs/phase2-plan.md`, `docs/database.md`, `docs/api.md`, `docs/assumptions.md`.
All data is simulated.

Scope: double-entry ledger (append-only, corrections by compensating entries), clearing and netting,
liquidity-aware settlement inside DB transactions, settlement queue and attempts, settlement batches,
`batch_payments`, and a simulated funding-source system account.

## Decisions taken at approval
1. New endpoints not in the spec are approved: liquidity top-up/withdraw, compensate a ledger
   transaction, `GET /payments/{id}/attempts`.
2. Funding source: a **system bank `SIMFUND`** with one `FUNDING_SOURCE` account per currency. That
   account may go negative (its balance is minus all money issued), so **all balances sum to 0**.
3. A compensated (reversed) settlement leaves the payment **SETTLED**; the API derives
   `reversed: true` from the ledger and the reversal appears in the payment's history.
   No new REVERSED status. (Documented in `docs/assumptions.md`.)
4. Phase 3 settles **per payment (gross)**, with repeated passes. Netting is calculated and shown only.
5. Run `go test -race` in a `golang:1.27-bookworm` container once per phase.
6. `reserved_balance` stays unused and at 0 in Phase 3.
7. (a) **A compensating transaction must not push any participant account below zero** (see §3a).
8. (b) **The reason of an already-DELAYED payment is updated without a status transition** (see §3b).

## 1. Invariants and the tests that prove them

| # | Invariant | Layer | Test |
|---|---|---|---|
| L1 | Every ledger transaction balances (debits = credits, ≥ 2 entries) | DB (Phase 1) | Phase 1 tests; after every scenario a query finds no unbalanced transaction |
| L2 | Balances only change through ledger entries; accounts open at 0 | **DB trigger (new)** | direct `UPDATE accounts SET available_balance` rejected; insert with non-zero balance rejected; after each test every balance = Σcredits − Σdebits |
| L3 | Money is conserved: all balances incl. the funding source sum to 0 | L1 + L2 | checked after concurrency and liquidity tests |
| L4 | A participant balance never goes negative, even under concurrency | DB CHECK + row locks | **Test A**: payer has ₹1,000; 30 concurrent ₹100 settlements → exactly 10 SETTLED, 20 DELAYED, balance 0, **zero DB errors** |
| L5 | No double settlement | payment row lock + Phase 1 unique index | **Test B**: 20 goroutines settle one payment → 1 SETTLED attempt, 19 SKIPPED, one SETTLEMENT ledger transaction |
| L6 | No deadlocks when settlements cross in opposite directions | fixed lock order (§2) | **Test C**: 50 rounds of A→B and B→A at once over 4 banks → zero `40P01`, L1–L4 hold |
| L7 | A settlement is exactly a payer debit and a payee credit for the payment amount, in the same DB transaction as SETTLED | DB (extends Phase 1 trigger) | direct SQL settling into the wrong account or with one leg → rejected at COMMIT |
| L8 | A payment that cannot settle stays in the queue (DELAYED) with a reason; no money moves | app | insufficient liquidity → DELAYED, `INSUFFICIENT_LIQUIDITY: …`; inactive bank → `PAYER_BANK_NOT_ACTIVE`/`PAYEE_BANK_NOT_ACTIVE`; balances unchanged |
| L9 | Every attempt is recorded, numbered 1, 2, 3… per payment with no gaps, also under concurrency | app + unique `(payment_id, attempt_no)` | attempt numbers checked after tests A and B |
| L10 | Corrections are compensating transactions that exactly mirror the original; at most one per original; a correction cannot be corrected | **DB (new)** | compensate → debits/credits swapped, balances restored; second → 409; non-mirroring direct SQL → rejected at COMMIT; correcting a correction → rejected |
| L10a | **A correction never pushes a participant account below zero** | app check under lock (409) + DB CHECK backstop | see §3a |
| L11 | Liquidity top-ups/withdrawals are balanced against the funding account; withdrawals cannot overdraw; idempotent | app + DB | balanced transaction, conservation holds; overdraw → 409 and nothing written; same key+body replays, different body → 422 |
| L12 | A payment is in at most one open batch | advisory lock + query | two concurrent batch creations share no payment and together contain every eligible one |
| L13 | Clearing arithmetic is exact and deterministic | pure Go | unit tests (spec example: gross 170, net 30; §5 example); property test over 1,000 seeded random sets: Σnet = 0, multilateral ≤ bilateral ≤ gross, identical output for identical input |
| L14 | Batch status rules CREATED → CALCULATED → RUNNING → COMPLETED / FAILED | conditional UPDATE | two concurrent runs → one success, one 409; run before calculate → 409 |
| L15 | Settlement is deterministic for the same batch, balances and strategy | pure planner | FIFO/PRIORITY ordering unit tests; same scenario run twice on fresh banks → identical attempt sequence |
| L16 | Settlement re-checks the payment under lock | payment row lock | payment HELD after calculate → its attempt is SKIPPED, no money moves |
| L17 | SETTLED payments ⇔ SETTLEMENT ledger transactions | DB + query | after all tests the two sets are equal |
| L18 | **A DELAYED payment's reason changes only through the reason-update path, which writes history** | app + DB guard | see §3b |

## 2. Settlement transaction and lock order

One short DB transaction per payment:
```
BEGIN; SET LOCAL lock_timeout = '5s'
 1. SELECT payment … FOR UPDATE                     -- one settler per payment (L5, L16)
    not QUEUED/DELAYED → attempt SKIPPED; COMMIT
 2. SELECT banks … ORDER BY id FOR SHARE
    payer/payee not ACTIVE → DELAYED + reason (L8)
 3. SELECT the 2 accounts … ORDER BY id FOR UPDATE   -- lower UUID first: deadlock avoidance (L6)
 4. payer.available < amount → DELAYED + INSUFFICIENT_LIQUIDITY (L8)
 5. ledger SETTLEMENT: debit payer, credit payee (trigger moves balances, L2)
 6. Transition → SETTLED; attempt SETTLED (attempt_no = max + 1, safe under the payment lock, L9)
COMMIT  -- deferred checks: balanced (L1), settlement legs (L7), compensation mirror (L10)
```
Global lock order everywhere: **payment → banks (by id) → accounts (by id)**. Liquidity and compensation
lock only accounts, sorted by id. Bank PATCH locks only the bank; payment actions lock only the payment.
No automatic deadlock retry: test C must prove there are none.

## 3. A payment that cannot settle

| Situation | Payment | Attempt |
|---|---|---|
| payer balance < amount | QUEUED → DELAYED, or reason update if already DELAYED (§3b) | `QUEUED`, full reason |
| payer/payee bank PAUSED or OFFLINE | same, `PAYER_BANK_NOT_ACTIVE` / `PAYEE_BANK_NOT_ACTIVE` | `QUEUED`, full reason |
| payment no longer QUEUED/DELAYED | unchanged | `SKIPPED`, `PAYMENT_NOT_ELIGIBLE: status HELD` |

Attempt result `QUEUED` = "not settled, still queued". DELAYED payments are picked up by later batches
(DELAYED → SETTLED is in the graph).

**Multi-pass run:** repeat the remaining payments in planned order until a pass settles nothing
(≤ one pass per payment). Every attempt records `pass_no`.

**Reason texts.** The payment's `status_reason` holds the *stable cause*, e.g.
`INSUFFICIENT_LIQUIDITY: payer SIMA0001 needs 1000000`. The attempt's `reason` holds the full detail,
including the balance seen at that moment: `INSUFFICIENT_LIQUIDITY: payer SIMA0001 needs 1000000, available 400000`.

### 3a. Compensation must not make a participant negative
- Compensating transaction T: lock every account in T (sorted by id, `FOR UPDATE`), compute each
  account's effect of the mirror entries (original debit becomes credit and vice versa).
- If any **participant** account would end below 0 → **409 `compensation_insufficient_balance`**,
  message *"reversing this transaction would make account … negative"*, `details.accounts` =
  `[{account_id, bank_code, required_minor, available_minor}]`. Nothing is written (no ledger rows, no audit).
  The funding-source account is exempt (it may be negative by design).
- Backstop: the participant `available_balance >= 0` CHECK would reject the same write.
- Typical case: B received ₹100 from A and has paid it on. To reverse, an operator first tops up B.
- **Tests:** A→B ₹100 settled; B→C ₹100 settled (B = 0); compensate A→B → 409 with
  `required_minor 10000, available_minor 0`; ledger count, balances and payment unchanged.
  Top up B ₹100 → compensate succeeds, A and B restored. Same rule for compensating a top-up whose money
  was spent. Direct SQL mirror that would go negative → check violation.

### 3b. Updating the reason of a DELAYED payment
The graph has no DELAYED → DELAYED edge, and none is added: a reason change is not a status change.
- New function `payment.UpdateReason(ctx, tx, id, status, reason, trigger, actor)`:
  `UPDATE payments SET status_reason = $3 WHERE id = $1 AND status = $2 AND status_reason IS DISTINCT FROM $3`.
  The status does not change, so the transition rule (which only fires when the status differs) is untouched.
- It writes an audit row in the same transaction: action **`STATUS_REASON_CHANGED`**,
  before `{status: DELAYED, status_reason: old}`, after `{status: DELAYED, status_reason: new, trigger: SETTLEMENT_ATTEMPT}`.
- No row changes if the reason text is the same, so repeated failures for the same cause do not flood the
  history; each attempt is still recorded in `settlement_attempts`.
- **DB guard (migration 000009):** if the status is unchanged but `status_reason` changes, the status must be
  `DELAYED` (constraint name `payments_reason_change`). HELD/REJECTED/FAILED reasons can't be rewritten.
- **In history** (`GET /payments/{id}/history`) it appears as:
  `{"action":"STATUS_REASON_CHANGED","from_status":"DELAYED","to_status":"DELAYED","status_reason":"PAYER_BANK_NOT_ACTIVE: …","trigger":"SETTLEMENT_ATTEMPT"}`.
- **Tests:** DELAYED for liquidity → payer bank paused → next run → one new history row as above;
  another run with the same cause → no new history row, one more attempt. Direct SQL changing the reason
  of a HELD payment → rejected; of a DELAYED payment → allowed.

## 4. Strategies (planner / executor split)
```go
type Planner interface {
    Strategy() string
    Plan(s Snapshot) (Schedule, error) // pure: no DB, deterministic
}
```
| Strategy | Phase | Order |
|---|---|---|
| FIFO | 3 | `created_at`, `id` |
| PRIORITY | 3 | priority desc, deadline asc (none last), `created_at`, `id` |
| FEASIBLE_FIRST | 7 | simulate the snapshot, choose a settleable payment each step |
| CP_SAT | 7 | Python service returns a Schedule or an explicit infeasible result |

The executor re-checks everything under lock, so a planner can only choose a poor order, never break an
invariant. Until Phase 7, FEASIBLE_FIRST and CP_SAT → 422 `strategy_not_available`.

## 5. Gross vs net clearing
For the batch's payments, integer minor units, output sorted by `bank_code`:
- gross per bank: `gross_out`, `gross_in`; **total gross** = Σ amounts
- bilateral net per pair: `|A→B − B→A|`; total = Σ over pairs
- multilateral net per bank: `gross_in − gross_out` (Σ = 0); **total net** = Σ of negative positions
- coverage per bank: `available_balance`, `net_position`, `shortfall = max(0, −net − available)`
- savings = gross − net, percentage by integer arithmetic to 2 decimals

Example A→B 100, B→A 70, B→C 50, C→A 40:

| Bank | gross_out | gross_in | net |
|---|---|---|---|
| A | 100 | 110 | +10 |
| B | 120 | 100 | −20 |
| C | 40 | 50 | +10 |

Gross 260; bilateral 120 (A→B 30, B→C 50, C→A 40); multilateral net 20; saving 240 (92.30%).
Spec example A→B 100, B→A 70: gross 170, net 30.

## 6. Migration 000009_financial_engine
- `banks.is_system`; seeded system bank `SIMFUND`. `accounts.kind` (`PARTICIPANT` | `FUNDING_SOURCE`);
  non-negative check for participants only; one funding account per currency (seeded for INR).
  System banks cannot be patched, get new accounts, or be a payment's payer or payee.
- Balances from the ledger: `AFTER INSERT` trigger on `ledger_entries` applies `credit − debit`; a guard
  rejects any other balance change (`pg_trigger_depth()`) and non-zero opening balances.
- `ledger_transactions.compensates_id` (unique; required iff COMPENSATION; cannot point to a COMPENSATION)
  and `description`; deferred mirror check at COMMIT (L10).
- L7 added to the deferred SETTLED check (exactly two entries: payer debit, payee credit).
- `payments_guard_update`: reason-only changes allowed only while DELAYED (§3b).
- `batch_payments (batch_id, payment_id, added_at)`, PK on the pair, index on `payment_id`.
- `settlement_attempts.pass_no`; result may be `SKIPPED`.
- Phase 1/2 tests that inserted funded accounts directly now fund through the ledger.

## 7. Endpoints (under /api/v1)
| Method | Path | Notes |
|---|---|---|
| POST | `/accounts/{id}/liquidity` | `{direction: TOP_UP\|WITHDRAW, amount_minor, reason}`, requires `Idempotency-Key` |
| POST | `/clearing/batches` | `{strategy, batch_ref?, payment_ids?}`; default: all QUEUED/DELAYED not in an open batch |
| GET | `/clearing/batches`, `/clearing/batches/{id}` | detail: members and, once calculated, clearing results |
| POST | `/clearing/batches/{id}/calculate` | CREATED → CALCULATED; gross, bilateral, net, coverage |
| POST | `/settlement/batches/{id}/run` | synchronous; summary |
| GET | `/settlement/batches/{id}/results` | attempts, settled/unsettled counts and amounts |
| GET | `/settlement/queue` | QUEUED/DELAYED payments with latest attempt reason; paginated |
| GET | `/settlement/ledger` | transactions with entries; filters `account_id`, `payment_id`, `type`; paginated |
| POST | `/settlement/ledger/{id}/compensate` | `{reason}`; 409 `compensation_insufficient_balance` (§3a) |
| GET | `/payments/{id}/attempts` | for the Phase 8 payment page |

Idempotency moves into a shared `internal/idempotency` package (payments and liquidity).

## 8. Build order (stop after steps 1 and 3 for commits)
1. Migration 000009 + ledger core (post transaction, liquidity, compensation incl. §3a) + DB rules; fixtures fund through the ledger.
2. Concurrency tests A, B, C (+ attempt numbering) written first, run against a deliberately **naive settler**
   (no explicit locks, liquidity read unlocked, entries in payer-then-payee order); show the real failures.
3. Real executor (§2, §3, §3b); tests pass.
4. Clearing calculator and planners with unit and property tests.
5. Batches, run, results, queue, ledger, compensate endpoints; `/payments/{id}/attempts`.
6. Docs (api, database, assumptions, README), `go test` with DB, `-race` in container, Docker rebuild,
   curl on :8080 and :3000.

## 9. `-race`
Run once per phase in `golang:1.27-bookworm` (the race detector needs cgo/glibc; local MinGW gcc 6.3 cannot
build it), connecting to `host.docker.internal:5433`. Estimated 1.3–1.5 GB on C: (image + caches); measured
on first run. `docker builder prune` can reclaim ~2.9 GB of old build cache.

## Out of scope for Phase 3
Batch-level net settlement, reservations (`reserved_balance`), Kafka/Redis (Phase 4), frontend pages (Phase 8),
FEASIBLE_FIRST/CP_SAT (Phase 7), authentication.
