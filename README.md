# Tracelane

A simulated interbank **clearing, settlement and dependency-aware recovery** engine. Banks hold liquidity,
payments queue up, a settlement engine moves money through a double-entry ledger, and when something goes wrong
(a liquidity shock, a delayed payment) Tracelane simulates the damage and compares four recovery strategies,
including a CP-SAT optimizer.

> **Educational simulation only.** No real banks, no real money. Every bank, balance and payment is simulated data.

## What it does

- **Payments and banks:** REST API with strict validation, idempotent payment creation, a payment status graph and
  a history of every change.
- **Ledger and settlement:** an append-only double-entry ledger. A payment is `SETTLED` only in the same database
  transaction that writes its balanced ledger entries. Balances can never go negative (a database constraint, not
  just Go code).
- **Clearing batches:** gross, bilateral and multilateral netting calculated and shown; settlement per payment in
  FIFO or PRIORITY order, in passes, with runs that survive busy rows and shutdowns.
- **Graph analysis:** NetworkX finds cycles and *potential* exposure (a path in the graph is where a delay could
  spread, never proof of a dependency).
- **What-if scenarios:** a stored snapshot of the network plus up to 20 disruptions, simulated deterministically
  (same snapshot, config and seed give byte-identical results, replayable by hash). Real data is never touched.
- **Recovery optimization:** FIFO, PRIORITY, FEASIBLE_FIRST and a CP-SAT optimizer on the disrupted timeline, with a
  computed comparison: best by objective, and every case where the optimizer is *not* best. If no schedule meets the
  requirements it returns an explicit INFEASIBLE with the blocking constraints, never a made-up answer.

## Architecture

```
 Browser
    |  http://localhost:3000
    v
+-------------------------+    /api/v1/* proxy     +--------------------------------------------+
| frontend (Next.js)      | ---------------------> | backend (Go, REST /api/v1)                 |
| pages + lib (pure logic)|                        |  payments, banks, accounts, ledger         |
+-------------------------+                        |  clearing, settlement executor, batch runs |
                                                   |  scenarios, optimize, comparison           |
                                                   +-----+------------------------------+-------+
                                                         | SQL (pgx)                    | HTTP, internal only
                                                         v                              v
                                            +---------------------------+   +-----------------------------+
                                            | PostgreSQL 16             |   | analysis-service (Python)   |
                                            | source of truth: ledger,  |   | FastAPI, NetworkX, OR-Tools |
                                            | constraints, triggers,    |   | stateless: gets a snapshot  |
                                            | snapshots, results        |   | in each request, stores     |
                                            +---------------------------+   | nothing                     |
                                                                            +-----------------------------+
```

PostgreSQL is the only source of truth. The analysis service is stateless and only the backend calls it.
(Kafka and Redis are planned for a later phase and are not part of this build.)

## Run it

Needs Docker Desktop (Compose v2). Nothing else has to be installed to run it.

```bash
cp .env.example .env            # then set POSTGRES_PASSWORD (letters and digits only)
docker compose up --build       # postgres -> migrate -> backend, analysis, frontend
python scripts/seed/seed.py     # fills an EMPTY database through the real API (Python 3 standard library only)
```

Open http://localhost:3000. The API is on http://localhost:8080/api/v1 (liveness `/health`, readiness `/ready`).

The seed creates 5 fictional banks, 35 payments, one settled batch and two scenarios with all four strategies
stored (`python scripts/seed/seed.py http://localhost:8080` is the default). Running it twice changes nothing: every
request has a fixed idempotency key, reference or name, so the second run replays what exists. It refuses to run if
the database holds other banks, because a scenario snapshot takes every open payment and the optimizer accepts at
most 40.

**Reset the dev database** (deletes all simulated data in the Docker volume, including the test database):

```bash
docker compose down -v && docker compose up --build
```

## A 6-step demo

1. **Overview** (`/`): five banks with their liquidity, recent payments and settlement progress, read live.
2. **Network** (`/network`): the flow map of banks and payments, and the banks "under pressure" (open outgoing
   payments above their liquidity). The seeded cycle EASTBK -> WESTBK -> CENTBK -> EASTBK is reported, as *potential
   exposure*, by `GET /api/v1/analysis/network` (the page does not draw cycles).
