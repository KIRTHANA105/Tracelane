# Tracelane API (Phases 2, 3, 5, 6 and 7)

Base path `/api/v1`. All data is **simulated**. Requests and responses are JSON.
There is no authentication yet; every change is recorded with actor `"unauthenticated"`.

## Conventions

**Money** is always an integer number of minor units (paise for INR), in fields ending `_minor`.
Fractions (`1.5`), exponents (`1e3`) and strings (`"100"`) are rejected. Payment amounts are
1 to 10¹⁵ (`1000000000000000`), which stays below 2⁵³ so JavaScript clients never lose precision.

**Requests with a body** must send `Content-Type: application/json`, contain exactly one JSON
object, be at most 64 KB, and contain no unknown fields.

**Errors** always use one envelope:
```json
{"error":{"code":"validation_failed","message":"request validation failed",
          "fields":[{"field":"amount_minor","message":"must be greater than 0"}],
          "details":{}}}
```
`fields` appears for validation errors; `details` for errors with machine-readable context.

| HTTP | code | When |
|---|---|---|
| 400 | `validation_failed` | invalid field, query parameter or path id (see `fields`) |
| 400 | `malformed_json` | body is not exactly one JSON object |
| 400 | `idempotency_key_required` / `idempotency_key_invalid` | POST /payments or POST /accounts/{id}/liquidity without a valid key |
| 404 | `not_found` | no route matches the path |
| 404 | `bank_not_found` / `account_not_found` / `payment_not_found` / `batch_not_found` / `ledger_transaction_not_found` | resource does not exist |
| 405 | `method_not_allowed` | route exists but not for this method (`Allow` header lists methods) |
| 409 | `bank_code_taken` / `account_exists` | uniqueness conflict |
| 409 | `duplicate_payment` | same payer already used this `external_ref` (`details.existing_payment_id`) |
| 409 | `transition_not_allowed` | status change not in the graph / action not available in this status |
| 409 | `stale_status` | the payment changed while this request ran; re-read and retry |
| 409 | `insufficient_balance` | a withdrawal larger than the available balance (`details.available_minor`, `requested_minor`) |
| 409 | `compensation_insufficient_balance` | reversing would make a participant account negative (`details.accounts[]`) |
| 409 | `already_compensated` / `cannot_compensate_compensation` | a ledger transaction is corrected at most once; a correction is never corrected |
| 409 | `batch_status_conflict` | batch action not allowed in its current status (`details.status`, `required_status`) |
| 409 | `batch_run_in_progress` | a live runner holds this batch's run lock |
| 409 | `payment_in_open_batch` / `payment_not_eligible` / `batch_ref_taken` | batch creation conflicts |
| 413 | `request_too_large` | body over 64 KB |
| 415 | `unsupported_media_type` | Content-Type is not application/json |
| 429 | `run_capacity_reached` | the maximum number of batch runs is already in progress (`details.max_concurrent_runs`); `Retry-After: 5` |
| 422 | `bank_not_found` (POST /accounts, /payments) | referenced bank does not exist |
| 422 | `idempotency_key_reused` | key already used with a different request (or on another endpoint or account) |
| 422 | `system_bank_not_allowed` | the simulated funding-source bank (`SIMFUND`) cannot get accounts, send or receive payments |
| 422 | `funding_source_not_adjustable` | liquidity is adjusted on participant accounts only |
| 422 | `strategy_not_available` | `FEASIBLE_FIRST` / `CP_SAT` for a real settlement batch (`POST /clearing/batches`); they are available in scenarios (Phase 7) |
| 422 | `no_eligible_payments` / `payment_not_found` (POST /clearing/batches) | nothing to put in a batch / a listed payment does not exist |
| 422 | `payment_not_analyzable` | affected-payments for a payment that is not QUEUED, HELD, DELAYED or FAILED (`details.status`, `allowed_statuses`) |
| 422 | `network_too_large` | more than 5,000 banks or 20,000 payments to analyze (`details.max_banks` or `max_payments`) |
| 500 | `internal_error` | unexpected error; details only in server logs |
| 503 | `service_busy` | the request hit its 25 s deadline, usually waiting for a database connection; `Retry-After: 5`. Safe to retry: the request's transaction was rolled back |
| 502 | `analysis_error` | the analysis service refused the request or gave an unusable answer (`details.ref` finds the cause in the server log) |
| 503 | `analysis_unavailable` | the analysis service is down, slower than 10 s, or answered 5xx; `Retry-After: 5`. Only `/analysis/*` is affected |
| 503 | `shutting_down` | POST /run while the server is stopping |

Every request has a **25 s deadline** on the server. The Next.js proxy on :3000 waits up to 30 s, longer than
the backend, so the client gets the backend's own answer (503 `service_busy` if the deadline was hit). The
proxy returns its own 502 `backend_unreachable` only if the backend does not answer at all.

