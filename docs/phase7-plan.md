# Phase 7 (Recovery optimization): plan

All data is simulated. Approved on 2026-12-20 with decisions 1–5 as recommended, plus three additions (payment cap
from measured solve times, image size before and after OR-Tools, a computed comparison). Stop A (Python strategies
and optimizer) is built; Stop B (Go endpoints, migration 000013, docs, conformance) is next. Changes made while
building Stop A are marked **(changed at Stop A)**.

## 1. Invariants and tests

| # | Invariant | Test | Stop |
|---|---|---|---|
| R1 | All four strategies run on the same problem, unchanged | one `problem.sha256` per result; one Problem object reaches every strategy and is equal before and after (`test_all_four_strategies_see_the_same_unchanged_problem`); the hash covers seed, horizon, slot length, disruptions, recovery config and weights, not the solver budget | A |
| R1b | With no extras, the heuristics agree with Phase 6 | same settled sequence and counts as `/v1/simulate`'s disrupted run (180 comparisons) | A |
| R2 | Every schedule passes the independent checker | 300 random problems × 4 strategies; `compare.recover` refuses a failing schedule; checker mutation test; break-it checks | A |
| R3 | CP-SAT objective = brute-force optimum | 400 tiny instances (≤ 6 payments, ≤ 3 slots) with every option; OPTIMAL required; solver objective = documented objective of its schedule (R3b); OPTIMAL ≤ any heuristic that meets the requirements (R3c) | A |
| R4 | Identical inputs give identical bytes | same process, shuffled lists, fresh processes with PYTHONHASHSEED 0, 1, 4242; covers OPTIMAL and budget-stopped answers | A |
| R5 | INFEASIBLE comes with reasons and never a schedule | brute force agrees on infeasibility; the conflict alone is infeasible; minimal when it says so; each relaxation checked by brute force; static findings each a proof | A |
| R6 | No false optimality claim; the optimizer can lose | OPTIMAL only when proven; budget-stopped answers report bound and gap; a fixture where it loses on the objective | A |
| R7 | Money is exact | no overdraft, final total = opening total, amounts over the bound refused (422), never rounded | A |
| R8 | Hard and soft are separate | without requirements the optimizer is never INFEASIBLE | A |
| R9 | Only declared dependencies constrain | the recovery package never imports `graph` or NetworkX (AST test) | A |
| R10 | Limits fail loudly | over the payment cap, money bound, bad config: 422 and nothing computed | A (service), B (API) |
| R11 | The baseline is never modified | table checksums, as S1 | B |
| R12 | Phase 6 is unaffected | the 179 Phase 5/6 tests pass unchanged (FIFO and PRIORITY take the same code path) | A |
| R13 | Conformance with the real executor | S14: CP_SAT and FEASIBLE_FIRST schedules replayed through `settlement.SettleOne` | B |
| R14 | Storage | four rows in one transaction, append-only, replay rules | B |
| R15 | Wall-clock runtime is outside the hashed bytes | `timing` is a sibling of `result`; identical result bytes across calls | A (service), B (storage) |
| R16 | Concurrency cap | 429 as Phase 6 | B |

## 2. The problem

One frozen `Problem` built from the scenario (snapshot, disruptions, seed, horizon, slot length) and the recovery
config. It is the **disrupted** timeline (decision 2): shocks lower opening balances, an outage makes a bank
unavailable until its return slot, failed payments cannot settle, delayed payments not before their release slot,
generated payments not before their arrival slot (and are rejected if a bank is not ACTIVE then).

- **Eligible payments:** QUEUED and DELAYED snapshot payments that are not failed, plus generated payments that are not
  rejected. HELD payments in the snapshot are excluded, as in Phase 6.
- **Modeled dependency** (decision 4): only one the request declares, `{payment_id, depends_on_payment_id}`: the
  payment settles only after the other, earlier in the order (same slot allowed). Graph reachability never creates a
  constraint. Funding chains need no declaration: the liquidity constraint models them.
- **Requirements:** `required: [{payment_id, by_slot?}]` and `hard_deadlines` (every payment whose deadline slot is
  inside the horizon must settle by it). The only source of INFEASIBLE.
