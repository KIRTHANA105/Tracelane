# ClearSet: Specification

(Replace "ClearSet" with the final project name when decided.)

## 1. Project identity

Build a complete, working full-stack project named **ClearSet: Financial Clearing, Settlement & Dependency-Aware Recovery Engine**.

ClearSet is a simulated interbank payment clearing and settlement platform. It models how payments move between fictional banks, how obligations are calculated, how available liquidity affects settlement, and how disruptions can affect connected payments.

The system must also analyze payment dependencies, simulate financial disruptions, and recommend feasible payment recovery sequences using mathematical optimization.

This is an educational and research-oriented simulation. It must NOT connect to real banks, process real money, or claim to replace existing financial infrastructure.

## 2. Core problem

Consider a simulated payment network:

- Bank A needs to pay Bank B ₹10,00,000.
- Bank B needs to pay Bank C ₹8,00,000.
- Bank C needs to pay Bank D ₹6,00,000.

If Bank B does not receive the expected funds, its outgoing payment to Bank C may be delayed. This may affect further payments.

A traditional queue can tell us which payment is waiting. The system should go further:

1. Identify payments potentially affected by a delay.
2. Analyze the liquidity available at each bank.
3. Simulate the consequences of a disruption.
4. Test different settlement strategies.
5. Recommend a feasible recovery sequence.
6. Explain why the recommended sequence was selected.

The goal is to help an operator understand payment dependencies and compare recovery strategies.

## 3. Main features

### Module A: Bank and account management
- Create fictional banks.
- Assign unique bank codes.
- Create accounts for each bank.
- Maintain available and reserved balances.
- Support INR initially.
- Display bank status: ACTIVE, PAUSED, or OFFLINE.
- Allow controlled changes to simulated liquidity.

### Module B: Payment processing
Each payment must contain: unique payment ID, external reference, payer bank, payee bank, amount, currency, priority, creation timestamp, optional deadline, current status.

Lifecycle: RECEIVED → VALIDATED → QUEUED → SETTLED
Additional states: REJECTED, HELD, FAILED, DELAYED.

Implement: payment creation, input validation, duplicate detection, idempotency keys, payment status tracking, payment history, search and filtering, payment details page.

Never use floating-point numbers for money. Use integer minor units or an appropriate fixed-precision database type.

### Module C: Clearing and netting engine
- Collect payments between participating banks.
- Calculate gross outgoing and incoming obligations.
- Calculate net obligations for each bank.
- Display the difference between gross and net settlement requirements.
- Support multiple banks.
- Allow settlement batches to be created.
- Show clearing results before settlement.

Example: Bank A owes Bank B ₹100. Bank B owes Bank A ₹70. Gross transfers = ₹170. Net obligation = Bank A pays Bank B ₹30.

Implement this as a transparent, deterministic simulation. Do not assume that netting is legally or operationally available in every real payment system.

### Module D: Settlement engine
- Check payer liquidity before settlement.
- Do not allow a bank's available balance to become negative.
- Debit the payer and credit the payee atomically.
- Maintain a double-entry ledger.
- Record every settlement attempt.
- Queue payments that cannot currently settle.
- Support payment priorities and deadlines.
- Track settlement timestamps and delays.
- Provide clear failure reasons.
- Use database transactions for all financial state changes.

Ledger rules:
- Every completed transfer must have balanced debit and credit entries.
- Do not edit historical ledger entries.
- Correct errors using compensating entries.
- Database constraints must enforce important invariants.

### Module E: Payment dependency graph
Use Python and NetworkX to model the simulated payment network as a directed weighted graph.
- Each bank is a node.
- Each payment is a directed edge.
- Edge weight is the payment amount.
- Edge metadata: priority, status, deadline, payment ID.

Implement: graph construction from payment records, upstream and downstream relationship analysis, BFS/DFS reachability, identification of potentially affected downstream payments, cycle detection, bank-level exposure summaries, visualization of the payment network.