3. **Settlement** (`/settlement`): open the batch `SEED-BATCH-1`: its clearing figures, frozen schedule, passes and
   attempts. One payment stays unsettled because its payer cannot cover it.
4. **Scenarios** (`/scenarios`): open "Seed: liquidity shock at EASTBK" from Recent scenarios. See the before and
   after of the disruption and which payments it hit.
5. **Compare strategies** (same page): the table of FIFO, PRIORITY, FEASIBLE_FIRST and CP-SAT, the bar chart, the
   best strategy by objective, and the note when the optimizer is *not* best. Add a required payment or a
   dependency and run again; if no schedule can meet them, the optimizer says INFEASIBLE and lists why.
6. **Reports** (`/reports`): download the CSV files (exact integer paise and rupee decimals) or Print / Save as PDF.

## Tech stack

| Part | Technology |
|---|---|
| Frontend | Next.js (App Router), TypeScript, Tailwind CSS, plain SVG charts |
| Backend | Go, `net/http`, pgx, REST under `/api/v1`, embedded golang-migrate SQL migrations |
| Database | PostgreSQL 16 (constraints and triggers enforce the money rules) |
| Analysis | Python 3.12, FastAPI, Pydantic, NetworkX, Google OR-Tools CP-SAT |
| Packaging | Docker and Docker Compose, slim or alpine images |

## Honest limitations

- **Simulation only.** No real banks, money or payment rails. Results are plans on a stored snapshot, not predictions.
- **The optimizer takes at most 40 payments** that can settle in one problem (422 `optimization_too_large`). The cap
  comes from measured solve times; see [docs/phase7-summary.md](docs/phase7-summary.md). A solve can also stop at its
  budget and report FEASIBLE (not proven optimal); the response says so.
- **No authentication.** Every change is recorded with the actor `unauthenticated`. Do not expose it to a network.
- **No Kafka or Redis.** Everything is synchronous HTTP plus PostgreSQL.
- **Real batches use FIFO or PRIORITY only.** FEASIBLE_FIRST and CP_SAT are scenario strategies: they plan, they do
  not move money.
- **The concurrency guarantees are proven with database tests**, not formal proof: double settlement, lock order,
  idempotency races and scenario locking are tested against a real PostgreSQL. The Go race detector is run
  by hand once per phase, not in CI.
- **Seeded numbers are one example.** On the seed data the optimizer is best by objective, but not on every metric
  (see the comparison the seed prints).

## Tests

```bash
cd backend && go test ./...                      # unit tests; database tests are skipped without TEST_DATABASE_URL
cd frontend && npm run lint && npm run typecheck && npm test && npm run build
docker build --target test -t clearset-analysis:test analysis-service && docker run --rm clearset-analysis:test
```

Database integration tests are destructive and refuse to run unless the database name ends in `_test`
(the compose file creates `clearset_test` on port 5433):

```bash
export TEST_DATABASE_URL="postgres://clearset:<password>@localhost:5433/clearset_test?sslmode=disable"
cd backend && go test ./...
```

Tests that call the real analysis service are skipped unless `ANALYSIS_TEST_URL` is set (start the `analysis` image
with a published port and point the variable at it). The race detector needs cgo and runs in a Go container; the
exact command is in `CLAUDE.md`'s command list and the phase summaries.

API walkthrough scripts (`scripts/endpoints-phase*.sh BASE_URL TAG`) call every endpoint of a phase with curl and
print each request; they write simulated data into the running stack.

## Screenshots

_Placeholders: add images under `docs/screenshots/` and link them here._

| Screen | File |
|---|---|
| Overview | `docs/screenshots/overview.png` |
| Network graph | `docs/screenshots/network.png` |
| Settlement batch | `docs/screenshots/settlement.png` |
| Compare strategies | `docs/screenshots/compare-strategies.png` |
| Reports | `docs/screenshots/reports.png` |

## Project structure