- **Deadline slot:** the last slot still on time, `floor((deadline_at − as_of) / slot_minutes)`; negative when already
  past. This matches Phase 6's `deadline_missed`.

## 3. The CP-SAT model (decision 1)

Variables, constraints and the objective are documented in `analysis-service/recovery/cpsat.py` and
`recovery/objective.py`. In short:

- `at[i,t]` (settles in slot t; only for allowed slots), `x[i]`; `b[i,j]` order of interacting pairs; `pos[i]` keeps
  the order acyclic inside a slot; `y[q,p]` = q settled before p; `peak[b]`, `units[b]`.
- **Hard:** liquidity before every settlement; banks ACTIVE; earliest slot; slots non-decreasing along the order;
  dependencies; slot capacity; requirements.
- **Objective (minimized, integers):** delay `W_delay·(s − a)`; lateness `W_lateness·priority·max(0, s − d)`;
  unsettled `W_unsettled·priority + W_delay·(H − a) + W_lateness·priority·max(0, H − d)` (never cheaper than settling in
  the last slot, apart from liquidity); liquidity `W_liquidity·Σ_b ceil(peak_b / unit)`, unit = ceil(total eligible
  amount / 1000). Defaults 1, 10, 1000, 1.
- Order inside a slot is modeled because FIFO and PRIORITY recycle money between passes; without it the optimizer
  would lose for a modeling reason. Every heuristic schedule is a valid model schedule, so an OPTIMAL objective is
  never worse than a heuristic that meets the requirements (tested, R3c).

## 4. FEASIBLE_FIRST

Within a slot, repeatedly: of the payments that can settle right now (banks ACTIVE, dependencies settled, capacity
left, enough liquidity), settle the best by
1. deadline slot reached (settling later adds lateness), 2. higher priority, 3. earlier deadline slot (none last),
4. unblocks more waiting payments of its payee that are short of liquidity now, 5. smaller amount, 6. arrival order.

Then one not-settled attempt for each payment still waiting, with the executor's reason. Bounded by
`MAX_WORK = 3,000,000` candidate checks (422 `simulation_too_large`). Also available in `/v1/simulate` (analyze).

## 5. Determinism (decision 2)

One worker, `random_seed = seed mod (2³¹ − 1)`, a **deterministic-time** budget, no logging. The wall-clock limit is a
safety ceiling shared by every solve of a request; a result it cuts is marked `reproducible: false` and the comparison
notes it. Model built in a fixed order (payments sorted by id). **(changed at Stop A)** The budget is set in
thousandths of a unit (`deterministic_budget_milli`, 10–2,000, default from the measurement below), because one unit
took 3.5–7 s of wall time on the development laptop. Proof: R4. Scope: same OR-Tools version, architecture and image;
`engine_version` (`rec-1+ortools-9.15.6755`) records the version.

## 6. Validation (decision 3)

`recovery/checker.py` replays a schedule with integer balances against every hard constraint and the requirements. It
shares no code with the model. Every strategy's schedule goes through it; a violation, a CP_SAT schedule that misses a
requirement, or a solver objective different from the documented objective is an internal error (500), never a
result. Conformance with the Go executor is Stop B (S14).

## 7. Infeasibility (decision 4)

Outcomes: `OPTIMAL`, `FEASIBLE` (stopped on the budget; bound and gap given), `INFEASIBLE` (proved),
`NO_SOLUTION_FOUND` (stopped, nothing found). The last two have `schedule: null`.

For INFEASIBLE: exact static findings first (failed or rejected payment, deadline already passed, before the earliest
slot, bank never ACTIVE in time, amount above everything the payer could receive, dependency cycle, capacity count);
then the solver's assumption core, shrunk by deletion (`conflict_minimal` true only if every group was shown
necessary); then each relaxation re-solved. **(changed at Stop A)** The explanation gets half of the optimizer's
budget, a quarter of it for the core and the rest over at most 30 checks; a check that runs out says `null`.

## 8. Comparison (addition 3)

