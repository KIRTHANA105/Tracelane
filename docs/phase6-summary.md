# Phase 6 (Scenario simulation): summary

All data is simulated. A simulation is not a prediction about any real payment system. Plan and decisions:
this summary. Endpoints: [api.md](api.md#scenarios-what-if-simulation). Open items:
[known-issues.md](known-issues.md#phase-6-scenario-simulation).

## What was built

**Stop A (committed earlier): the Python simulator** (`analysis-service/simulation/`). A pure function of a snapshot,
a seed and up to 20 disruptions. It copies the Go settlement rules (FIFO and PRIORITY planners, passes until one settles
nothing, the executor's reasons), runs a baseline and a disrupted timeline, and reports which payments are
`SIMULATION_CONFIRMED` affected by comparing the two runs. Phase 5 *potential exposure* is reported separately.

**Stop B: the Go side.**
- **Migration 000012.** `snapshots` (exact bytes, SHA-256 checked by the database); `scenarios` get a seed, horizon and
  slot length, a foreign key to the snapshot and a guard trigger; `scenario_results` get the exact result bytes, their
  hash, the engine version and the hash of the config they were computed from. All three tables are append-only.
- **Five endpoints** under `/api/v1/scenarios`: create (takes a snapshot, or reuses one), list, get (`?strategy=` adds
  the stored result), add a disruption (checked against the snapshot by the new `POST /v1/validate`), analyze.
- **Replay.** Analyzing again recomputes and compares SHA-256. Identical: nothing new is stored, only an audit event.
  Different: both results are kept and the mismatch is flagged.
- **Limits that fail loudly.** 1,000 banks, 5,000 payments, 4 MB per snapshot, 20 disruptions, 25,000 attempts,
  1,000 stored snapshots (409 `snapshot_limit_reached`), 2 simulations at once (429 with `Retry-After`).
- `scripts/seed/seed.py` creates two scenarios and stores all four strategies for each.

## Decisions to defend

1. **Snapshots are stored as bytes, not JSONB.** JSONB reorders keys, so the stored value would no longer hash to the
   same digest. A CHECK constraint recomputes `sha256(content)`: a wrong hash cannot be inserted.
2. **Results are spliced, never re-encoded.** The API returns the service's bytes inside its own envelope, so the bytes
   a client sees are the bytes that were hashed and stored (S5).
3. **No delete or purge.** Append-only everywhere, and a cap with a clear 409 instead. Cost: the cap is permanent
   until raised (known issue S-1). Benefit: S3 and S5 need no exceptions.
4. **The config lock is enforced by the database (S11).** A trigger on `scenario_results` locks the scenario row
   `FOR SHARE` and compares config hashes; a trigger on `scenarios` refuses a config change once a result exists. The
   Go code checks too, for clear messages, but a race cannot get around the database.
5. **The attempt limit was lowered, not the client cap raised.** Measured: about 192–207 bytes per attempt plus
   about 7.5 MB that does not depend on attempts. At 25,000 attempts the worst case is 12.2 MB (73% of the 16 MiB
   cap, 2.4 s in the service); 50,000 projects to 17.4 MB (103%), so the original limit could not have fitted.
6. **Validation at add time.** `/v1/validate` runs the same checks as `/v1/simulate` without simulating, so a scenario
   cannot hold a disruption that could never be analyzed.

## Invariants and tests

| # | Invariant | Test (real output seen) |
|---|---|---|
| S1 | A scenario never changes baseline data | `TestS1ScenariosNeverChangeBaselineData`: every table checksummed before and after create, disrupt, analyze, replay, for each of the five types |
| S2 | Snapshots are consistent while batches settle | `TestS2SnapshotsAreConsistentWhileBatchesSettle`: 52 snapshots taken while 2 batches settled, 52 different open-payment counts seen |
| S3 | Snapshots, scenarios and results are immutable | `TestS3SnapshotsScenariosAndResultsAreImmutable` (PostgreSQL rejects UPDATE, DELETE, TRUNCATE; a wrong hash is rejected) |
| S4 | Same inputs, same bytes | Python suite (Stop A) |
| S5 | Replay reproduces the saved result | `TestS5ReplayReproducesTheSavedResult`: same SHA-256 after two replays, after the baseline changed (payments settled, a bank paused, money added, a payment arrived) and after a restart; a twin scenario with the disruptions added in reverse order gives the same hash |
| S6 | The simulator matches the real executor | `TestS6SimulatorMatchesTheRealExecutor`, below |
| S7–S10 | Money exact, settle once, no-op equals baseline, affected only from comparison | Python suite (Stop A) |
| S11 | A saved result belongs to the saved config | `TestS11…`: both race orders forced; real races (both outcomes seen: analysis first with disruption 409 `scenario_locked`, disruption first with analysis 409 `scenario_config_changed`); the database refuses on its own |
| S12 | Limits give 422 and save nothing | `TestS12…` (six limits, plus defaults with a real 1,000-bank network) |
| S13 | The snapshot cap is safe | `TestS13SnapshotCap`, `TestS13ConcurrentCreationsCannotPassTheCap`; `TestSimulationCapacityGives429WithRetryAfter` |

Also: `TestMigrationsAndInvariants` (up, down, up for 000012), config tests for the two new settings, and
`tests/test_simulation_limits.py` (worst-case response size, `/v1/validate`).

### S6: how each disruption is applied to the real system

20 seeds × FIFO and PRIORITY = 40 runs. Each builds a random network in a throwaway database, analyzes it through the
API and the real Python service, copies the database twice (`CREATE DATABASE … TEMPLATE`), runs one real batch in copy 1
(baseline) and applies the disruptions plus one real batch per simulated slot in copy 2.

| Disruption | Applied to the real system as |
|---|---|
| Payment delay | `HOLD` action before the slot 0 batch; `RELEASE` action before the batch of slot k |
| Liquidity shock | `POST /accounts/{id}/liquidity` (WITHDRAW) before the slot 0 batch |
| Bank outage | `PATCH /banks/{id}` to OFFLINE before slot 0; back to ACTIVE before the return slot |
| Payment failure | `payment.Transition` (QUEUED or DELAYED to FAILED), the real code's function, called from the test (no API reaches FAILED) |
| Increased volume | real `POST /payments`, in index order, before the batch of the arrival slot |

Compared: every attempt (slot, pass, payment, result, reason), final statuses (and the reason of payments that ended
DELAYED or REJECTED), every bank's final balance. The slots the simulator ran are recomputed from the disruptions and
must match. The test fails if the 20 seeds do not cover all five types (it logged:
`BANK_OUTAGE, INCREASED_VOLUME, LIQUIDITY_SHOCK, PAYMENT_DELAY, PAYMENT_FAILURE`).

**What S6 cannot cover:** lock timeouts, conflicts and concurrent writers; interrupted or FAILED runs; the generation
of the extra payments itself (S4 covers determinism); simulated time (deadline flags are not executor behaviour); the
affected list and metrics (S10); reasons of payments never attempted. **Batches are at most 1,000 payments:
simulated slots above that are not checked against the real executor**, because no real batch has that size. Payment
failure uses `payment.Transition`, not an end-to-end API path.

### Does S6 catch a broken rule? (break-it check)

I changed one executor rule inside the simulator (`engine.py`): stop after the first pass, instead of retrying until a
pass settles nothing. I rebuilt the analysis image and ran S6 on three seeds. It failed on all three, for example:

```
disrupted: attempts differ (simulator 35, real 37); first difference at #28:
  simulator: slot 1|pass 1|S6-00-014|QUEUED|INSUFFICIENT_LIQUIDITY: payer … needs 805, available 708
  real:      slot 0|pass 2|S6-00-014|QUEUED|INSUFFICIENT_LIQUIDITY: payer … needs 805, available 708
baseline: S6-01-004 ends SETTLED in the real system, DELAYED in the simulator
baseline: bank 7efdfd05-… balance: simulator 2290, real 3082
```

I restored the file (`cmp` against the saved copy: identical), rebuilt, and the same three seeds pass again.

## Results

| Check | Result |
|---|---|
| Python suite (Docker) | 179 passed |
| `go test ./...` with the database and the real service | run 1: all packages ok (tests package 359 s). Run 2 (after reformatting four test files): one failure, `TestS12…/snapshot_bytes`, a flaky test of mine (it assumed two snapshots of one network have the same byte size, but `as_of` loses trailing zeros). Fixed with a 20-byte margin; the subtest then passed 6 times in a row. **A third full run on the final files was stopped by you, so it was not done**: the final state is covered by run 1 plus the targeted reruns, not by one complete green run |
| `go vet ./...`, gofmt on the files I changed | clean |
| Docker rebuild (`docker compose up --build`) | postgres, analysis, backend healthy; migration 12 applied |
| Live walkthrough, restart | replay after `docker compose restart backend`: HTTP 200, `saved: false`, same hash (`58af7530972143f4…`), `replay.matches: true` |
| Race detector | see the end of this file |

## Not tested, and known issues

- The race detector run for this phase: see below.
- A worst-case simulation (24,947 attempts, 12.2 MB, 2.4 s in the service) is measured in Python and through a Go stub
  of the same size; it was not run through the whole stack under load.
- The 4 MB snapshot cap cannot be reached with the other caps (about 2.1–2.7 MB at most); its test lowers the limit.
- No frontend yet (Phase 8); `FEASIBLE_FIRST` and `CP_SAT` are Phase 7.
- Full list: [known-issues.md](known-issues.md#phase-6-scenario-simulation) (S-1 to S-8).

## Race detector

Not run yet at the time of writing: it needs the `golang:1.27-bookworm` image (about 1.25 GB), which I was asked to
download only with approval.
