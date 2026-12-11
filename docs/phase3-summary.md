# Phase 3 (Financial engine): summary

All data is simulated. The design is in [phase3-plan.md](phase3-plan.md). The endpoints are in
[api.md](api.md), the schema in [database.md](database.md), and the decisions in [assumptions.md](assumptions.md).

**Built:**
- a double-entry, append-only ledger with a simulated funding source (`SIMFUND`);
- liquidity top-ups and withdrawals;
- compensating corrections;
- a clearing calculator (gross, bilateral and multilateral net) and FIFO and PRIORITY planners;
- per-payment settlement in short DB transactions with a fixed lock order;
- settlement batches: create, calculate, multi-pass run, results, cancel and mark-failed;
- the settlement queue, ledger and attempts read endpoints.

## Invariants and the tests that prove them

The `tests` package runs against PostgreSQL (`TEST_DATABASE_URL`). `assertLedgerConsistent`
(`backend/tests/ledger_test.go`) re-checks L1, L2, L3, L4 and L17 over the **whole** test database. It runs
at the end of the ledger, settlement, concurrency, race, batch and step-5b tests.

| # | Invariant | Enforced by | Proven by |
|---|---|---|---|
| L1 | Every ledger transaction balances, with ≥ 2 entries | DB deferred check `ledger_assert_valid` | `TestMigrationsAndInvariants` ("unbalanced … rejected at commit", "single-entry …", "no entries …"); `assertLedgerConsistent` |
| L2 | Balances change only through ledger entries; accounts open at 0 | DB triggers | `TestMigrationsAndInvariants` ("direct balance writes rejected"); `TestLedgerCore` ("L2 accounts must open at zero"); `TestAccounts` ("I12 …"); `assertLedgerConsistent` (every balance = Σcredits − Σdebits) |
| L3 | Money is conserved: all balances, funding source included, sum to 0 | L1 + L2 | `TestLiquidityL11` ("top up writes balanced entries and conserves money"); end of `TestCompensationL10`; `assertLedgerConsistent` |
| L4 | A participant balance never goes negative, also under concurrency | DB CHECK + account row locks | `TestConcurrencyA_NoOverdraft` (30 concurrent ₹100 settlements on ₹1,000: 10 settled, 20 delayed, zero DB errors); `TestMigrationsAndInvariants` ("negative available balance rejected") |
| L5 | No double settlement | payment row lock + unique index | `TestConcurrencyB_NoDoubleSettlement` (20 settlers, one payment: 1 SETTLED, 19 SKIPPED); "second SETTLEMENT for the same payment rejected" |
| L6 | No deadlocks when settlements cross | lock order payment → banks → accounts (by id) | `TestConcurrencyC_NoDeadlocks` (A→B and B→A at once: zero `40P01`) |
| L7 | A settlement is exactly a payer debit and a payee credit of the payment amount, in the same transaction as SETTLED | DB deferred check | `TestLedgerCore` ("L7 settlement legs …"); `TestSettlementExecutor` ("L7 …"); the SETTLED subtests of `TestMigrationsAndInvariants` |
| L8 | A payment that cannot settle stays queued (DELAYED) with a reason, and no money moves | executor | `TestSettlementExecutor` ("L8 insufficient liquidity …", "L8 inactive payee bank …") |
| L9 | Attempts are numbered 1, 2, 3… per payment with no gaps, also under concurrency | payment row lock + unique `(payment_id, attempt_no)` | `TestConcurrencyAttemptNumbering`; attempt numbers checked in `TestConcurrencyB_NoDoubleSettlement` |
| L10 | A correction exactly mirrors the original; at most one per original; a correction is never corrected | DB deferred check + `UNIQUE (compensates_id)` + row lock | `TestLedgerCore` ("L10 …" ×3, including concurrent and DB-level); `TestCompensationL10` (API, 8 concurrent → exactly one 201) |
| L10a | A correction never makes a participant account negative | app check under lock (409) + DB CHECK backstop | `TestLedgerCore` ("L10a …" ×3); `TestSettlementExecutor` ("L10a …"); `TestCompensationL10` ("409 when the payee no longer has the money") |
| L11 | Liquidity is balanced against the funding source, cannot overdraw, and is idempotent | app + DB deferred check + idempotency key | `TestLedgerCore` ("L11 …" ×4); `TestLiquidityL11` (balanced, conservation, overdraw 409 writes nothing, replay, 10 concurrent with one key → 1 transaction, key reuse 422) |
| L12 | A payment is in at most one open batch | **app only**: advisory lock + query | `TestBatchL12OneOpenBatchPerPayment` (concurrent creations share no payment and together cover every eligible one); `TestBatchCancel` (released after cancel) |
| L13 | Clearing arithmetic is exact and deterministic | pure Go, integers only | `internal/clearing`: `TestSpecExample`, `TestWorkedExample`, `TestPercentTruncatesWithoutFloats`, `TestOverflowIsAnError`, `TestPropertyRandomSets` (1,000 seeded sets: Σnet = 0, multilateral ≤ bilateral ≤ gross, byte-identical output) |
| L14 | Batch status rules; two concurrent runs → one runs, one 409 | conditional UPDATE + DB status graph + run lock | `TestBatchL14StatusRules`; `TestBatchCancel`; `TestBatchMarkStaleRunFailed` |
| L15 | Settlement is deterministic for the same batch, balances and strategy | pure planners, frozen schedule | `TestBatchDeterminismL15`; `internal/planner`: `TestFIFO`, `TestPriority`, `TestPropertyDeterministicPermutation` |
| L16 | Settlement re-checks the payment under lock | payment row lock | `TestL16HoldSettlementRace` (two transactions in a fixed order, both orders); `TestSettlementExecutor` ("L16 …") |
| L17 | SETTLED payments ⇔ SETTLEMENT ledger transactions | DB deferred check + query | `assertLedgerConsistent` (both directions, whole database) |

L18 (a DELAYED payment's reason changes only through the reason-update path, which writes history) is
proven by `TestLedgerCore` ("L18 …") and `TestSettlementExecutor` ("L18 … as it appears in history").

**Safeguards removed and shown to fail during the build:**
- unsorted account locks → 294 deadlocks (C);
- no payment row lock → B, L9 and the L16 race fail;
- no batch-creation advisory lock → L12 fails;
- no idempotency claim on liquidity → a replay funds the account again (L11).

Each safeguard was restored afterwards.

## How to run
- `cd backend && go test ./...`, with `TEST_DATABASE_URL` set for the database tests (see README).
- `go test -race ./...` runs once per phase in `golang:1.27-bookworm` (see README).
- `scripts/endpoints-phase3a.sh` and `scripts/endpoints-phase3b.sh` exercise every Phase 3 endpoint with curl.

## Not in Phase 3
- batch-level net settlement;
- reservations (`reserved_balance`);
- the FEASIBLE_FIRST and CP_SAT strategies (Phase 7);
- Kafka and Redis (Phase 4);
- frontend pages (Phase 8);
- authentication.