| Folder / file | What it is |
|---|---|
| `CLAUDE.md` | The project's hard rules (integer money, append-only ledger, no fake results) and commands. |
| `docker-compose.yml` | Starts postgres, a one-shot migrate, backend, analysis and frontend. |
| `.env.example` | The settings you copy to `.env` (secrets come from the environment only). |
| **`backend/`** | The Go API. |
| `backend/cmd/server/main.go` | Entry point: `serve`, or `migrate up/down`. |
| `backend/migrations/` | Numbered SQL migrations: tables, constraints, triggers (ledger balance, append-only, locks). |
| `backend/internal/api/` | Shared HTTP plumbing: error envelope, strict JSON decoding, validation, keyset pagination. |
| `backend/internal/httpapi/router.go` | Wires every route, the 25 s request deadline and the shutdown behaviour. |
| `backend/internal/payment/` | Payment creation (idempotent), the status state machine, list and history. |
| `backend/internal/bank/`, `account/` | Banks and accounts; balances are never written directly. |
| `backend/internal/ledger/` | Double-entry ledger, liquidity top-up or withdraw, compensating corrections. |
| `backend/internal/settlement/executor.go` | Settles one payment in one DB transaction with a fixed lock order. |
| `backend/internal/clearing/`, `planner/` | Netting calculation, and the pure FIFO / PRIORITY ordering functions. |
| `backend/internal/batch/` | Batches: create, calculate, asynchronous multi-pass runs, capacity, mark-failed. |
| `backend/internal/analysis/` | Client and handlers for the Python service: snapshots and graph endpoints. |
| `backend/internal/scenario/` | Scenarios, disruptions, analyze, and `recovery.go` (optimize and comparison storage). |
| `backend/internal/idempotency/`, `audit/`, `db/`, `config/`, `health/` | Idempotency keys, audit events, pool and migrations, settings, health checks. |
| `backend/tests/` | Integration tests against real PostgreSQL (races, invariants, conformance of the simulator). |
| **`analysis-service/`** | The Python service. |
| `analysis-service/app/main.py`, `schemas.py` | FastAPI routes (`/v1/network`, `/v1/simulate`, `/v1/recover`...) and strict request models. |
| `analysis-service/graph/` | NetworkX graph build, cycles and reachability (potential exposure). |
| `analysis-service/simulation/engine.py` | The deterministic slot-by-slot settlement simulator used by scenarios. |
| `analysis-service/recovery/` | `problem.py` (the recovery problem), `heuristics.py`, `cpsat.py` (the optimizer), `checker.py` (replays every schedule), `objective.py`, `metrics.py`, `compare.py` (best strategy, not-best cases), `explain.py` (INFEASIBLE reasons). |
| `analysis-service/tests/` | Golden, property, determinism and brute-force tests. |
| **`frontend/`** | The Next.js UI. |
| `frontend/app/` | One folder per page, and the `/api/v1` proxy route to the backend. |
| `frontend/components/` | Page views (`pages/`), dashboard cards, forms, `scenario/CompareStrategies.tsx`. |
| `frontend/lib/` | Pure, unit-tested logic: `money.ts`, `report.ts` and `csv.ts` (exports), `recovery.ts`, `http.ts` (error messages), `jsonexact.ts` (exact big integers). |
| `frontend/tests/` | Node unit tests for `lib/`. |
| **`docs/`** | `spec.md` (requirements), `plan.md` (phases), `api.md` (every endpoint), `database.md`, `assumptions.md`, `known-issues.md`, and a plan and summary per phase. |
| **`scripts/`** | `seed/seed.py` (demo data through the API) and `endpoints-phase*.sh` (curl walkthroughs). |
| `infrastructure/postgres/` | Init script that creates the `clearset_test` database. |

Design decisions worth explaining: money is integer paise everywhere; PostgreSQL enforces the financial invariants
(non-negative balances, balanced ledger, append-only tables); idempotency keys are stored in the same transaction as
the payment; settlement locks payment, banks, then accounts in sorted order so deadlocks cannot happen; simulations
and optimizer runs are deterministic and their results are hashed so a replay can prove it matches. Details:
[docs/database.md](docs/database.md), [docs/api.md](docs/api.md), the phase summaries in `docs/`.