Important: a graph connection alone does not prove that one payment legally or operationally depends on another. Label graph findings as potential exposure unless the settlement simulator confirms an actual blocking dependency.

Display: settled payments, queued payments, delayed payments, potentially affected payments, banks with insufficient liquidity.

### Module F: Disruption simulator
Works on a snapshot of the payment network. Disruption types:
1. Payment delay: delay a selected incoming payment.
2. Liquidity shock: reduce a bank's available liquidity.
3. Bank outage: temporarily disable a bank.
4. Payment failure: mark a selected payment as failed.
5. Increased payment volume: add additional transactions.

Each scenario must: start from a consistent snapshot, apply the disruption, recalculate affected payments, run the settlement process, record results, preserve the original baseline data, and allow replay.

The simulator must be deterministic for the same snapshot, disruption configuration and random seed.

### Module G: Recovery strategy engine
- **Strategy 1: FIFO.** Process payments in arrival order whenever liquidity allows.
- **Strategy 2: Priority queue.** Higher priority first, with deadline and arrival time as tie-breakers.
- **Strategy 3: Feasible-first heuristic.** Select payments that can currently settle, then prioritize using priority, deadline and other documented criteria.
- **Strategy 4: Constraint-based optimizer.** Use Google OR-Tools CP-SAT to find a feasible settlement schedule minimizing a clearly defined objective.

The optimizer considers: available liquidity, payment amounts, priorities, deadlines, bank availability, modeled dependencies, settlement time slots, penalties for delays and unsettled payments.

Objective: minimize a weighted combination of total payment delay, priority-weighted lateness, liquidity usage cost, and unsettled-payment penalties. Separate hard constraints from soft preferences.

If no feasible schedule exists, return an explicit infeasible result and explain which constraints prevent settlement. Do not invent a successful schedule when the constraints cannot be satisfied.

### Module H: Strategy comparison
For every scenario compare all four strategies on the same input snapshot. Display: total payments, settled payments, unsettled payments, settlement completion percentage, average settlement delay, maximum settlement delay, peak liquidity requirement, priority-weighted lateness, recovery time, optimizer runtime. Define each metric precisely.

Present with: comparison tables, bar charts, payment timeline, before-and-after network graphs, explanation of the optimizer's recommendation.

Do not guarantee that the optimizer always performs better. Show cases where it performs worse or cannot find a feasible solution.

## 4. Technology stack (exact)

- Frontend: Next.js, TypeScript, Tailwind CSS, Recharts, React Flow
- Core backend: Go, REST APIs, goroutines where useful, proper error handling, structured logging
- Database: PostgreSQL with SQL migrations, ACID transactions, foreign keys, indexes, unique constraints
- Event processing: Apache Kafka (producers, consumers, lifecycle events, retry handling, idempotent consumers)
- Cache: Redis (temporary state, caching, idempotency support; PostgreSQL remains authoritative)
- Analysis and optimization: Python, FastAPI, NetworkX, Google OR-Tools CP-SAT
- Deployment: Docker, Docker Compose
- Optional later: Prometheus, Grafana, OpenTelemetry

Do not add unnecessary services or technologies before the core system works.

## 5. Architecture

Next.js frontend → Go REST API → PostgreSQL, Redis, Kafka → Python analysis service (NetworkX, OR-Tools) → results back to Go backend → Next.js dashboard.

Responsibilities:
- **Go:** banks, accounts, payment lifecycle, validation, clearing, settlement, ledger, batch processing, authentication and authorization, event publishing.
- **PostgreSQL:** authoritative payments, banks, accounts, ledger, settlement attempts, reconciliation, scenario snapshots, optimization results, audit history.
- **Kafka:** asynchronous payment lifecycle events, communication between services.
- **Python:** graph analysis, disruption simulation, strategy evaluation, mathematical optimization.
- **Next.js:** UI, monitoring, payment management, graph visualization, scenario creation, strategy comparison.
- **Redis:** temporary cache and supporting state. Never the source of truth for balances or ledger entries.

## 6. Database design

Create PostgreSQL migrations for these tables (UUID identifiers where appropriate):

