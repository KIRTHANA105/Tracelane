# ClearSet: Claude Code instructions

(Replace "ClearSet" with the final project name when decided.)

Simulated interbank clearing, settlement and dependency-aware recovery engine.
Educational simulation only. No real banks, no real money. Label all data as simulated.

## Read first
- docs/spec.md: full requirements
- docs/plan.md: build phases. Work on ONE phase at a time, only the one I name.
- docs/prompts.md: the prompts I use for each phase

## Stack (do not change without asking)
- frontend/: Next.js, TypeScript, Tailwind CSS, Recharts, React Flow
- backend/: Go, REST under /api/v1, PostgreSQL, Redis, Kafka
- analysis-service/: Python, FastAPI, NetworkX, Google OR-Tools CP-SAT
- Docker and Docker Compose
- Prefer slim or alpine base images (limited disk space on my laptop).
- Do not add Kafka or Redis until I ask for Phase 4.

## Hard rules
- Money is integer minor units. Never floats.
- Never mark a payment SETTLED without balanced ledger entries in the same DB transaction.
- The ledger is append-only. Fix errors with compensating entries.
- Balances can never go negative (enforce with DB constraints too).
- PostgreSQL is the source of truth. Redis and Kafka never are.
- Never claim Kafka gives exactly-once financial processing. Consumers must be idempotent.
- Graph reachability means "potential exposure", not a proven dependency.
- Never hardcode or fake optimizer or comparison results.
  If no schedule is feasible, return an explicit infeasible result with reasons.
- No dummy data in the UI. Every screen uses real API responses.
  No buttons that do nothing.
- Simulations run on snapshots and never modify baseline data.
- Simulations are deterministic for the same snapshot, config and seed.
- Secrets come from environment variables, never from source code.

## Workflow
1. Inspect the repo, then PLAN and wait for my approval before writing code.
2. Implement in small steps. Write tests together with the code.
3. Run the tests and the services. Show real output. Never say "should work".
4. When a phase is done, summarise what was built, what is untested, and known issues.
5. Do not start the next phase until I say so.
6. Explain major technical decisions briefly so I can defend them in an interview.

## Commands (update as they get created)
- First time: cp .env.example .env (then set POSTGRES_PASSWORD)
- Start everything: docker compose up --build
- Backend tests: cd backend && go test ./...
- Backend DB integration tests: set TEST_DATABASE_URL (database must end in _test, port 5433), then go test ./...
- Frontend checks: cd frontend && npm run lint && npm run build
- Analysis tests (in Docker, nothing installed on the host): docker build --target test -t clearset-analysis:test analysis-service && docker run --rm clearset-analysis:test
- Frontend: cd frontend && npm run dev
- Race detector (once per phase): see README "Tests" (golang:1.27-bookworm container, ~1.5 GB; remove the image and volumes afterwards)
- API walkthroughs: scripts/endpoints-phase2.sh, scripts/endpoints-phase3a.sh, scripts/endpoints-phase3b.sh, scripts/endpoints-phase5.sh, scripts/endpoints-phase6.sh BASE_URL TAG
