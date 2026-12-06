# Phase 2 (Payment core): approved plan

Status: approved and implemented (Chunk A and Chunk B). Phase 3 not started.
Read with `CLAUDE.md`, `docs/spec.md`, `docs/database.md`, `docs/api.md`, `docs/assumptions.md`.

## Decisions taken at approval
1. Add an operator actions endpoint: `POST /api/v1/payments/{id}/actions` (HOLD, RELEASE, CANCEL).
2. Payment creation ends at **QUEUED** (RECEIVED → VALIDATED → QUEUED) or at **REJECTED** with a reason code.
3. Payments to or from a PAUSED or OFFLINE bank are REJECTED with a reason code (see `docs/assumptions.md`).
4. No authentication in Phase 2. Audit actor is the literal `"unauthenticated"`.

Changes made during Chunk A (accepted):
- Bodies over 64 KB get **413** (plan said 400).
- The frontend proxy forwards **every** method, so unsupported methods get the backend's JSON 405.
- The database also requires new payments to start at RECEIVED, and makes a payment's identity fields
  (external_ref, payer, payee, amount, currency, created_at) and a bank's bank_code immutable.

## Invariants and the tests that prove them

| # | Invariant | Layer | Tests |
|---|---|---|---|
| I1 | Money is an integer number of minor units, 1 to 10¹⁵ | app + DB | `100` accepted; `1.5`, `1e3`, `"100"`, `0`, `-5`, cap + 1, `null`, missing → 400; DB cap check; value round-trips exactly |
| I2 | Invalid requests store nothing (malformed JSON, unknown fields, wrong types, two objects, > 64 KB, non-JSON Content-Type) | app | one test per case (400, 413, 415); `payments` and `idempotency_keys` counts unchanged |
| I3 | Payment is internally consistent: payer ≠ payee, both banks exist, currency INR, priority 1–5, deadline in the future | app + DB | field-level 400s; unknown bank → 422 |
| I4 | Duplicate detection: a payer cannot reuse an `external_ref` | DB unique → 409 | sequential 409 with `existing_payment_id`; 20 concurrent requests, same ref, different keys → 1×201, 19×409, one row; same ref from another payer → 201 |
| I5 | Same idempotency key + same body → at most one payment, retries get the same payment | app + DB lock | sequential replay: 201, same id, `Idempotency-Replayed: true`; 20 concurrent same key/body → same id everywhere, one row |
| I6 | Same key + different body → rejected, nothing created | app | 422 `idempotency_key_reused`; original unchanged; key reused on another endpoint also rejected |
| I7 | A failed request (400/409/422) does not consume its key | app | 409 duplicate leaves no key row; same key with a corrected body → 201 |
| I8 | Only allowed status transitions happen; SETTLED, REJECTED, FAILED are terminal | app + DB trigger | exhaustive 8×8 against both the Go state machine and the DB function |
| I9 | Concurrent status changes cannot both apply | conditional UPDATE | concurrent HOLDs on one QUEUED payment → exactly one succeeds, one history row |
| I10 | No Phase 2 API can make a payment SETTLED | app + Phase 1 trigger | no action maps to SETTLED; direct SQL still blocked by the ledger trigger |
| I11 | Every status change writes history in the same DB transaction, strictly ordered | app (single code path) + `audit_events.seq` | history after creation is RECEIVED → VALIDATED → QUEUED; rejection shows reason; forced failure after the history insert rolls back both |
| I12 | No Phase 2 API changes a balance; accounts start at 0 | app | POST /accounts with `available_balance` → 400; no PATCH route for accounts |
| I13 | `bank_code` unique, upper-cased, immutable; one account per bank per currency | DB + app | duplicate (incl. `abcd` vs `ABCD`) → 409; PATCH with `bank_code` → 400; second INR account → 409 |
| I14 | Bank changes and payment creation are audited with before/after | app | audit rows checked after each operation |
| I15 | Pagination never skips or repeats rows, even with inserts during paging | keyset cursor | 25 payments, limit 10, 3 inserted mid-way → all 25 exactly once, newest first; tampered cursor → 400 |
| I16 | Every response is JSON, including 404, 405, 500 | middleware | done in Chunk A |
| I17 | Proxy forwards POST/PATCH bodies and the relevant headers unchanged | frontend | curl through :3000 vs :8080; 413 for oversized bodies |