1. banks: id, bank_code, name, status, created_at
2. accounts: id, bank_id, currency, available_balance, reserved_balance, created_at
3. payments: id, external_ref, payer_bank_id, payee_bank_id, amount_minor, currency, priority, deadline_at, status, created_at, updated_at
4. idempotency_keys: key, request_hash, response_reference, created_at
5. ledger_transactions: id, payment_id, transaction_type, created_at
6. ledger_entries: id, ledger_transaction_id, account_id, debit_minor, credit_minor, created_at
7. settlement_batches: id, batch_ref, strategy, status, started_at, completed_at
8. settlement_attempts: id, batch_id, payment_id, attempt_no, result, reason, created_at
9. reconciliation_records: id, payment_id, source_system, external_status, matched_status, discrepancy_code, created_at
10. scenarios: id, name, base_snapshot_id, disruption_config, optimizer_version, created_at
11. scenario_results: id, scenario_id, strategy, metrics_json, schedule_json, completed_at
12. audit_events: id, actor, action, entity_type, entity_id, before_json, after_json, created_at

Add appropriate primary keys, foreign keys, indexes, unique constraints, check constraints, timestamps, and database-level financial invariants.

## 7. API design

REST APIs under /api/v1. Use consistent JSON responses, validation errors, pagination and HTTP status codes.

- Banks: POST /banks, GET /banks, GET /banks/{id}, PATCH /banks/{id}
- Accounts: POST /accounts, GET /accounts, GET /accounts/{id}
- Payments: POST /payments, GET /payments, GET /payments/{id}, GET /payments/{id}/history
- Clearing: POST /clearing/batches, GET /clearing/batches, GET /clearing/batches/{id}, POST /clearing/batches/{id}/calculate
- Settlement: POST /settlement/batches/{id}/run, GET /settlement/batches/{id}/results, GET /settlement/queue, GET /settlement/ledger
- Reconciliation: POST /reconciliation/run, GET /reconciliation/discrepancies
- Graph: GET /analysis/network, GET /analysis/affected-payments, GET /analysis/banks/{id}/exposure
- Scenarios: POST /scenarios, GET /scenarios, GET /scenarios/{id}, POST /scenarios/{id}/disruptions, POST /scenarios/{id}/analyze, POST /scenarios/{id}/optimize, GET /scenarios/{id}/comparison
- System: GET /health, GET /ready

## 8. Frontend design

Professional financial operations dashboard. Modern institutional look: dark navy or charcoal sidebar, light neutral workspace, restrained blue, green, amber and red status colors, clear tables, charts and metrics. Avoid excessive gradients, glow effects, decorative animations and generic AI-dashboard styling.

Pages:
1. **Overview:** total banks, payments, settled, queued, delayed, gross obligations, net obligations, available liquidity, recent activity, settlement completion chart, bank liquidity overview.
2. **Banks:** list, create, details, account balances, incoming and outgoing obligations, status.
3. **Payments:** search and filter, create, details, status timeline, settlement attempts, explanation of why a payment is delayed or rejected.
4. **Clearing:** create batch, gross obligations, net obligations, per-bank net position, results.
5. **Settlement:** run batches, queue, change strategy, completed and pending payments, history.
6. **Payment network:** banks as nodes, payments as directed edges, differentiate settled, queued, delayed and affected payments, select a bank and inspect connections, show downstream exposure.
7. **Scenario simulator:** create scenario, choose disruption type, choose bank or payment, configure parameters, run, show affected payments, compare baseline with disrupted result.
8. **Recovery optimizer:** select scenario, run FIFO, priority, feasible-first and OR-Tools, compare results, show recommended sequence, explain why each payment was scheduled, clearly indicate infeasible scenarios.
9. **Reconciliation:** upload or enter simulated external records, match against internal, detect missing, duplicated or mismatched records, show discrepancies.
10. **Audit log:** important system actions, filter by entity, actor and date, before and after values.

## 9. Security and correctness