**Lists** are paginated with a keyset cursor, newest first (the settlement queue is oldest first):
`?limit=1..100` (default 50) and `?cursor=<page.next_cursor>`.
```json
{"data":[...],"page":{"limit":50,"next_cursor":"eyJ0Ijoi..."}}
```
`next_cursor` is `null` on the last page. Rows inserted while paging never cause skips or repeats.
Unknown query parameters are rejected (400), so typos are not silently ignored.

## System
| Method | Path | Response |
|---|---|---|
| GET | `/health` | 200 `{"status":"ok","service":"clearset-backend","simulated":true}` (liveness, no DB) |
| GET | `/ready` | 200 / 503 with per-check results (`database`, `migrations`) |

## Banks
| Method | Path | Body / query | Success |
|---|---|---|---|
| POST | `/banks` | `bank_code` (4–11 letters/digits, upper-cased), `name` (1–200), optional `status` (ACTIVE default, PAUSED, OFFLINE) | 201 + `Location`; bank with `accounts: []` |
| GET | `/banks` | `status` (repeatable), `limit`, `cursor` | 200 list |
| GET | `/banks/{id}` | | 200 bank with its `accounts` |
| PATCH | `/banks/{id}` | `name` and/or `status`. `bank_code` is immutable (400) | 200 bank; no-op patches write no audit row |

## Accounts
Accounts open at 0. Balances are never written directly: they change only through ledger entries
(liquidity adjustments, settlements, compensations), applied by a database trigger.

| Method | Path | Body / query | Success |
|---|---|---|---|
| POST | `/accounts` | `bank_id`, `currency` (`INR` only) | 201 + `Location` |
| GET | `/accounts` | `bank_id`, `currency`, `limit`, `cursor` | 200 list |
| GET | `/accounts/{id}` | | 200 |

| POST | `/accounts/{id}/liquidity` | header `Idempotency-Key`; `direction` (`TOP_UP` / `WITHDRAW`), `amount_minor` (1–10¹⁵), `reason` (1–500) | 201 `{ledger_transaction, account}` |

Account fields: `id`, `bank_id`, `currency`, `kind` (`PARTICIPANT` or `FUNDING_SOURCE`), `available_balance_minor`,
`reserved_balance_minor` (always 0 in Phase 3), `created_at`.

### POST /accounts/{id}/liquidity
Moves simulated money between a participant account and the funding source (`SIMFUND`) as one balanced
`LIQUIDITY_ADJUSTMENT` ledger transaction: `TOP_UP` debits the funding source and credits the account,
`WITHDRAW` the reverse. All balances, including the funding source (which may be negative), sum to 0.

| Result | Meaning |
|---|---|
| 201 | done; `ledger_transaction` with its two entries, `account` after the change; `Location` → the ledger transaction |
| 201 + `Idempotency-Replayed: true` | same key, same account and body: the original ledger transaction, and the account as it is **now** |
| 409 `insufficient_balance` | withdrawal beyond the available balance; nothing written, key not used up |
| 422 `idempotency_key_reused` | same key with a different body, account or endpoint |
| 422 `funding_source_not_adjustable` | the account is the funding source |
| 404 `account_not_found` | |

Idempotency works exactly as for payments (below); the fingerprint covers the path (so the account id) and the
normalised body. The bank's status is not checked (see assumptions).

## Payments
Payment fields: `id`, `external_ref`, `payer_bank_id`, `payee_bank_id`, `amount_minor`, `currency`,
`priority` (1 lowest … 5 most urgent), `deadline_at` (nullable), `status`, `status_reason` (nullable),
`reversed` (true when its settlement was corrected by a compensating ledger transaction; the status stays
`SETTLED`), `created_at`, `updated_at`.

### POST /payments
Header `Idempotency-Key` (required, 1–255 printable ASCII characters, no spaces).
```json
{"external_ref":"SIM-0001","payer_bank_id":"…","payee_bank_id":"…",
 "amount_minor":1000000,"currency":"INR","priority":3,"deadline_at":"2026-12-31T17:00:00+05:30"}
```
`priority` defaults to 3; `deadline_at` is optional and must be in the future.

Outcomes:
| Result | Meaning |
|---|---|
| 201, `status: QUEUED` | valid; RECEIVED → VALIDATED → QUEUED, awaiting settlement (Phase 3) |
| 201, `status: REJECTED` | valid request, but a business rule failed; `status_reason` starts with a code (below) |
| 201 + `Idempotency-Replayed: true` | same key and same request as before: the existing payment (its current state) |
| 400 | invalid request; nothing stored, key not used up |
| 409 `duplicate_payment` | payer already used this `external_ref` |
| 422 `idempotency_key_reused` | same key, different request |
| 422 `bank_not_found` | payer or payee bank does not exist |