`result.comparison`, computed only from the four blocks: per strategy `objective_total`, `requirements_met`,
`eligible_for_best`; `best_by_objective` among strategies with a schedule that meets the requirements (null if none;
ties list every strategy); `optimizer_is_best`; `optimizer_not_best[]` (`NO_SCHEDULE`, `LOWER_OBJECTIVE`,
`WORSE_ON_METRIC` per metric); `optimizer_notes[]` (`NOT_PROVEN_OPTIMAL`, `WALL_CLOCK_LIMIT`). Metric definitions are
in `recovery/metrics.py` and will be copied to `docs/api.md` at Stop B.

## 9. Real batches (decision 5)

`FEASIBLE_FIRST` and `CP_SAT` stay simulation-only: real batches keep returning 422 `strategy_not_available`.

## 10. OR-Tools image cost (addition 2)

See "Measured image size" below.

## Measured solve times

Measured on the development laptop (Windows, Docker Desktop), one worker, inside `clearset-analysis:test`,
random networks with disruptions (`tests/recovery_support.py`), horizon 10, 8 instances per size, deterministic
budget 800 milli-units. "Extras" = random dependencies, requirements, hard deadlines and slot capacity.

| Payments | No extras: proven optimal | No extras: wall time | Extras: outcomes | Extras: wall time |
|---|---|---|---|---|
| 20 | 7 of 8 | 0.1–0.65 s (one budget stop at 1.9 s) | 8 optimal | 0.12–0.88 s |
| 30 | 7 of 8 | 0.3–3.0 s (one budget stop at 5.1 s) | 6 optimal, 1 infeasible, 1 budget stop | 0.02–2.7 s |
| 40 | 8 of 8 | 1.1–4.2 s | 4 optimal, 2 infeasible, 2 budget stops | 0.02–4.4 s |
| 50 | 5 of 8 | budget stops 5.0–7.1 s | 4 optimal, 4 budget stops | 0.8–6.1 s |
| 60 | 3 of 8 | up to 9.0 s | 3 optimal, 5 budget stops | 0.5–7.5 s |
| 80 | 1 of 8 | 5.0–9.2 s | | up to 9.2 s |
| 100 | 0 of 8 | 6.0–10.1 s | | up to 7.5 s |

One deterministic unit took 3.5–7 s of wall time here, more for larger models, so a fixed budget does not bound the
wall time on its own. **Decision (addition 1):** `MAX_RECOVERY_PAYMENTS = 40` (was 100), budget 800 milli-units.
At 40 payments the whole `/v1/recover` call (four strategies, plus the explanation when infeasible) took at most
3.0 s at horizons 10, 25 and 50 (18 runs), and no run needed the 15 s ceiling. 100 payments did not fit: most
solves stopped on the budget after 6–10 s with large gaps.

At the default budget, 40 problems of 38 payments gave 34 OPTIMAL and 6 FEASIBLE, and no heuristic beat the
optimizer's objective. The losing cases kept as fixtures (`tests/fixtures/optimizer_not_best.json`) come from a
search over 36-payment problems with a 20-milli budget: one where a heuristic has a lower objective, one where the
optimizer finds no schedule. The optimizer often loses on single metrics (for example peak liquidity), which
`WORSE_ON_METRIC` reports.

## Measured image size

| Image | Size |
|---|---|
| `clearset-analysis` runtime, committed HEAD (before) | 226.05 MB (226,053,162 bytes) |
| runtime with OR-Tools (after) | 525.54 MB (525,535,974 bytes): **+299.5 MB** |
| test stage (after) | 547.83 MB |

What the 299.5 MB is: `ortools` 80 MB (mostly the native solver library), `pandas` 81 MB, `numpy` 27 MB plus
`numpy.libs` 23 MB, the rest protobuf, absl-py, tzdata, dateutil. pandas and numpy cannot be left out: OR-Tools'
`cp_model.py` imports pandas at module load (`import pandas as pd`, line 62 in 9.15.6755; tried with `--no-deps`,
the import fails). pandas 3.1.2 ships no test suite. numpy's bundled tests (16 MB) are removed in the install
layer; nothing else is trimmed. Base image unchanged (`python:3.12-slim`; OR-Tools has no musl wheels, so alpine is
not an option).