Implement: authentication, role-based authorization, input validation, secure password hashing, environment-based secrets, SQL injection prevention, rate limiting for sensitive endpoints, audit logging, idempotent payment creation, database transactions for settlement, safe error responses, structured logs.

Roles: ADMIN, OPERATOR, VIEWER.

Never expose credentials or secrets in frontend code.

Engineering requirements:
- Integer minor units for money.
- Atomic debit and credit.
- Prevent negative balances.
- Prevent duplicate payment processing.
- Handle Kafka duplicate delivery safely.
- Never claim Kafka guarantees end-to-end exactly-once financial processing.
- Keep an immutable financial history.
- Keep scenario simulations isolated from baseline data.
- Make all simulation assumptions explicit.

## 10. Testing

- **Backend:** payment validation, idempotency, duplicate prevention, ledger balancing, concurrent settlement attempts, liquidity checks, clearing and netting calculations, state transitions.
- **Python:** graph construction, reachability, cycle detection, disruption simulation, FIFO, priority, feasible-first, optimizer feasibility, optimizer objective calculations.
- **Integration:** Go to PostgreSQL, Go to Kafka, Go to Python service, full payment lifecycle, scenario execution, recovery plan generation.
- **Frontend:** payment creation, bank creation, scenario configuration, strategy comparison, empty and error states.

Use realistic fixtures and deterministic scenarios.

## 11. Sample data and demo

Seed script generating at least: 5 fictional banks, 5 accounts, 30-50 simulated payments, different priorities and deadlines, multiple payment cycles, some insufficient-liquidity cases, some delayed payments, one liquidity-shock scenario, one delayed-incoming-payment scenario.

The demo must show: (1) baseline settlement run, (2) a disruption introduced, (3) downstream impact analyzed, (4) all four strategies executed, (5) results compared, (6) the optimizer explaining its recommended schedule.

Use fictional bank names and label all records as simulated.

## 12. Repository structure

```
project/
|-- frontend/        (app, components, features, lib, hooks, types, public)
|-- backend/         (cmd, internal/{bank,account,payment,clearing,settlement,ledger,reconciliation,scenario,events,middleware}, migrations, tests)
|-- analysis-service/ (app, graph, simulation, strategies, optimizer, tests, requirements.txt)
|-- infrastructure/  (docker, kafka, postgres)
|-- docs/            (architecture, database, api, algorithms, assumptions)
|-- docker-compose.yml
|-- .env.example
|-- README.md
```

Keep frontend, Go backend and Python analysis service clearly separated.

## 14. Development rules

1. Inspect the existing repository before creating or overwriting files.
2. Do not replace the project concept with a generic fintech dashboard.
3. Do not silently change the technology stack.
4. Do not generate fake optimizer results or hardcode comparison metrics.
5. Do not use static dummy data instead of working backend functionality. Seed data is allowed, but all screens use real API responses.
6. Do not create buttons that do nothing.
7. Do not mark a payment settled without recording its ledger entries.
8. Do not use floating-point arithmetic for money.
9. Do not treat graph reachability as proof of a real settlement dependency.
10. Do not claim the project introduces a new clearing or settlement mechanism.
11. Explain major technical decisions in the documentation.
12. Write maintainable, modular code.
13. Add meaningful tests before declaring a module complete.
14. Keep the frontend responsive and usable.
15. Make errors and infeasible optimization results understandable to a human operator.

## 16. Definition of completion

The project is complete only when a user can:
1. Create fictional banks and accounts.
2. Submit simulated payments.
3. View payment status and history.
4. Calculate gross and net clearing obligations.
5. Run liquidity-aware settlement.
6. View balanced ledger entries.
7. Explore a payment dependency graph.
8. Introduce a disruption.
9. See potentially affected downstream payments.
10. Run FIFO, priority, feasible-first and optimized recovery.
11. Compare measurable results.
12. Understand why the recommended schedule was produced.
13. Run the complete application using documented commands.

The final result must be a working, testable financial systems simulation with a clear technical explanation of its algorithms and limitations.
