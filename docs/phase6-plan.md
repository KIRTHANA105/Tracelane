# Phase 6 (Scenario simulation): plan

All data is simulated. Approved on 2026-12-13 with the five defaults in §8. Stops A (Python simulator) and B (Go API, migration
000012) are built; the changes decided at Stop B are marked **(changed at Stop B)**. See
[phase6-summary.md](phase6-summary.md).

## 1. Invariants and tests

| # | Invariant | Test | Stop |
|---|---|---|---|
| S1 | A scenario never changes baseline data | checksum every table before and after create, disrupt, analyze and replay, per disruption type; only `snapshots`, `scenarios`, `scenario_results`, `audit_events` may differ | B |
| S2 | Snapshots are consistent | take snapshots while batches settle; balances in each sum to the same total | B |
| S3 | Snapshots and results are immutable | PostgreSQL rejects UPDATE, TRUNCATE, and DELETE outside the controlled path (§3); a wrong hash is rejected on insert | B |
| S4 | Same inputs give byte-identical results | 200 random cases, run twice, lists shuffled, and in processes with different `PYTHONHASHSEED` | A |
| S5 | Replay reproduces the saved result | same SHA-256, also after baseline data changed and after a restart | B |
| S6 | The simulator matches the real executor | randomized conformance test (§5) | B |
| S7 | Money is exact | replay of the attempt log: no overdraft; final total = starting total − shocks | A |
| S8 | Each payment settles at most once; FAILED and REJECTED never settle | every random case | A |
| S9 | No disruption means disrupted = baseline | property test | A |
| S10 | "Affected" comes only from comparing the two runs | independent recomputation from the attempt log; hand-worked examples | A |
| S11 | Saved results belong to the saved config | disruption after the first analysis gives 409, also when the two race; DB-enforced | B |
| S12 | Limits fail explicitly, never with a partial result | one over each limit gives 422 and saves nothing | A (service), B (API) |
| S13 | The snapshot cap is safe **(changed at Stop B)** | at the cap, 409 `snapshot_limit_reached` and nothing written; concurrent creations cannot pass the cap; there is no delete or purge endpoint, and the database refuses DELETE | B |

## 2. Snapshot storage (migration 000012)

- `snapshots`: id, as_of, bank and payment counts, the exact JSON bytes (`BYTEA`, because JSONB reorders keys)
  and their SHA-256, checked by a constraint.
- `scenarios.base_snapshot_id` becomes a foreign key (`ON DELETE RESTRICT`); seed, horizon and slot length added.
- `scenario_results`: append-only; engine version and result hash added.
- Contents: snapshot v1 with all participant banks and balances, and the VALIDATED, QUEUED, HELD and DELAYED
  payments.
- Caps: 1,000 banks, 5,000 payments, 4 MB per snapshot; **1,000** stored snapshots (`SCENARIO_MAX_SNAPSHOTS`,
  **changed at Stop B**, was 200). Over a cap is an error; nothing is truncated. The 4 MB cap cannot be reached
  with 1,000 banks and 5,000 payments (about 2.1–2.7 MB at most); it stays as a guard.
- A scenario can reuse a snapshot (`base_snapshot_id` in the request).

## 3. At the snapshot cap

**(changed at Stop B)** There is **no delete or purge endpoint**: snapshots, scenarios and results are append-only,
and the database refuses DELETE. `POST /scenarios` without `base_snapshot_id` returns 409 `snapshot_limit_reached`
with `details {limit, stored}` and a message that says what to do (reuse a snapshot with `base_snapshot_id`, or raise
`SCENARIO_MAX_SNAPSHOTS`) and writes nothing. Reusing a stored snapshot, analyzing and replaying still work. The
count is checked under an advisory lock, so concurrent requests cannot pass the cap.

Resolving it (**proposed; to be confirmed before Stop B**, because it adds two endpoints):

A purge of unreferenced snapshots alone would free nothing: a snapshot is created together with its scenario,
and the approved endpoints cannot delete a scenario. So:

1. `DELETE /scenarios/{id}` with a required reason removes the scenario and its results. The audit event
   `SCENARIO_DELETED` keeps the name, snapshot id and hash, disruption config, seed and every result hash.
2. `POST /snapshots/purge` removes only snapshots that no scenario references (the foreign key enforces it)
   and writes `SNAPSHOT_PURGED` with each snapshot's hash, in the same transaction.

Both run in a transaction that sets a local flag that the append-only triggers require for DELETE. UPDATE and
TRUNCATE stay forbidden always. Raising `SCENARIO_MAX_SNAPSHOTS` is the other way out.

## 4. Simulation semantics

Implemented in `analysis-service/simulation/` as a pure function (`POST /v1/simulate`).

- **Time:** a slot is one batch run: apply the slot's events, then make passes until one settles nothing.
  Default 10 slots (maximum 50) of 60 simulated minutes. Slots without an event are skipped.
- All disruptions start at slot 0, before any settlement. The baseline is the same run with none.
- `PAYMENT_DELAY {payment_id, delay_slots}`: HELD until slot k (k < horizon); keeps its arrival order.
- `LIQUIDITY_SHOCK {bank_id, amount_minor}`: balance removed for good; more than the balance is refused.
- `BANK_OUTAGE {bank_id, duration_slots}`: OFFLINE from slot 0, then back. Settled payments stay settled;
  others wait with the executor's reason.