Rejection codes (`status_reason` = `CODE: explanation`), checked in this order:
`PAYER_BANK_NOT_ACTIVE`, `PAYEE_BANK_NOT_ACTIVE`, `NO_PAYER_ACCOUNT`, `NO_PAYEE_ACCOUNT`.
Liquidity is **not** checked at creation; that is the settlement engine's job (Phase 3).

### Idempotency
The server fingerprints `METHOD PATH` + the normalised request (trimmed strings, upper-case currency,
lower-case UUIDs, UTC deadline, default priority applied) with SHA-256.
- Same key, same fingerprint → replay (201, same payment, `Idempotency-Replayed: true`). This also
  works after the deadline has passed, because the "deadline in the future" rule applies to new payments only.
- Same key, different fingerprint → 422 `idempotency_key_reused`.
- The key is stored in the same DB transaction as the payment. A failed request (400/409/422) stores
  no key, so the client can correct the request and retry with the same key.
- Concurrent requests with the same key: the database makes the second wait for the first; it then
  replays (first committed) or proceeds (first failed).
- Keys do not expire yet and are not scoped per client (no authentication yet).

### GET /payments
Filters (all optional, combined with AND):
| Parameter | Meaning |
|---|---|
| `status` | repeatable: `?status=QUEUED&status=HELD` |
| `payer_bank_id`, `payee_bank_id` | exact bank |
| `bank_id` | payer **or** payee |
| `external_ref` | exact |
| `priority_min`, `priority_max` | 1–5, inclusive |
| `amount_min_minor`, `amount_max_minor` | inclusive |
| `created_from`, `created_to` | RFC 3339; half-open range `[created_from, created_to)` |
| `deadline_before` | RFC 3339; payments with a deadline strictly before this time |
| `limit`, `cursor` | pagination |

### GET /payments/{id}, GET /payments/{id}/history
History is ordered by `seq` (strict order even within one DB transaction):
```json
{"payment_id":"…","events":[
 {"seq":101,"action":"PAYMENT_CREATED","actor":"unauthenticated","from_status":null,"to_status":"RECEIVED","status_reason":null,"trigger":null,"at":"…"},
 {"seq":102,"action":"STATUS_CHANGED","from_status":"RECEIVED","to_status":"VALIDATED","trigger":"CREATE_VALIDATION", …},
 {"seq":103,"action":"STATUS_CHANGED","from_status":"VALIDATED","to_status":"QUEUED","trigger":"CREATE_ENQUEUE", …}]}
```

### POST /payments/{id}/actions
`{"action":"HOLD"|"RELEASE"|"CANCEL","reason":"1–500 characters"}` → 200 with the updated payment.

| Action | From | To |
|---|---|---|
| HOLD | QUEUED, DELAYED | HELD |
| RELEASE | HELD | QUEUED |
| CANCEL | VALIDATED, QUEUED, HELD | REJECTED |

No action can make a payment SETTLED. 409 `transition_not_allowed` if the action is not available in
the current status; 409 `stale_status` if another request changed the payment at the same time.

### Status graph
```
RECEIVED  → VALIDATED | REJECTED
VALIDATED → QUEUED | REJECTED
QUEUED    → SETTLED* | HELD | DELAYED | FAILED | REJECTED
HELD      → QUEUED | FAILED | REJECTED
DELAYED   → QUEUED | HELD | SETTLED* | FAILED
SETTLED, REJECTED, FAILED → terminal
```
\* settlement engine only, which writes the balanced settlement ledger entries in the same DB transaction.
Enforced in Go (`internal/payment/statemachine.go`) and in PostgreSQL (`payment_transition_allowed`);
a test checks the two agree on all 64 pairs.

A DELAYED payment that fails another settlement attempt keeps its status; only `status_reason` changes, with a
`STATUS_REASON_CHANGED` history event (from and to status both DELAYED). A reversed settlement adds a
`SETTLEMENT_REVERSED` event.

### GET /payments/{id}/attempts
Every settlement attempt of the payment, in execution order (`seq`). 404 if the payment does not exist.
```json
{"payment_id":"…","data":[{"id":"…","seq":14,"batch_id":"…","payment_id":"…","attempt_no":1,"pass_no":1,
  "result":"QUEUED","reason":"INSUFFICIENT_LIQUIDITY: payer SIMB needs 99999, available 30000","created_at":"…"}]}
```
`result`: `SETTLED`; `QUEUED` (not settled, the payment waits as DELAYED); `SKIPPED` (the payment was no longer
QUEUED/DELAYED when the attempt locked it). `attempt_no` counts 1, 2, 3… per payment with no gaps.

