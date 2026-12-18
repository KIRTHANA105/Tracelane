# ClearSet

Simulated interbank clearing, settlement and dependency-aware recovery engine.

> **Educational simulation only.** No real banks, no real money. All data is simulated.

Status: **Phase 6 (Scenario simulation)** done, on top of Phases 1–3 and 5. Phase 4 (Kafka, Redis) is planned last.
- Phase 1: repository structure, Go API with health checks, PostgreSQL schema
  (12 tables with constraints and ledger invariants), Next.js status page, Docker Compose.
- Phase 2: REST APIs for banks, accounts and payments; strict validation;
  idempotent payment creation; duplicate detection; payment status transitions
  with history; operator HOLD/RELEASE/CANCEL; search, filters and pagination.
- Phase 3: double-entry append-only ledger with a simulated funding source (`SIMFUND`); idempotent
  liquidity top-up/withdraw; compensating corrections; clearing calculator (gross, bilateral and
  multilateral net); FIFO and PRIORITY planners; per-payment settlement with a fixed lock order;
  settlement batches (create, calculate, multi-pass run, results, cancel, mark a stale run failed);
  settlement queue, ledger and attempts endpoints. Invariants L1–L17 and their tests:
  [docs/phase3-summary.md](docs/phase3-summary.md).
- Phase 5: Python graph analysis service (NetworkX): payment network, potentially affected payments, bank
  exposure, cycles. Findings are *potential* exposure, never proof of a dependency:
  [docs/phase5-summary.md](docs/phase5-summary.md).
- Phase 6: what-if scenarios. A scenario stores a snapshot of the network, takes up to 20 disruptions (payment delay
  or failure, liquidity shock, bank outage, increased volume) and is simulated by the Python service with the
  FIFO or PRIORITY planner, never touching real data. Results are saved, hashed and replayable byte for byte;
  snapshots, scenarios and results are append-only: [docs/phase6-summary.md](docs/phase6-summary.md).

No frontend pages yet (Phase 8); no authentication yet; no Kafka or Redis yet (Phase 4).

API reference: [docs/api.md](docs/api.md). Database: [docs/database.md](docs/database.md).
Assumptions: [docs/assumptions.md](docs/assumptions.md).

## Repository layout

| Path | What |
|---|---|
| `backend/` | Go REST API (`/api/v1`), SQL migrations, tests |
| `frontend/` | Next.js + TypeScript + Tailwind UI |
| `analysis-service/` | Python FastAPI service: graph analysis (stateless, called only by the backend) |
| `infrastructure/postgres/` | Postgres init script (creates `clearset_test`) |
| `docs/` | Spec, build plan, prompts, database design, API, assumptions, phase plans and summaries |
| `scripts/` | curl walkthroughs of the API against a running stack |

## Prerequisites

- Docker Desktop (with Compose v2)
- Go 1.27+ (to run backend tests on the host)
- Node.js 22+ (to run the frontend outside Docker)

## Start everything

```bash
cp .env.example .env          # then change POSTGRES_PASSWORD (letters/digits only)
docker compose up --build
```

| Service | URL |
|---|---|
| Frontend (status page) | http://localhost:3000 |
| API liveness | http://localhost:8080/api/v1/health |
| API readiness | http://localhost:8080/api/v1/ready |
| PostgreSQL | `localhost:5433` (5433 avoids a local Postgres on 5432) |

Startup order: `postgres` (healthy) → `migrate` (applies migrations, exits 0) →
`backend` (healthy) → `frontend`. `analysis` starts on its own; while it is down only `/api/v1/analysis/*`
answers 503.

- `/api/v1/health` — liveness: 200 if the process is serving. Does not touch the DB.
- `/api/v1/ready` — readiness: 200 only if the DB answers and the schema is at the
  expected migration version (not dirty); otherwise 503 with per-check results.
  The backend's Docker healthcheck uses `/ready`, so `docker compose ps` shows it **unhealthy** while
  PostgreSQL is down. Docker does not restart it for that; it recovers by itself when the DB is back.
  PostgreSQL has `restart: unless-stopped`.

Stop: `docker compose down`. Delete all local data too: `docker compose down -v`.