## Idempotency design (POST /payments)
- Header `Idempotency-Key`, required. 1–255 printable ASCII characters. Missing or invalid → 400.
- Fingerprint = SHA-256 of `METHOD PATH` + the **normalised** request (trimmed strings, upper-case
  currency, UTC deadline, default priority applied). Formatting differences do not count; a different
  amount, bank or ref does. The path is included so a key cannot be reused on another endpoint.
- One DB transaction:
  1. validate (400 → nothing stored);
  2. `INSERT INTO idempotency_keys … ON CONFLICT (key) DO NOTHING`;
     - key existed, same fingerprint → **201** with that key's payment (current state) and
       `Idempotency-Replayed: true`; no write;
     - key existed, different fingerprint → **422 `idempotency_key_reused`**;
  3. lock both banks `FOR SHARE`, insert the payment, transitions, history;
  4. store the payment id in `response_reference`; COMMIT.
- Concurrent same key: the second `INSERT … ON CONFLICT` waits for the first transaction. Commit → the
  second replays. Rollback → the second proceeds normally. No "in progress" state needed.
- Replays return the payment's current state, not a stored copy of the first response.
- Not yet: key expiry, per-client key scoping (comes with authentication).

## Status transition graph
```
RECEIVED  → VALIDATED | REJECTED
VALIDATED → QUEUED | REJECTED
QUEUED    → SETTLED* | HELD | DELAYED | FAILED | REJECTED
HELD      → QUEUED | FAILED | REJECTED
DELAYED   → QUEUED | HELD | SETTLED* | FAILED
SETTLED, REJECTED, FAILED → terminal
```
\* Settlement engine only (Phase 3). The Phase 1 trigger also requires balanced ledger entries in the same DB transaction.

- One Go table (`internal/payment/statemachine.go`); the SQL function `payment_transition_allowed`
  holds the same graph; a test compares both for all 64 pairs.
- All changes go through one function: check the graph (409 `transition_not_allowed`) →
  `UPDATE … WHERE id = $1 AND status = $from` (0 rows → 409 `stale_status`) → history row.
- REJECTED, HELD, DELAYED and FAILED require a `status_reason` (DB check).
- Creation: insert RECEIVED → business checks → VALIDATED → QUEUED, or → REJECTED with a reason code
  (`PAYER_BANK_NOT_ACTIVE`, `PAYEE_BANK_NOT_ACTIVE`, `NO_PAYER_ACCOUNT`, `NO_PAYEE_ACCOUNT`). Returned as 201
  because the request was valid; the rejection is a stored business outcome. Liquidity is not checked here.

### Operator actions
| Action | From | To |
|---|---|---|
| HOLD | QUEUED, DELAYED | HELD |
| RELEASE | HELD | QUEUED |
| CANCEL | VALIDATED, QUEUED, HELD | REJECTED |

A reason (1–500 characters) is required for every action.

## Endpoints (all under /api/v1)
| Method | Path | Notes |
|---|---|---|
| GET | /health, /ready | Phase 1 |
| POST | /banks | `bank_code`, `name`, optional `status` (default ACTIVE) |
| GET | /banks | filter `status` (repeatable); paginated |
| GET | /banks/{id} | includes the bank's accounts |
| PATCH | /banks/{id} | `name` and/or `status` only |
| POST | /accounts | `bank_id`, `currency` (INR); balances start at 0 |
| GET | /accounts | filters `bank_id`, `currency`; paginated |
| GET | /accounts/{id} | |
| POST | /payments | requires `Idempotency-Key` |
| GET | /payments | filters below; paginated, newest first |
| GET | /payments/{id} | |
| GET | /payments/{id}/history | ordered by `seq` |
| POST | /payments/{id}/actions | HOLD, RELEASE, CANCEL with a reason |

GET /payments filters: `status` (repeatable), `payer_bank_id`, `payee_bank_id`, `bank_id` (either side),
`external_ref`, `priority_min`, `priority_max`, `amount_min_minor`, `amount_max_minor`, `created_from`,
`created_to`, `deadline_before`. Unknown parameters → 400.

Pagination: `?limit=1..100` (default 50) and `?cursor=`; response `{"data":[…],"page":{"limit":N,"next_cursor":"…"|null}}`.

## Build order (Chunk B)
1. audit + banks + accounts
2. payments: create, get, history; idempotency; duplicate detection
3. actions endpoint; GET /payments filters
4. docs (`docs/api.md`, `docs/assumptions.md`, `docs/database.md`, README) and final verification

## Out of scope for Phase 2
Authentication, rate limiting, idempotency key expiry, frontend pages (Phase 8), effects of a bank
status change on existing payments (Phase 3 settlement checks bank status), liquidity checks (Phase 3).