## Ledger (`/settlement/ledger`)
Double-entry, append-only. A transaction has `id`, `transaction_type` (`SETTLEMENT`, `LIQUIDITY_ADJUSTMENT`,
`COMPENSATION`), `payment_id`, `compensates_id`, `compensated_by_id`, `description`, `created_at`, and
`entries` (`account_id`, `debit_minor`, `credit_minor`; exactly one of the two is positive). Debits equal
credits in every transaction.

| Method | Path | Body / query | Success |
|---|---|---|---|
| GET | `/settlement/ledger` | `account_id` (any entry on it), `payment_id`, `type` (repeatable), `limit`, `cursor` | 200 list, newest first |
| GET | `/settlement/ledger/{id}` | | 200 |
| POST | `/settlement/ledger/{id}/compensate` | `reason` (1–500) | 201 the compensating transaction |

### POST /settlement/ledger/{id}/compensate
Writes the exact mirror of the original (debits and credits swapped) as a `COMPENSATION`. Errors are never
fixed by editing or deleting ledger rows.

| Result | Meaning |
|---|---|
| 201 | compensation written; for a `SETTLEMENT`, the payment stays `SETTLED` with `reversed: true` |
| 409 `compensation_insufficient_balance` | the mirror would make a participant account negative (e.g. the payee already spent the money); `details.accounts[]` = `{account_id, bank_code, required_minor, available_minor}`; nothing written. Add liquidity first. The funding source is exempt |
| 409 `already_compensated` | this transaction already has a correction (`details.compensated_by_id`) |
| 409 `cannot_compensate_compensation` | the target is itself a compensation |

No Idempotency-Key: "at most one correction" already makes a retry safe (it gets 409 `already_compensated`).

## Settlement queue
### GET /settlement/queue
QUEUED and DELAYED payments, **oldest first**, each with `latest_attempt` (null if never attempted) and
`open_batch_id` (the CREATED/CALCULATED/RUNNING batch holding it, or null). Filters: `status` (repeatable,
`QUEUED`/`DELAYED`), `bank_id` (payer or payee), `limit`, `cursor`.

## Clearing and settlement batches
A batch takes a set of QUEUED/DELAYED payments, calculates clearing figures, freezes a settlement order
(the schedule), then settles payment by payment. **A payment is in at most one open batch**
(CREATED, CALCULATED or RUNNING).

| Method | Path | Body / query | Success |
|---|---|---|---|
| POST | `/clearing/batches` | `strategy` (`FIFO`, `PRIORITY`; `FEASIBLE_FIRST`, `CP_SAT` → 422), optional `batch_ref`, optional `payment_ids` (1–1000; default: every eligible payment not in an open batch, up to 1000) | 201 batch detail |
| GET | `/clearing/batches` | `status`, `strategy` (repeatable), `limit`, `cursor` | 200 list |
| GET | `/clearing/batches/{id}` | | 200 detail: `members`, and once calculated `clearing` and `schedule` |
| POST | `/clearing/batches/{id}/calculate` | | 200; CREATED → CALCULATED |
| POST | `/clearing/batches/{id}/cancel` | `reason` (1–500) | 200; CREATED/CALCULATED → CANCELLED |
| POST | `/settlement/batches/{id}/run` | | **202** batch detail (status RUNNING) + `Location: /api/v1/clearing/batches/{id}`; finishes COMPLETED/FAILED in the background |
| POST | `/settlement/batches/{id}/mark-failed` | `reason` (1–500) | 200; a stale RUNNING batch → FAILED |
| GET | `/settlement/batches/{id}/results` | | 200 results |

Batch fields: `id`, `batch_ref`, `strategy`, `status`, `payment_count`, `total_amount_minor`, `created_at`,
`calculated_at`, `started_at`, `completed_at`, `failure_reason`, `cancel_reason`.

**Status graph** (enforced by the API and by a database trigger):
```
CREATED → CALCULATED | CANCELLED
CALCULATED → RUNNING | CANCELLED
RUNNING → COMPLETED | FAILED
COMPLETED, FAILED, CANCELLED → terminal
```

**Calculate** stores `clearing` over the members that are still QUEUED/DELAYED (others are listed in
`excluded_payments`): `gross_total_minor`, `bilateral_net_total_minor`, `multilateral_net_total_minor`,
`savings_minor`, `savings_percent` (string, truncated, computed without floats), per-bank `banks[]`
(`gross_out_minor`, `gross_in_minor`, `net_position_minor`, `available_balance_minor`, `shortfall_minor`) and
per-pair `pairs[]`. Net positions sum to 0. Netting is **calculated and shown only**: settlement is per payment
(gross). It also freezes `schedule`, the payment order chosen by the strategy (FIFO: `created_at`, then id;
PRIORITY: priority desc, deadline asc with no deadline last, `created_at`, id).

