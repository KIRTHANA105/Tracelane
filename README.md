# ClearSet

Simulated interbank clearing, settlement and dependency-aware recovery engine.

> **Educational simulation only.** No real banks, no real money. All data is simulated.

Status: **Phase 2 (Payment core)** done on top of Phase 1 (Foundation).
- Phase 1: repository structure, Go API with health checks, PostgreSQL schema
  (12 tables with constraints and ledger invariants), Next.js status page, Docker Compose.
- Phase 2: REST APIs for banks, accounts and payments; strict validation;
  idempotent payment creation; duplicate detection; payment status transitions
  with history; operator HOLD/RELEASE/CANCEL; search, filters and pagination.
  No frontend pages yet (Phase 8); no authentication yet.

API reference: [docs/api.md](docs/api.md). Assumptions: [docs/assumptions.md](docs/assumptions.md).

## Repository layout

| Path | What |
|---|---|
| `backend/` | Go REST API (`/api/v1`), SQL migrations, tests |
| `frontend/` | Next.js + TypeScript + Tailwind UI |
| `analysis-service/` | Python FastAPI service (placeholder until Phase 5) |
| `infrastructure/postgres/` | Postgres init script (creates `clearset_test`) |
| `docs/` | Spec, build plan, prompts, database design, API, assumptions, phase plans |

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
`backend` (healthy) → `frontend`.

- `/api/v1/health` — liveness: 200 if the process is serving. Does not touch the DB.
- `/api/v1/ready` — readiness: 200 only if the DB answers and the schema is at the
  expected migration version (not dirty); otherwise 503 with per-check results.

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

Frontend: `cd frontend && npm run lint && npm run build`.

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
