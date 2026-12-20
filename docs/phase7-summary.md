# Phase 7 summary: recovery optimization

Educational simulation. Results are SIMULATED RECOVERY PLANS on a snapshot; nothing settles, and baseline data
is never changed.

## What was built
- Stop A (Python): FIFO, PRIORITY and FEASIBLE_FIRST heuristics, a CP-SAT optimizer (OR-Tools 9.15, fixed
  seed, one worker, deterministic budget), a checker that replays every schedule, and a computed comparison.
- Stop B (Go):
  - migration 000013: run_id, problem_sha256, recovery_config with its sha256, outcome, runtime_ms; an
    all-or-none check; a deferred trigger that requires exactly 4 strategies per run;
  - `POST /scenarios/{id}/optimize`, `GET /scenarios/{id}/comparison`;
  - analyze accepts FEASIBLE_FIRST, and CP_SAT is an alias of optimize. Real batches still refuse
    FEASIBLE_FIRST and CP_SAT.

## Metric definitions (per strategy, from the replayed schedule, never from solver variables)
| metric | meaning |
|---|---|
| payments_total | payments that can settle + failed by the scenario + rejected on arrival |
| settled_count / unsettled_count | settled by the schedule / still waiting at the horizon |
| completion_basis_points | settled × 10000 ÷ payments_total (integer; 10000 = 100%) |
| total_delay_slots | Σ (settled slot − arrival slot) over settled payments |
| average_delay_milli_slots, max_delay_slots | over settled payments only; null if none settles |
| peak_liquidity_requirement_minor | Σ over banks of the peak net debit along the sequence (per bank in peak_liquidity_by_bank) |
| priority_weighted_lateness | Σ priority × slots late, over settled payments with a deadline |
| late_settled_count, unsettled_past_deadline_count | late settlements / unsettled with a deadline inside the horizon |
| recovery_slots, recovery_minutes | last settlement slot + 1, and that × slot_minutes |
| objective.total | delay×w_delay + lateness×w_lateness + liquidity units×w_liquidity + unsettled×w_unsettled (integers) |

`best_by_objective` is the lowest objective.total among strategies with a schedule that meet every requirement
(null if none). `optimizer_not_best` lists, by computation, every case where CP_SAT is not that best.

## The 40-payment cap
At most 40 payments that can settle per problem (`optimization_too_large`, 422). It comes from measured
solve times (docs/phase7-plan.md): typical solves stay well under 8 s with the 800 milli-unit deterministic
budget. The 15 s wall clock is a safety ceiling, not the normal case. The live dev data had 50 such payments,
so it was refused; the live example failed 10 payments through scenario disruptions to get down to 39.

## Tests (Stop B, on the existing clearset_test database)
- R14: the API stores exactly 4 rows per run; replay does not add rows; the DB refuses a 3-row run at commit and
  a half-filled row at once.
- R11: optimize and comparison change only the scenario tables.
- R16: a second optimize at capacity gets 429 with Retry-After; the service is called once.
- S14: a real CP_SAT schedule (9 settled, 1 unsettled) replayed in order through the real SettleOne: every
  scheduled payment SETTLED, the payer balance before each matched `payer_balance_before_minor`, and the final
  balances matched.

## Not tested
- The break-it checks for Stop B, the race-detector run, and a walkthrough script (skipped on request).
- S14 covers one network with no disruptions; dependencies, required-by-slot and slot capacity are checked
  only in the Python tests, not replayed through SettleOne.
- The R11, R14 and R16 tests use a stub service, so the Go side's checks of a real answer are covered only by
  S14 (which posts directly to the service) and the live run.
- Concurrent optimize calls racing a disruption (S11 for recovery rows) rely on the existing config-lock
  trigger and are not tested separately.
- No UI.
