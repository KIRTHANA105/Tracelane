# Known issues (deferred)

All data is simulated. This file lists the Phase 3 review findings that are **not fixed yet**, each with
the reason it was deferred. H1, H2, M1, M2 and M7 are fixed; see
[phase3-summary.md](phase3-summary.md#review-fixes-h1-h2-m1-m2-m7).

## Medium

| # | Issue | Why deferred |
|---|---|---|
| M3 (rest) | A **hard** kill (SIGKILL, crash, OOM, power loss) still leaves a running batch RUNNING until an operator calls mark-failed. A graceful stop is fixed: the batch ends FAILED with `RUN_INTERRUPTED`. | A safe automatic fix (a sweep at startup that fails RUNNING batches whose run lock is free) changes operator workflow; mark-failed already covers it, with a reason and an audit record. |
| M4 | L12 (a payment is in at most one open batch) is enforced in the application only (advisory lock + query), not by a database constraint. | "Open" is a property of the batch, not of the membership row, so a plain constraint cannot express it; this needs a trigger or a denormalised column. Worth doing before Phase 4 adds a second writer (a consumer). |
| M5 | Attempts are not tied to batch membership in the database: `SettleOne` accepts any batch id, and `GetResults` can attribute a non-member's attempt wrongly, or panic (500) on a batch with no members. | Only tests call `SettleOne` with arbitrary ids; the API path always settles members of a RUNNING batch. Needs a composite foreign key and a guard in `GetResults`. |
| M6 | Integration tests share one database (`clearset_test`) and leave data behind; batch creation without ids sweeps every eligible payment, so tests depend on run order and cannot run in parallel. | Fixing it means a schema (or database) per test and reworking the helpers; the suite is reliable when run as documented (one package at a time). |

## Low

| # | Issue | Why deferred |
|---|---|---|
| L1 | The balance guard allows any balance write made from inside a trigger, not only from the ledger trigger. | No other trigger writes balances today; tightening it needs a session flag set only by the ledger trigger. |
| L2 | Top-ups have no cap; repeated large ones can overflow BIGINT on the funding account (shows as a 500). | Needs about 9.2 × 10¹⁸ paise of top-ups; a per-request and per-account cap fits with the auth/roles phase. |
| L3 | `bankState` in batch calculation hardcodes INR, while the executor uses the payment's currency. | Only INR exists in this simulation; fix with multi-currency support. |
| L4 | Batch `Get` and the settlement queue read in separate statements without one snapshot, so a concurrent change can give a momentarily inconsistent view. | Read-only and self-correcting on the next read; fix with a REPEATABLE READ read-only transaction. |
| L5 | The batch list computes a count and a sum subquery for every row. | Fine at simulation sizes (lists are paged, at most 100 rows); denormalise if it shows up in profiling. |
| L6 | `delay_ms` in results is measured from payment creation, not from the batch run, and api.md does not say so. | A definition choice that needs a decision; documenting or changing it is a small follow-up. |
| L7 | The L14 row in `phase3-plan.md` §1 omits CANCELLED; the `idempotency` package has no unit tests of its own. | Documentation and coverage only; the idempotency behaviour is covered by the payment and liquidity integration tests. |
| L8 | The liquidity and compensation endpoints have no authentication: anyone who can reach :8080 can create (simulated) money. | Accepted until the authentication phase; ports are bound to 127.0.0.1 only. |

## Phase 5 (graph analysis)

| # | Issue | Why deferred |
|---|---|---|
| G1 | The size limits are looser than what always fits. 5,000 banks with 20,000 payments takes about 12 s for the network view (timeout 10 s → 503). Very dense or very long networks near the limit can also exceed the 16 MB response cap (→ 502 `analysis_error`). | Both fail explicitly, and realistic sizes are far below (5,000 payments: under 0.5 s). Lower the limits or speed up the cycle search if Phase 6 needs big networks. |
| G2 | A total beyond int64 makes the service answer `amount_overflow`, which the API reports as a generic 502 `analysis_error`. | Needs more than 9,000 payments of the maximum amount. |
| G3 | One analysis process with no limit on simultaneous requests: several large analyses slow each other down and may time out (503). | Single-user demo; settlement and payments do not depend on it. |

## Environment notes
- On this machine (Windows host + Docker VM) timers can fire 250–450 ms late during scheduler pauses.
  Tests with tight deadlines must leave room for that (see `TestPoolWaitTimesOutWith503`).