**Run** is asynchronous. POST answers **202** as soon as the batch is RUNNING (it checks 404, 409 status
and 409 `batch_run_in_progress` first); the client polls `GET /clearing/batches/{id}` until `status` is
COMPLETED or FAILED, then reads `GET /settlement/batches/{id}/results`. The run settles the schedule in
passes: each pass attempts every payment not yet settled, in schedule order, each in its own DB transaction;
the run stops after a pass that settles nothing. Every attempt records `pass_no`.

- **Capacity.** At most `BATCH_MAX_CONCURRENT_RUNS` (default 2) batches run at once; another run gets 429
  `run_capacity_reached` with `Retry-After: 5`. This keeps runs from taking every database connection.
- **Busy rows (lock timeout).** Each attempt waits at most `SETTLEMENT_LOCK_TIMEOUT` (default 5 s) for its
  row locks. If another transaction holds the payment or an account longer, that attempt is recorded as
  **not settled**: result `QUEUED`, reason `LOCK_TIMEOUT: payment or account busy` (or
  `LOCK_CONFLICT: deadlock detected`). The payment's status and reason do not change, and the run goes on with
  the next payment; the payment is tried again in the next pass, or in a later batch.
- **Failure.** Any other error stops the run and ends the batch FAILED. `failure_reason` is sanitized: it never
  contains raw database or internal error text, only
  `INTERNAL_ERROR: pass N, payment <id>: unexpected error (ref <12 hex>); see server logs`. The server log
  line with the same `ref` has the real error. Payments settled before the failure stay settled.
- **Shutdown.** When the server stops, a running batch finishes its current attempt (one DB transaction) and
  ends FAILED with `RUN_INTERRUPTED: server shut down during pass N; settled payments stay settled`. Run it
  again by creating a new batch: the unsettled payments are released.
- `failure_reason` is at most 1000 characters, cut on a character boundary (never inside a UTF-8 sequence).

**Results**: `batch`, `summary` (`payments`, `passes`, `settled_count`, `settled_amount_minor`, `unsettled_count`,
`unsettled_amount_minor`, `skipped_count`, `not_attempted_count`), `outcomes[]` per payment, and `attempts[]` in
execution order.

**Cancel** closes a batch that has not started; its payments keep their status (QUEUED/DELAYED) and may join
another batch.

**Mark failed** is for a batch left RUNNING by a crashed server. A running batch holds a PostgreSQL session
advisory lock for the whole run; if the process dies, PostgreSQL releases it. Mark-failed takes the same lock
and refuses with 409 `batch_run_in_progress` while a live runner holds it, so a slow but healthy run cannot be
failed. `failure_reason` becomes `MARKED_FAILED: <reason>`. Settled payments stay settled (each attempt
committed on its own); the rest are released.

## Graph analysis
Banks are nodes; each payment is an edge payer → payee. Read-only: nothing is stored or changed. Each call analyzes
one consistent snapshot of the database, taken at `snapshot.as_of`.

> **Every finding is potential exposure** (`"label": "POTENTIAL_EXPOSURE"`), and every response carries a
> `disclaimer`. A path in the graph shows where a delay *could* spread. It ignores timing and liquidity, and does
> not prove that one payment depends on another.

| Method | Path | Query | Success |
|---|---|---|---|
| GET | `/analysis/network` | `status` (repeatable: `SETTLED`, `REJECTED`, `RECEIVED`) adds closed payments | 200 nodes, edges, components, cycles, totals |
| GET | `/analysis/affected-payments` | `payment_id` (required), `max_depth` (1–50, default unlimited) | 200 payments potentially affected if this one does not arrive |
| GET | `/analysis/banks/{id}/exposure` | | 200 position, counterparties, downstream, upstream, cycles |

Not paginated (`limit` and `cursor` get 400). **Open** payments are VALIDATED, QUEUED, HELD and DELAYED; only these
are traversed.

**Network.** Always contains the open and FAILED payments of every bank; `status` only *adds* to them. It is not a
filter (`status=QUEUED` gets 400), because liquidity flags and cycles would be wrong with open payments left out.
- `nodes[]`: bank, `available_balance_minor`, open outgoing and incoming count and total, `insufficient_liquidity`
  (balance < open outgoing);
- `edges[]`: one per (payer, payee) pair: `payment_count`, `total_minor`, `open_count`, `open_total_minor`,
  `by_status`, `payment_ids[]`;
- `components[]` (groups of linked banks), `isolated_bank_count`, `totals`;
- `cycles`: `groups[]` (banks that can reach each other; always complete) and `items[]` (each cycle with its
  `steps[]`). At most 1,000 cycles of up to 10 banks; `truncated: true` means there may be more. A cycle is a
  potential gridlock.