### Try the API (simulated data)

```bash
API=http://localhost:8080/api/v1      # or http://localhost:3000/api/v1 through the frontend proxy
A=$(curl -s -X POST $API/banks -H 'Content-Type: application/json' -d '{"bank_code":"SIMA0001","name":"Simulated Bank A"}' | jq -r .id)
B=$(curl -s -X POST $API/banks -H 'Content-Type: application/json' -d '{"bank_code":"SIMB0001","name":"Simulated Bank B"}' | jq -r .id)
for b in $A $B; do curl -s -X POST $API/accounts -H 'Content-Type: application/json' -d "{\"bank_id\":\"$b\",\"currency\":\"INR\"}"; done
curl -s -X POST $API/payments -H 'Content-Type: application/json' -H 'Idempotency-Key: demo-1' \
  -d "{\"external_ref\":\"SIM-0001\",\"payer_bank_id\":\"$A\",\"payee_bank_id\":\"$B\",\"amount_minor\":1000000,\"currency\":\"INR\"}"
curl -s "$API/payments?bank_id=$A&status=QUEUED"
```

### Endpoint walkthrough scripts

`scripts/` holds bash scripts that call every endpoint of a phase with curl and print each request, status and
(truncated) response. They need `bash` (Git Bash on Windows), `curl` and `python`, and write **simulated** data
into the running stack's database. Pass the base URL and a short tag that keeps bank codes unique (use a new
tag each run):

```bash
scripts/endpoints-phase2.sh  http://localhost:8080 R1   # health, banks, accounts, payments, idempotency, actions
scripts/endpoints-phase3a.sh http://localhost:8080 R1   # batches: create, calculate, multi-pass run, results
scripts/endpoints-phase3b.sh http://localhost:8080 R1   # liquidity, compensation, queue, ledger, attempts, cancel, mark-failed
scripts/endpoints-phase5.sh  http://localhost:8080 R1   # graph analysis; stops the analysis service briefly to show the 503
scripts/endpoints-phase6.sh  http://localhost:8080 S1   # what-if scenarios: snapshot, disruptions, analyze, replay, lock
scripts/endpoints-phase3b.sh http://localhost:3000 R2   # the same through the frontend proxy
```

`endpoints-phase3b.sh` uses `docker compose exec postgres psql` once, to simulate a server crash in the middle
of a batch run (set `DOCKER` if `docker` is not on your PATH).

## Tests

```bash
# Unit tests (no database needed)
cd backend && go test ./...

# Including PostgreSQL integration tests (needs `docker compose up postgres`).
# Destructive: drops and recreates the schema in clearset_test only.
# bash:
export TEST_DATABASE_URL="postgres://clearset:<password>@localhost:5433/clearset_test?sslmode=disable"
# PowerShell:
#   $env:TEST_DATABASE_URL = "postgres://clearset:<password>@localhost:5433/clearset_test?sslmode=disable"
cd backend && go test ./... -v
```

Analysis service (in Docker, nothing installed on the host):
`docker build --target test -t clearset-analysis:test analysis-service && docker run --rm clearset-analysis:test`.

The Go tests that call the real analysis service (graph analysis, replay S5, races, the S6 conformance test, which
takes about 5 minutes) are **skipped** unless `ANALYSIS_TEST_URL` is set:

```bash
docker compose build analysis
docker run -d --rm --name clearset-analysis-test -p 127.0.0.1:8001:8000 clearset-analysis:dev
export ANALYSIS_TEST_URL=http://localhost:8001      # then go test ./...; afterwards: docker stop clearset-analysis-test
```

Frontend: `cd frontend && npm run lint && npm run build`.

**Race detector** (once per phase). It needs cgo, so it runs in a Linux Go container against the test database
on the host. (With the real analysis service as well, add
`-e ANALYSIS_TEST_URL=http://host.docker.internal:8001`.) The image is about 1.25 GB, plus about 0.23 GB of module and build caches in two named volumes:

