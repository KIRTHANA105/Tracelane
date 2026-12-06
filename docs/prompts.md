# Claude Code Prompt Playbook

Save this as `docs/prompts.md` in your repo. Replace `[PROJECT_NAME]` with your final project name.

## How to use every prompt
1. Run `/clear` to start fresh.
2. Press Shift+Tab to enter plan mode.
3. Paste the prompt for the phase.
4. Read the plan, then approve or correct it.
5. After the build, run the review prompt (bottom of this file).
6. Commit: `git add . && git commit -m "phase N done" && git tag phase-N-done`

---

## Step 0: Session starter (paste at the start of every session)
```text
Read CLAUDE.md, docs/spec.md and docs/plan.md. We are building [PROJECT_NAME].
Work on ONE phase only: the one I name. Plan first and wait for my approval
before writing code. Never claim success without running the code and
showing real output.
```

## Step 1: Repository inspection + Phase 1 (Foundation)
```text
Inspect the repository and report: existing files and folders, available
development tools, missing dependencies. Then plan and implement PHASE 1
only:
- Monorepo: frontend/, backend/, analysis-service/, infrastructure/, docs/
- Go backend with /api/v1/health and /api/v1/ready
- Next.js + TypeScript + Tailwind frontend
- PostgreSQL in Docker Compose (use postgres:16-alpine)
- SQL migrations for all 12 tables with PKs, FKs, indexes, unique and
  check constraints
- .env.example, README start instructions
Run docker compose up, curl both health endpoints, open the frontend,
and show me the real outputs. List any issues.
```

## Step 2: Phase 2 (Payment core)
```text
Implement PHASE 2 only: banks and accounts APIs, payment creation,
validation, idempotency keys, duplicate detection, payment state
transitions, payment history, search and filtering.
Money is integer minor units, never floats.
First list the invariants and the tests that prove each one. Write tests
with the code, run go test ./..., and show the real output.
```

## Step 3: Phase 3 (Financial engine)
```text
Implement PHASE 3 only: double-entry ledger (append-only, compensating
entries for corrections), clearing and netting, liquidity-aware
settlement inside DB transactions, settlement queue and attempts.
Write the concurrency test FIRST: many concurrent settlements must never
produce a negative balance, a double debit, or an unbalanced ledger.
Show it failing, then implement until it passes. Show real test output.
```

## Step 4: Phase 5 (Graph analysis) - do this before Kafka
```text
Implement PHASE 5 only: Python FastAPI analysis service with NetworkX.
Build the payment graph from DB records, upstream/downstream analysis,
BFS/DFS reachability, cycle detection, bank exposure summaries.
Label findings "potential exposure", never "proven dependency".
Go calls the service over HTTP for now (no Kafka yet).
Add pytest tests using fixed fixtures and run them.
```

## Step 5: Phase 6 (Scenario simulation)
```text
Implement PHASE 6 only: scenario snapshots and the five disruption types
(delayed payment, liquidity shock, bank outage, payment failure, increased
volume). Simulations run on a snapshot and never modify baseline data.
They must be deterministic for the same snapshot, config and seed.
Add tests proving determinism and baseline isolation.
```

## Step 6: Phase 7 (Recovery optimization)
```text
Implement PHASE 7 only: FIFO, priority queue, feasible-first heuristic,
and the OR-Tools CP-SAT optimizer. Separate hard constraints from soft
penalties. If no feasible schedule exists, return an explicit infeasible
result with the constraints that block it. No hardcoded metrics.
Run all four strategies on the same scenario and show a real comparison
table, including any case where the optimizer does worse.
```

## Step 7: Phase 8 (Frontend), one page at a time
```text
Implement PHASE 8, starting ONLY with the Overview dashboard and Banks
page. Every screen uses real API responses. No buttons that do nothing.
Include loading, empty and error states. Responsive layout.
Dark navy sidebar, light workspace, restrained status colors.
```
Then repeat with: Payments, Clearing and Settlement, Network graph
(React Flow), Scenario simulator, Recovery comparison (Recharts),
Reconciliation, Audit log. One or two pages per session.

## Step 8: Phase 4 (Kafka and Redis), only if you have time and disk space
```text
Implement PHASE 4 only: add Kafka and Redis to Docker Compose, publish
payment lifecycle events from Go, idempotent consumers with retries,
Redis for caching only. PostgreSQL stays the source of truth.
Do not claim exactly-once processing. Test duplicate delivery and
consumer failure recovery.
```

## Step 9: Phase 9 (Integration and docs)
```text
Implement PHASE 9: seed script (5 banks, 30-50 payments, different
priorities and deadlines, a liquidity-shock scenario and a delayed-payment
scenario, all labeled simulated), integration tests, docs (architecture,
database, api, algorithms, assumptions) and a README with startup
commands. Then run the full demo flow end to end and report what works
and what does not.
```

---

## Review prompt (run after every phase)
```text
Review this phase as a strict senior reviewer. Look for correctness bugs,
race conditions, money-handling mistakes, and violations of CLAUDE.md or
the spec. List problems by severity with file and line. Do not fix
anything yet.
```

## Explain prompt (to learn the code)
```text
Explain [file or function] line by line as if I must defend it in an
interview. Include why this approach was chosen over alternatives.
```

## Recovery prompts
- Error: "Here is the exact error: <paste>. Find the root cause before changing code."
- Scope creep: "Stick to CLAUDE.md and the current phase only. Revert anything extra."
- Stuck: "Stop. Summarise what you tried, what failed, and propose two different approaches."