**Affected payments.** If the payment does not arrive, its payee has less money than expected, so the payee's open
payments may not settle, and so on. Accepts QUEUED, HELD, DELAYED and FAILED payments.
- `affected_payments[]`: `payment_id`, `payer`, `payee`, `amount_minor`, `priority`, `status`, `deadline_at`,
  `overdue`, `hop` (1 = sent by the payee itself), `via[]` (a shortest chain of payment ids, ending with this one);
- `affected_banks[]` with `hop`; `summary` (`payment_count`, `total_minor`, `bank_count`, `max_hop`).

**Bank exposure.**
- `position`: balance, open outgoing and incoming, `net_position_minor`, `shortfall_minor` = max(0, outgoing −
  balance − incoming), `shortfall_if_no_incoming_minor` = max(0, outgoing − balance), `insufficient_liquidity`;
- `counterparties[]`: totals per bank; `cycles`: those through this bank;
- `downstream`: payments and banks potentially exposed if this bank stops paying;
- `upstream`: payments and banks whose delay could reach this bank.

## Scenarios (what-if simulation)
Simulated data only. A scenario stores a **snapshot** of the real network (banks, balances, and the VALIDATED, QUEUED,
HELD and DELAYED payments), a seed and up to 20 disruptions. The Python service simulates it on that snapshot; the
real data is never changed. Every response carries a `disclaimer`: a simulation is not a prediction.

| Method | Path | Body or query | Success |
|---|---|---|---|
| POST | `/scenarios` | `{name, seed, horizon_slots?, slot_minutes?, base_snapshot_id?}` (`seed` is required; horizon 1–50, default 10; slot 1–1440 minutes, default 60) | 201 scenario with its snapshot (`id`, `sha256`, counts) |
| GET | `/scenarios` | `limit`, `cursor` | 200 page of scenarios |
| GET | `/scenarios/{id}` | `strategy` (`FIFO`, `PRIORITY` or `FEASIBLE_FIRST`) adds `result`: the stored simulation, byte for byte | 200 scenario, `disruptions`, `results[]`, `config_locked` |
| POST | `/scenarios/{id}/disruptions` | one disruption (below) | 201 scenario |
| POST | `/scenarios/{id}/analyze` | `{strategy}`: `FIFO`, `PRIORITY`, `FEASIBLE_FIRST`, or `CP_SAT` (alias of optimize, see below) | 201 first result of this strategy, 200 replay |

Without `base_snapshot_id`, creating a scenario takes a new snapshot (one `REPEATABLE READ` transaction) and stores
its exact bytes with their SHA-256. With it, the scenario reuses a stored snapshot (404 `snapshot_not_found`).

