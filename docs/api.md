# ClearSet API (Phase 2)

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
| 400 | `idempotency_key_required` / `idempotency_key_invalid` | POST /payments without a valid key |
| 404 | `not_found` | no route matches the path |
| 404 | `bank_not_found` / `account_not_found` / `payment_not_found` | resource does not exist |
| 405 | `method_not_allowed` | route exists but not for this method (`Allow` header lists methods) |
| 409 | `bank_code_taken` / `account_exists` | uniqueness conflict |
| 409 | `duplicate_payment` | same payer already used this `external_ref` (`details.existing_payment_id`) |
| 409 | `transition_not_allowed` | status change not in the graph / action not available in this status |
| 409 | `stale_status` | the payment changed while this request ran; re-read and retry |
| 413 | `request_too_large` | body over 64 KB |
| 415 | `unsupported_media_type` | Content-Type is not application/json |
| 422 | `bank_not_found` (POST /accounts, /payments) | referenced bank does not exist |
| 422 | `idempotency_key_reused` | key already used with a different request |
| 500 | `internal_error` | unexpected error; details only in server logs |

**Lists** are paginated with a keyset cursor, newest first:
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
Balances are read-only in Phase 2: accounts open at 0 and money only enters through the ledger (Phase 3).

| Method | Path | Body / query | Success |
|---|---|---|---|
| POST | `/accounts` | `bank_id`, `currency` (`INR` only) | 201 + `Location` |
| GET | `/accounts` | `bank_id`, `currency`, `limit`, `cursor` | 200 list |
| GET | `/accounts/{id}` | | 200 |

Account fields: `id`, `bank_id`, `currency`, `available_balance_minor`, `reserved_balance_minor`, `created_at`.

## Payments
Payment fields: `id`, `external_ref`, `payer_bank_id`, `payee_bank_id`, `amount_minor`, `currency`,
`priority` (1 lowest … 5 most urgent), `deadline_at` (nullable), `status`, `status_reason` (nullable),
`created_at`, `updated_at`.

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
\* settlement engine only (Phase 3), which must also write balanced ledger entries in the same DB transaction.
Enforced in Go (`internal/payment/statemachine.go`) and in PostgreSQL (`payment_transition_allowed`);
a test checks the two agree on all 64 pairs.
