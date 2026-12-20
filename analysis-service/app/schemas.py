"""Request schema: a snapshot of the simulated payment network, sent by the Go backend.

Snapshot v1 is the contract between Go and this service (and the input that
Phase 6 simulations will reuse). Validation is strict on purpose: money must be
a JSON integer (no 1.5, 1e3 or "100"), unknown fields are rejected, and every
model is frozen so the analysis code cannot modify its input.
"""

from __future__ import annotations

from typing import Annotated, Literal

from pydantic import AwareDatetime, BaseModel, BeforeValidator, ConfigDict, Field, StrictInt, StrictStr

MAX_AMOUNT_MINOR = 10**15  # same bound as the Go API (stays below 2**53)
INT64_MAX = 2**63 - 1
MAX_BANKS = 5_000
MAX_PAYMENTS = 20_000

PaymentStatus = Literal["RECEIVED", "VALIDATED", "QUEUED", "HELD", "DELAYED", "SETTLED", "REJECTED", "FAILED"]
BankStatus = Literal["ACTIVE", "PAUSED", "OFFLINE"]

Id = Annotated[StrictStr, Field(min_length=1, max_length=64)]
Text = Annotated[StrictStr, Field(min_length=1, max_length=200)]
Currency = Annotated[StrictStr, Field(pattern=r"^[A-Z]{3}$")]
Amount = Annotated[StrictInt, Field(ge=1, le=MAX_AMOUNT_MINOR)]
Balance = Annotated[StrictInt, Field(ge=0, le=INT64_MAX)]
Priority = Annotated[StrictInt, Field(ge=1, le=5)]


def _iso_string(v: object) -> object:
    # Timestamps must be ISO-8601 strings with an offset; numbers (Unix time) are refused.
    if not isinstance(v, str):
        raise ValueError("must be an ISO-8601 timestamp string with a UTC offset")
    return v


Timestamp = Annotated[AwareDatetime, BeforeValidator(_iso_string)]


class Frozen(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)


class Bank(Frozen):
    id: Id
    bank_code: Text
    name: Text
    status: BankStatus


class AccountBalance(Frozen):
    bank_id: Id
    currency: Currency
    available_minor: Balance


class Payment(Frozen):
    id: Id
    external_ref: Text
    payer_bank_id: Id
    payee_bank_id: Id
    amount_minor: Amount
    currency: Currency
    priority: Priority
    status: PaymentStatus
    deadline_at: Timestamp | None = None
    created_at: Timestamp


class Snapshot(Frozen):
    snapshot_version: Literal[1]
    as_of: Timestamp
    currency: Currency
    banks: Annotated[list[Bank], Field(max_length=MAX_BANKS)]
    balances: Annotated[list[AccountBalance], Field(max_length=MAX_BANKS)]
    payments: Annotated[list[Payment], Field(max_length=MAX_PAYMENTS)]


class NetworkRequest(Frozen):
    snapshot: Snapshot


class AffectedRequest(Frozen):
    snapshot: Snapshot
    payment_id: Id
    max_depth: Annotated[StrictInt, Field(ge=1, le=50)] | None = None


class ExposureRequest(Frozen):
    snapshot: Snapshot
    bank_id: Id


def check_snapshot(s: Snapshot) -> list[tuple[str, str]]:
    """Cross-field rules a per-field schema cannot express. Returns (field, message) pairs.

    Rejecting instead of guessing: a snapshot that breaks one of these rules
    means the sender has a bug or the data is corrupt, so no analysis is run.
    """
    errs: list[tuple[str, str]] = []
    bank_ids: set[str] = set()
    for i, b in enumerate(s.banks):
        if b.id in bank_ids:
            errs.append((f"snapshot.banks[{i}].id", f"duplicate bank id {b.id}"))
        bank_ids.add(b.id)

    seen_balance: set[tuple[str, str]] = set()
    for i, a in enumerate(s.balances):
        f = f"snapshot.balances[{i}]"
        if a.bank_id not in bank_ids:
            errs.append((f + ".bank_id", f"unknown bank {a.bank_id}"))
        if a.currency != s.currency:
            errs.append((f + ".currency", f"must be the snapshot currency {s.currency}"))
        if (a.bank_id, a.currency) in seen_balance:
            errs.append((f, f"duplicate balance for bank {a.bank_id}"))
        seen_balance.add((a.bank_id, a.currency))

    payment_ids: set[str] = set()
    for i, p in enumerate(s.payments):
        f = f"snapshot.payments[{i}]"
        if p.id in payment_ids:
            errs.append((f + ".id", f"duplicate payment id {p.id}"))
        payment_ids.add(p.id)
        if p.payer_bank_id not in bank_ids:
            errs.append((f + ".payer_bank_id", f"unknown bank {p.payer_bank_id}"))
        if p.payee_bank_id not in bank_ids:
            errs.append((f + ".payee_bank_id", f"unknown bank {p.payee_bank_id}"))
        if p.payer_bank_id == p.payee_bank_id:
            errs.append((f + ".payee_bank_id", "payer and payee are the same bank (self-loop)"))
        if p.currency != s.currency:
            errs.append((f + ".currency", f"must be the snapshot currency {s.currency}"))
    return errs


# ---------- Phase 6: scenario simulation ----------

MAX_DISRUPTIONS = 20
MAX_VOLUME_COUNT = 1_000
MAX_HORIZON_SLOTS = 50

SlotCount = Annotated[StrictInt, Field(ge=1, le=MAX_HORIZON_SLOTS)]


class PaymentDelay(Frozen):
    type: Literal["PAYMENT_DELAY"]
    payment_id: Id
    delay_slots: SlotCount


class LiquidityShock(Frozen):
    type: Literal["LIQUIDITY_SHOCK"]
    bank_id: Id
    amount_minor: Amount


class BankOutage(Frozen):
    type: Literal["BANK_OUTAGE"]
    bank_id: Id
    duration_slots: SlotCount


class PaymentFailure(Frozen):
    type: Literal["PAYMENT_FAILURE"]
    payment_id: Id


class IncreasedVolume(Frozen):
    type: Literal["INCREASED_VOLUME"]
    count: Annotated[StrictInt, Field(ge=1, le=MAX_VOLUME_COUNT)]
    min_amount_minor: Amount
    max_amount_minor: Amount
    spread_slots: SlotCount


Disruption = Annotated[
    PaymentDelay | LiquidityShock | BankOutage | PaymentFailure | IncreasedVolume,
    Field(discriminator="type"),
]


class SimulateRequest(Frozen):
    snapshot: Snapshot
    strategy: Literal["FIFO", "PRIORITY", "FEASIBLE_FIRST"]  # CP_SAT plans with /v1/recover
    seed: Annotated[StrictInt, Field(ge=0, le=INT64_MAX)]
    horizon_slots: SlotCount = 10
    slot_minutes: Annotated[StrictInt, Field(ge=1, le=1440)] = 60
    disruptions: Annotated[list[Disruption], Field(max_length=MAX_DISRUPTIONS)] = []


class ValidateRequest(Frozen):
    """A scenario without a strategy: checked against the snapshot, never simulated."""

    snapshot: Snapshot
    seed: Annotated[StrictInt, Field(ge=0, le=INT64_MAX)]
    horizon_slots: SlotCount = 10
    slot_minutes: Annotated[StrictInt, Field(ge=1, le=1440)] = 60
    disruptions: Annotated[list[Disruption], Field(max_length=MAX_DISRUPTIONS)] = []