**Disruptions** (`type` and its fields; unknown or misplaced fields are 400): `PAYMENT_DELAY` (`payment_id`,
`delay_slots`), `PAYMENT_FAILURE` (`payment_id`), `LIQUIDITY_SHOCK` (`bank_id`, `amount_minor`), `BANK_OUTAGE`
(`bank_id`, `duration_slots`), `INCREASED_VOLUME` (`count`, `min_amount_minor`, `max_amount_minor`, `spread_slots`).
Each is checked against the snapshot when added (the service's `/v1/validate`): a payment or bank that is not in it,
a payment that is not QUEUED or DELAYED, a shock above the balance, a duplicate or conflicting disruption, a delay
beyond the horizon all give 422 with the service's code. More than 20: 422 `too_many_disruptions`.

**Analyze.** The service simulates a baseline and a disrupted timeline (deterministic for the same snapshot, seed and
config). The first result of a strategy is saved (201, `saved: true`). Analyzing again recomputes and compares the
SHA-256: identical is 200 `saved: false`, `replay.matches: true` (only an audit event, `SCENARIO_REPLAYED`, is
written). A different hash (a changed engine) is 200 with `replay.matches: false`, **both results are kept**, and a
`SCENARIO_REPLAY_MISMATCH` event is written. The response is the head (`result_id`, `result_hash`, `engine_version`,
`saved`, `replay`) plus `simulation`: the service's bytes, spliced in, never re-encoded.

**Locked configuration (S11).** Once a scenario has a result, its disruptions cannot change: 409 `scenario_locked`.
If a disruption and an analysis race, the loser gets 409 `scenario_locked` or `scenario_config_changed`, and a saved
result always belongs to the config it was computed from (the database enforces this too). To try another idea, create
a new scenario on the same snapshot with `base_snapshot_id`.

| Status | Code | When |
|---|---|---|
| 400 | `validation_failed` | bad or missing field (`seed` is required) |
| 404 | `scenario_not_found`, `snapshot_not_found`, `result_not_found` | |
| 409 | `snapshot_limit_reached` | the stored snapshots reached `SCENARIO_MAX_SNAPSHOTS` (default 1,000). **Nothing is deleted:** there is no delete or purge endpoint. The message says to reuse a snapshot or raise the limit; `details {limit, stored}` |
| 409 | `scenario_locked`, `scenario_config_changed` | see above |
| 422 | `network_too_large`, `snapshot_too_large` | more than 1,000 banks, 5,000 payments or 4 MB |
| 422 | `simulation_too_large` | more than 25,000 settlement attempts in the two runs |
| 429 | `simulation_capacity_reached` | `SCENARIO_MAX_CONCURRENT_SIMULATIONS` (default 2) already running; `Retry-After: 5` |
| 502 / 503 | `analysis_error` / `analysis_unavailable` | the service answered badly or is down (10 s timeout) |

Audit events: `SCENARIO_CREATED`, `SCENARIO_DISRUPTION_ADDED`, `SCENARIO_REPLAYED`, `SCENARIO_REPLAY_MISMATCH`.

## Recovery optimization (Phase 7)

SIMULATED RECOVERY PLAN: every result is a plan computed on a scenario's snapshot. Nothing is settled and
baseline data is never changed.

### POST /scenarios/{id}/optimize
Runs FIFO, PRIORITY, FEASIBLE_FIRST and CP_SAT on the scenario's disrupted timeline and stores the answer as
4 `scenario_results` rows (one per strategy, same `run_id`) in one transaction. The database refuses a partial
run at commit (`scenario_results_run_complete`). Body (all optional):

```json
{"recovery": {"dependencies": [{"payment_id": "…", "depends_on_payment_id": "…"}],
              "required": [{"payment_id": "…", "by_slot": 3}],
              "hard_deadlines": false, "slot_capacity": 5},
 "settings": {"weights": {"delay": 1, "lateness": 10, "liquidity": 1, "unsettled": 1000},
              "deterministic_budget_milli": 800, "max_wall_seconds": 15}}
```

Limits: at most 200 dependencies and 100 required entries; `by_slot` must be within the horizon;
`slot_capacity` 1..1000; weights 0..100000; budget 10..2000; wall seconds 1..15. A value out of range gives
400 `validation_failed`. Problems the service refuses give 422 with its code: `optimization_too_large` (more
than **40** payments can settle), `money_too_large_for_optimizer`, `dependency_unknown_payment`, and so on.
At capacity the answer is 429 `simulation_capacity_reached` with `Retry-After`.

Response: 201 with a new run. If the same recovery config was already run, it is replayed: same result hash
gives 200 `saved:false`, `replay.matches:true`; a different hash stores a new run (200,
`replay.matches:false`, audit `SCENARIO_RECOVERY_REPLAY_MISMATCH`). The head is `scenario_id, run_id, saved,
result_hash, problem_sha256, engine_version, completed_at, runtime_ms, replay`, then `recovery`.

`POST /scenarios/{id}/analyze` with `{"strategy":"CP_SAT"}` (optionally `recovery`, `settings`) is an
alias of optimize. `FEASIBLE_FIRST` through analyze is an ordinary simulation (Phase 6 shape).

### GET /scenarios/{id}/comparison
The latest stored run, 404 `result_not_found` if none. `recovery` is the stored service result, byte for byte;
`result_hash` = sha256 of those bytes. `runtime_ms` is wall clock, machine-dependent, and **not** part of the
hash. `recovery_config` is the canonical config the run used.

`recovery.comparison`:
- `rows[]`: per strategy `strategy, outcome, objective_total, requirements_met, eligible_for_best`.
- `best_by_objective`: `{objective_total, strategies[]}`, the lowest objective among strategies that have a
  schedule and meet every requirement; `null` if none qualifies.
- `optimizer_is_best`: CP_SAT is among `best_by_objective.strategies`.
- `optimizer_not_best[]`: computed cases where CP_SAT is not best: `NO_SCHEDULE`, `LOWER_OBJECTIVE` (a
  heuristic beat it, e.g. a stopped search), `WORSE_ON_METRIC` (better objective but worse on a single metric).
- `optimizer_notes[]`: `NOT_PROVEN_OPTIMAL`, `WALL_CLOCK_LIMIT`.

Outcomes: `COMPLETED` (heuristics), `OPTIMAL`, `FEASIBLE`, `INFEASIBLE` (with reasons, no schedule),
`NO_SOLUTION_FOUND`.

Real example (live run on simulated dev data, 2026-12-20; long arrays shortened with "…"):

```json
{
  "scenario_id": "9df87364-58e0-48e4-8f2a-01a54962dcdc",
  "run_id": "1760ba46-1a4d-4957-b009-4ce22d77e53e",
  "result_hash": "a8705d0f6026ce74d2b0cfddc162283e5feb0dea6ee1a0fc46f69130923bcb57",
  "problem_sha256": "d9fed8c90b92c2733bc75785cc5d3cef22a121ec593f1f50eb6ec7cb9a9d4dd4",
  "engine_version": "rec-1+ortools-9.15.6755",
  "completed_at": "2026-12-20T02:56:12.132939Z",
  "recovery_config": {
    "recovery": {},
    "settings": {}
  },
  "runtime_ms": {
    "CP_SAT": 9,
    "FEASIBLE_FIRST": 0,
    "FIFO": 0,
    "PRIORITY": 0
  },
  "recovery": {
    "engine_version": "rec-1+ortools-9.15.6755",
    "label": "SIMULATED_RECOVERY_PLAN",
    "disclaimer": "Simulated recovery plans for this snapshot, scenario and settings only. Not a prediction about any real payment system. The optimizer minimizes the documented objective within its budget; it is not guaranteed to be the best on every metric, and it may stop at its limit or find no schedule.",
    "problem": {
      "sha256": "d9fed8c90b92c2733bc75785cc5d3cef22a121ec593f1f50eb6ec7cb9a9d4dd4",
      "seed": 7,
      "horizon_slots": 10,
      "slot_minutes": 60,
      "payment_count": 50,
      "eligible_count": 39,
      "weights": {
        "delay": 1,
        "lateness": 10,
        "liquidity": 1,
        "unsettled": 1000
      }
    },
    "strategies": [
      "\u2026 FIFO, PRIORITY, FEASIBLE_FIRST blocks (same shape) \u2026",
      {
        "strategy": "CP_SAT",
        "outcome": "OPTIMAL",
        "has_schedule": true,
        "requirements_met": true,
        "unmet_requirements": [],
        "objective": {
          "total": 101363,
          "delay_cost": 0,
          "lateness_cost": 0,
          "liquidity_cost": 3,
          "unsettled_cost": 101360
        },
        "metrics": {
          "payments_total": 50,
          "settled_count": 3,
          "unsettled_count": 36,
          "failed_count": 11,
          "rejected_count": 0,
          "settled_amount_minor": 15000,
          "unsettled_amount_minor": 10802992,
          "completion_basis_points": 600,
          "total_delay_slots": 0,
          "average_delay_milli_slots": 0,
          "max_delay_slots": 0,
          "peak_liquidity_requirement_minor": 15000,
          "peak_liquidity_by_bank": "\u2026 {bank_id: minor units} \u2026",
          "priority_weighted_lateness": 0,
          "late_settled_count": 0,
          "unsettled_past_deadline_count": 0,
          "recovery_slots": 1,
          "recovery_minutes": 60
        },
        "solver": {
          "status": "OPTIMAL",
          "ortools_version": "9.15.6755",
          "num_workers": 1,
          "random_seed": 7,
          "deterministic_budget_milli": 800,
          "max_wall_seconds": 15,
          "objective": 101363,
          "solver_reported_objective": 101363,
          "objective_bound": 101363,
          "gap": 0,
          "deterministic_time_milli": 0,
          "conflicts": 0,
          "branches": 0
        },
        "reproducible": true,
        "schedule": [
          {
            "seq": 1,
            "payment_id": "6a7ed5ed-6576-41b4-b37a-5da53338c3bb",
            "external_ref": "SIM-Y1-5",
            "slot": 0,
            "earliest_slot": 0,
            "delay_slots": 0,
            "late_slots": 0,
            "payer_balance_before_minor": 10000
          },
          "\u2026"
        ],
        "unsettled": [
          {
            "payment_id": "02265fca-6c80-4fc8-aeb7-5593c0815401",
            "reason": "NOT_SCHEDULED: the optimizer's schedule leaves this payment unsettled"
          },
          "\u2026"
        ],
        "explanation": "\u2026"
      }
    ],
    "comparison": {
      "rows": [
        {
          "strategy": "FIFO",
          "outcome": "COMPLETED",
          "objective_total": 101363,
          "requirements_met": true,
          "eligible_for_best": true
        },
        {
          "strategy": "PRIORITY",
          "outcome": "COMPLETED",
          "objective_total": 101363,
          "requirements_met": true,
          "eligible_for_best": true
        },
        {
          "strategy": "FEASIBLE_FIRST",
          "outcome": "COMPLETED",
          "objective_total": 101363,
          "requirements_met": true,
          "eligible_for_best": true
        },
        {
          "strategy": "CP_SAT",
          "outcome": "OPTIMAL",
          "objective_total": 101363,
          "requirements_met": true,
          "eligible_for_best": true
        }
      ],
      "best_by_objective": {
        "objective_total": 101363,
        "strategies": [
          "FIFO",
          "PRIORITY",
          "FEASIBLE_FIRST",
          "CP_SAT"
        ]
      },
      "optimizer_is_best": true,
      "optimizer_not_best": [],
      "optimizer_notes": []
    }
  }
}
```
