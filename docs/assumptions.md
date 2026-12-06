# Simulation assumptions and decisions

ClearSet is an **educational simulation**. It does not connect to real banks, process real money,
or model any specific real payment system's rules. Every assumption below is a deliberate
simplification; change it here first if the model changes.

## Banks and accounts
- **Payments to or from a PAUSED or OFFLINE bank are REJECTED with a reason code.**
  At creation, the payer bank and the payee bank must both be ACTIVE. Otherwise the request is still
  accepted and stored (HTTP 201), but the payment goes RECEIVED → REJECTED with
  `status_reason` `PAYER_BANK_NOT_ACTIVE: …` or `PAYEE_BANK_NOT_ACTIVE: …` (the payer is checked
  first). The payment is kept so operators can see what was attempted and why it was refused.
  *Decided at Phase 2 approval.*
- Changing a bank's status does **not** change payments that already exist. Whether a QUEUED payment
  involving a PAUSED or OFFLINE bank can settle is decided by the settlement engine (Phase 3).
- Both banks must have an account in the payment currency, otherwise REJECTED with
  `NO_PAYER_ACCOUNT` / `NO_PAYEE_ACCOUNT`.
- One settlement account per bank per currency. Only INR is supported for now.
- Accounts open with a zero balance. Balances change only through ledger entries (Phase 3), never
  by direct API edits.
- A bank's `bank_code` is permanent once created.

## Payments
- Money is integer minor units (paise). Maximum payment amount is 10¹⁵ paise, chosen to stay
  below 2⁵³ (JavaScript precision) and far from int64 overflow when amounts are summed.
- Priority is 1 (lowest) to 5 (most urgent), default 3.
- A valid payment is created and immediately moves RECEIVED → VALIDATED → QUEUED, meaning "eligible
  for settlement". There is no separate step that queues validated payments.
- Liquidity is **not** checked at creation. A QUEUED payment may later wait or fail in settlement.
- `external_ref` is unique per payer bank, not globally: two different banks may use the same reference.
- A payment's identity (external_ref, payer, payee, amount, currency, creation time) never changes.
- SETTLED, REJECTED and FAILED are final. A wrongly rejected payment is resubmitted as a new payment.
- Operator actions (HOLD, RELEASE, CANCEL) always require a reason.

## Idempotency
- An idempotency replay returns the payment's *current* state, not a byte-for-byte copy of the first
  response (only the payment id is stored with the key).
- Idempotency keys never expire and are global, because there is no authentication yet. When users
  exist, keys will be scoped per caller.

## Time
- Timestamps are set by PostgreSQL (`now()` = start of the database transaction). All changes in
  one transaction share a timestamp; the audit `seq` column gives their exact order.
- `created_from` / `created_to` filters use the half-open range `[from, to)`.

## Not modelled (yet)
- Authentication and roles (later phase); rate limiting.
- Legal or operational availability of netting in any real system (see spec Module C).
- Multiple currencies and FX.
