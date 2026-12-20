# Tracelane analysis service (simulated)

Python 3.12, FastAPI and NetworkX. Graph analysis, scenario simulation and recovery optimization (OR-Tools CP-SAT) of the **simulated** payment network. Every
graph finding is *potential exposure*: a path in the graph shows where a delay could spread and never proves that one payment
depends on another.

The service is stateless: each request carries a full snapshot, nothing is stored, and there is no database
access. Only the Go backend calls it, over the internal Docker network. It has no authentication, so its port is
not published.

## Endpoints (internal)

| Method | Path | Body |
|---|---|---|
| GET | `/health` | |
| POST | `/v1/network` | `{snapshot}` |
| POST | `/v1/affected-payments` | `{snapshot, payment_id, max_depth?}` (`max_depth` 1–50) |
| POST | `/v1/bank-exposure` | `{snapshot, bank_id}` |
| POST | `/v1/simulate` | `{snapshot, strategy, seed, horizon_slots?, slot_minutes?, disruptions?}` |
| POST | `/v1/validate` | `{snapshot, seed, horizon_slots?, slot_minutes?, disruptions?}`: checks the disruptions like `/v1/simulate` and runs nothing |
| POST | `/v1/recover` | `{snapshot, seed, horizon_slots?, slot_minutes?, disruptions?, recovery?, settings?}`: FIFO, PRIORITY, FEASIBLE_FIRST and CP_SAT on the disrupted timeline, with a computed comparison (at most 40 payments that can settle) |

`/v1/simulate` runs a baseline and a disrupted timeline and returns both (attempts, outcomes, metrics, balances),
the `SIMULATION_CONFIRMED` affected payments and, separately, the potential exposure of delayed and failed
payments. It is deterministic: same request, same bytes. Semantics and limits: `docs/phase6-summary.md`.
The Go scenario endpoints call it (`docs/api.md`). At most 25,000 attempts per request (422
`simulation_too_large`): the worst case answers about 12 MB, inside the Go client's 16 MiB cap
(`tests/test_simulation_limits.py` measures it).

Snapshot v1 (`app/schemas.py`; built by `backend/internal/analysis/snapshot.go`):
```json
{"snapshot_version":1,"as_of":"2026-12-12T10:00:00Z","currency":"INR",
 "banks":[{"id","bank_code","name","status"}],
 "balances":[{"bank_id","currency","available_minor"}],
 "payments":[{"id","external_ref","payer_bank_id","payee_bank_id","amount_minor","currency","priority","status","deadline_at","created_at"}]}
```
Validation is strict: money must be a JSON integer, timestamps ISO-8601 strings with an offset, unknown fields,
self-loops, unknown banks and duplicate ids are refused. At most 5,000 banks and 20,000 payments. Errors use the
Go API's envelope; 422 codes are `validation_failed`, `payment_not_in_snapshot`, `payment_not_analyzable`,
`bank_not_in_snapshot` and `amount_overflow`.

## Code

| File | What |
|---|---|
| `app/main.py` | routes, error envelope, JSON encoder that refuses floats and integers beyond int64 |
| `app/schemas.py` | snapshot schema and cross-field checks |
| `graph/build.py` | `MultiDiGraph` keyed by payment id; `open_graph` keeps only open payments |
| `graph/reachability.py` | BFS (hops and paths), DFS, components |
| `graph/cycles.py` | cycle groups (strongly connected components) and a bounded cycle search |
| `graph/analyses.py` | the three analyses, the label and the disclaimer |
| `simulation/engine.py` | the Go executor's settlement rules, planners and multi-pass run, per time slot |
| `simulation/scenario.py` | disruption checks and seeded payment generation |
| `simulation/report.py` | baseline vs disrupted, affected payments, response |

- **Open** payments are VALIDATED, QUEUED, HELD and DELAYED. Only these are traversed.
- **Determinism:** banks and payments are always visited in id order, so the answer does not depend on input order.
- **Cycle limits:** 1,000 cycles, 10 banks per cycle, 200,000 steps for one bank. `truncated: true` means the
  list may be incomplete. Cycle groups are always complete.

## Tests

In Docker; nothing is installed on the host:
```bash
docker build --target test -t clearset-analysis:test analysis-service
docker run --rm clearset-analysis:test
```
Reachability, hop counts and cycles are compared with independent implementations in `tests/conftest.py` that
do not use NetworkX.

`httpx2` is a test-only dependency: Starlette's test client asks for it. It is not in the runtime image.
