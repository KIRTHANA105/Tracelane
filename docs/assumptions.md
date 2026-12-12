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
- Changing a bank's status does **not** change payments that already exist. A QUEUED payment involving
  a PAUSED or OFFLINE bank does not settle: the settlement attempt leaves it DELAYED with
  `PAYER_BANK_NOT_ACTIVE` / `PAYEE_BANK_NOT_ACTIVE`, and a later batch retries it.
- Both banks must have an account in the payment currency, otherwise REJECTED with
  `NO_PAYER_ACCOUNT` / `NO_PAYEE_ACCOUNT`.
- One settlement account per bank per currency. Only INR is supported for now.
- Accounts open with a zero balance. Balances change only through ledger entries, never by direct
  API edits.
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
- **A replay returns the current state, not a copy of the first response.** Only the id of what was
  created is stored with the key. A replayed POST /payments returns the payment as it is now (it may have
  settled since). A replayed liquidity request returns the original ledger transaction (immutable) and the
  account's *current* balance, not the balance right after the original request.
- Idempotency keys never expire and are global, because there is no authentication yet. When users
  exist, keys will be scoped per caller.

## Time
- Timestamps are set by PostgreSQL (`now()` = start of the database transaction). All changes in
  one transaction share a timestamp; the audit `seq` column gives their exact order.
- `created_from` / `created_to` filters use the half-open range `[from, to)`.

## Funding source and liquidity (Phase 3)
- Money enters and leaves the simulation through **`SIMFUND`**, a system bank with one `FUNDING_SOURCE`
  account per currency. Its balance is minus all money issued, so it is negative by design and every
  balance in the system sums to 0. It cannot send or receive payments, get new accounts, or be adjusted.
- **Liquidity top-ups and withdrawals do not require the bank to be ACTIVE.** Liquidity is an
  operator action on an account (for example, funding a PAUSED bank before reactivating it); it never moves
  money between participants, so a bank's status does not affect it. Settlements still require both banks
  to be ACTIVE.
- `reserved_balance` is not used yet and stays 0.

## Settlement (Phase 3)
- Settlement is **gross, payment by payment**, each in its own DB transaction. Clearing (bilateral and
  multilateral netting) is calculated and shown for a batch but not used to move money: no real system's
  netting rules are modelled.
- A payment that cannot settle (insufficient liquidity, inactive bank) becomes or stays DELAYED with a
  reason; no money moves. DELAYED payments can be put in a later batch.
- A batch run repeats its remaining payments in passes until a pass settles nothing, so a payment that is
  waiting for incoming money can settle later in the same run.
- A batch run is **asynchronous** (202). At most `BATCH_MAX_CONCURRENT_RUNS` (default 2, max 4) batches run at
  once; more get 429. With a pool of 10 connections and at most 2 per run, at least 2 connections are always
  left for other requests.
- A settlement attempt that waits longer than `SETTLEMENT_LOCK_TIMEOUT` (default 5 s) for a row lock is
  **not an error**: it is recorded as a not-settled attempt (`LOCK_TIMEOUT`) and the run moves on. The busy
  payment is retried in the next pass or a later batch.
- Errors shown by the API never contain raw database text; the server log has it under a `ref`.
- On a **graceful** stop (SIGTERM, `docker compose stop`), a running batch finishes its current attempt and
  ends FAILED with `RUN_INTERRUPTED`; settled payments stay settled. The backend container gets 20 s to stop.
- After a **hard** kill (crash, SIGKILL), a batch with no runner left stays RUNNING until an operator marks
  it FAILED with a reason. There is no automatic timeout (see [known-issues.md](known-issues.md), M3).
- **A payment is in at most one open batch (L12) is enforced in the application only.** Batch creation
  takes a transaction-scoped advisory lock and then excludes payments already in an open batch. There is
  no database constraint, because "open" is a property of the batch, not of the membership row; code that
  inserts into `batch_payments` directly without the lock could break the rule.

## Corrections (Phase 3)
- Ledger rows are never changed or deleted. A mistake is corrected by a **compensating transaction**, the
  exact mirror of the original. Each transaction can be corrected at most once, and a correction cannot be
  corrected (to correct it again, write a new liquidity adjustment or payment).
- **A reversed settlement stays SETTLED.** The payment keeps status `SETTLED`; the API shows
  `reversed: true` (derived from the ledger), and its history gets a `SETTLEMENT_REVERSED` event. There is no
  REVERSED status, because SETTLED is final in the status graph and the ledger is the record of money.
  *Decided at Phase 3 approval (decision 3).*
- A correction is refused (409) if it would make any participant account negative, for example because the
  payee already spent the money. The operator must add liquidity first. The funding source is exempt.

## Graph analysis (Phase 5)
- **Reachability means potential exposure, never a proven dependency.** The traversal ignores timing, deadlines and
  liquidity. A bank may have enough money to pay anyway. Liquidity figures are shown as indicators and never
  filter findings.
- Only **open** payments carry exposure: VALIDATED, QUEUED, HELD, DELAYED. A SETTLED payment has arrived; a
  REJECTED or FAILED one never will. RECEIVED exists only inside payment creation.
- Affected-payments starts from a payment that may not arrive: QUEUED, HELD, DELAYED or FAILED.
- The Go backend reads the data in one `REPEATABLE READ, READ ONLY` transaction and sends it to the analysis
  service, which stores nothing and cannot reach the database. The funding source (`SIMFUND`) is left out.
- The analysis service is optional for everything else: it is not part of `/ready`, and while it is down only
  `/analysis/*` fails (503).
- Its port is not published, because it has no authentication.
- Limits: 5,000 banks, 20,000 payments, 1,000 cycles of up to 10 banks.
- INR only, like the rest of the simulation.

## Not modelled (yet)
- Authentication and roles (later phase); rate limiting.
- Legal or operational availability of netting in any real system (see spec Module C).
- Multiple currencies and FX.