```bash
docker run --rm -v "$PWD/backend:/src" -w /src \
  -v clearset-race-gomod:/go/pkg/mod -v clearset-race-gocache:/root/.cache/go-build \
  -e TEST_DATABASE_URL="postgres://clearset:<password>@host.docker.internal:5433/clearset_test?sslmode=disable" \
  golang:1.27-bookworm go test -race -count=1 ./...
# free the space afterwards:
docker rmi golang:1.27-bookworm && docker volume rm clearset-race-gomod clearset-race-gocache
```

## Running pieces on the host (optional)

```bash
docker compose up -d postgres
cd backend && DATABASE_URL=... go run ./cmd/server migrate up && DATABASE_URL=... go run ./cmd/server
cd frontend && npm install && npm run dev      # BACKEND_URL defaults to http://localhost:8080
```

## Key design decisions (Phase 1)

- **Money is `BIGINT` minor units** (paise). No floats anywhere.
- **Financial invariants are enforced by PostgreSQL**, not only by Go code:
  non-negative balances (CHECK), append-only ledger and audit log (triggers),
  balanced double-entry transactions (deferred constraint trigger, checked at
  COMMIT), at most one settlement per payment (partial unique index), and a
  payment can become `SETTLED` only in the same DB transaction that writes its
  balanced settlement ledger entries for exactly the payment amount.
  See [docs/database.md](docs/database.md).
- **Migrations** are SQL files embedded in the Go binary (golang-migrate) and
  run by a one-shot `migrate` service before the API starts.
- **Liveness vs readiness** are separate so a DB outage reports "not ready"
  instead of getting the API restarted.
- **Frontend → backend** goes through a Next.js route handler proxy that reads
  `BACKEND_URL` at request time: no CORS, backend address never sent to the browser.

## Key design decisions (Phase 2)

- **Idempotency key stored in the same DB transaction as the payment.** A failed
  request leaves no key behind; concurrent requests with the same key are
  serialised by PostgreSQL (`INSERT … ON CONFLICT DO NOTHING` waits), not by Go code.
- **Fingerprint of the normalised request**, so formatting differences replay
  but a different amount or bank is rejected (422).
- **Duplicate detection by a unique constraint** `(payer_bank_id, external_ref)`, race-free.
- **One code path for status changes** (`payment.Transition`): graph check, then a
  conditional `UPDATE … WHERE status = $expected` (detects concurrent changes),
  then the history row, all in one transaction. The DB enforces the same graph.
- **Keyset pagination** (`created_at, id`) instead of OFFSET: stable while rows are inserted.
- **Valid-but-refused payments are stored as REJECTED (201)**, invalid requests are
  not stored at all (400). See [docs/assumptions.md](docs/assumptions.md).

## Key design decisions (Phase 3)

- **Balances change only through the ledger.** A database trigger applies each entry to its account, and
  any other balance write is rejected. The funding source (`SIMFUND`) is the only account that may go
  negative, so all balances sum to 0, which is easy to check.
- **The database checks the shape of every ledger transaction at COMMIT.** A settlement is exactly a payer
  debit and a payee credit of the payment amount. A liquidity change is one participant account against the
  funding source. A correction is an exact mirror of its original.
- **One settlement per DB transaction, one global lock order:** payment → banks → accounts, each sorted by id.
  The payment row lock stops double settlement and re-checks the status; the sorted account locks make
  deadlocks impossible. Concurrency tests prove both, and removing either safeguard makes them fail.
- **A reversed settlement stays SETTLED, with `reversed: true`.** A correction is refused if it would make a
  participant negative.
- **Batches freeze their schedule at calculate.** Planners are pure functions, so a run is deterministic.
  Runs go in passes until nothing more settles. Netting is calculated and shown, not used to move money.
- **A running batch holds a session advisory lock**, which PostgreSQL drops if the server dies. That makes
  "mark a stale run failed" safe without guessing from timeouts.
- **Runs are asynchronous and capped.** `POST .../run` answers 202 and the client polls the batch. At most
  2 runs at once (429 beyond that) and a 25 s deadline on every request (503 `service_busy`), so runs can
  never take every database connection. A row lock that stays busy past 5 s becomes a not-settled attempt,
  not a failed batch. Deferred review items are in [docs/known-issues.md](docs/known-issues.md).