- `PAYMENT_FAILURE {payment_id}`: FAILED for good.
- `INCREASED_VOLUME {count, min_amount_minor, max_amount_minor, spread_slots}`: payer, payee, amount, priority
  and arrival slot from SHA-256(seed, snapshot hash, index); ACTIVE banks only; to or from an offline bank it
  is REJECTED, as at creation.
- Delay and failure target only QUEUED or DELAYED payments. At most 20 disruptions, one per type and target,
  one volume increase; a payment cannot be both delayed and failed.
- **Delay** = settled slot − arrival slot; unsettled payments have none and are counted separately. Deadlines
  are only flagged, as in the real executor.
- **Affected** (`SIMULATION_CONFIRMED`): `NO_LONGER_SETTLES`, `SETTLES_LATER` (a later slot, not a later
  pass) or `NOW_SETTLES`, each `TARGETED` (named by a delay or failure, touches the outage bank, or paid by
  the shocked bank) or `KNOCK_ON`. Phase 5 `POTENTIAL_EXPOSURE` of delayed and failed payments is reported
  separately with the overlap; it never feeds into "affected".
- At most **25,000** attempts across both runs (422 `simulation_too_large`) **(changed at Stop B, was 50,000)**:
  measured, a response costs about 192–207 bytes per attempt plus about 7.5 MB that does not depend on attempts;
  the worst case at 25,000 attempts is 12.2 MB (73% of the Go client's 16 MiB cap), while 50,000 projects to
  17.4 MB (103%). The limit was lowered, the cap was not raised.
- `POST /v1/validate` (added at Stop B) checks disruptions against a snapshot without simulating, so the API
  refuses a disruption that could never be analyzed when it is added.

## 5. Conformance test (S6): how each disruption is applied to the real system

This section is to be repeated in the test's doc comment and in `docs/phase6-summary.md`.

The test builds a seeded network in a throwaway `_test` database, analyzes it through the API and the real
Python service, then copies the database twice (`CREATE DATABASE … TEMPLATE`). Copy 1 gets one batch run
(baseline). Copy 2 gets the steps below and one batch (create, calculate, run) per slot that has an event.

| Disruption | Applied to the real system as |
|---|---|
| Payment delay | `HOLD` action before the slot 0 batch; `RELEASE` action before the batch of slot k |
| Liquidity shock | ledger withdrawal (`POST /accounts/{id}/liquidity`) before the slot 0 batch |
| Bank outage | `PATCH /banks/{id}` to OFFLINE before slot 0; back to ACTIVE before the return slot |
| Payment failure | `payment.Transition` to FAILED inside the test: no API or operator action reaches FAILED |
| Increased volume | real `POST /payments`, one per generated payment in index order, before the batch of its arrival slot |

Compared: every attempt (order, pass, result, reason), final statuses and reasons, final balances.
20 seeds × FIFO and PRIORITY; the test fails if the seeds do not cover all five types.

**It cannot cover:**
- lock timeouts, lock conflicts and other concurrent writers during a run, and interrupted or FAILED runs;
- the generation of extra payments itself: the test creates what the simulator generated (S4 covers
  determinism), and the real ids and timestamps differ;
- runs over 1,000 payments: a real batch holds at most 1,000, while a simulated slot takes every waiting
  payment (up to the snapshot's 5,000). Above 1,000 the simulator does not correspond to any single real batch;
- simulated time: slots are imitated by a sequence of batches; deadline flags and delays are not executor
  behaviour;
- the affected list and metrics (S10), and skipping quiet slots (a Python test);
- reasons on payments that are never attempted.

## 6. Endpoints (Stop B)

`POST /scenarios`, `GET /scenarios`, `GET /scenarios/{id}` (`?strategy=` adds the schedule),
`POST /scenarios/{id}/disruptions` (409 after the first analysis), `POST /scenarios/{id}/analyze`
(`{strategy}`: FIFO or PRIORITY). At most 2 simulations run at once (`SCENARIO_MAX_CONCURRENT_SIMULATIONS`); another
is refused with 429 `simulation_capacity_reached` and `Retry-After: 5` **(added at Stop B)**. The first analysis saves the result (201); a later one recomputes and
compares hashes (200, `replay.matches`), adding only an audit event when identical and a row when not.
`/optimize` and `/comparison` are Phase 7.

## 7. Build order

- **Stop A (done):** simulator, five disruptions, affected payments, S4 and S7–S10, break-it checks.
- **Stop B (done):** migration, endpoints, S1–S3, S5, S6, S11–S13, walkthrough script, race detector, docs, and a
  break-it check that S6 catches a changed executor rule. To settle there: a simulate response can reach about
  11 MB or more (measured 10.7 MB at 43,600 attempts) against the Go client's 16 MB cap and 10 s timeout.

## 8. Approved defaults

1. Config is locked after the first analysis.
2. An identical replay adds an audit event, not a second result row.
3. Caps: 1,000 banks, 5,000 payments, 4 MB per snapshot, ~~200~~ 1,000 snapshots, ~~50,000~~ 25,000 attempts (see
   §2 and §4).
4. A shock larger than the bank's balance is refused.
5. Horizon 10 slots of 60 minutes.
