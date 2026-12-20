"""Turn a validated request into the simulator's inputs: check every disruption
against the snapshot, and generate the extra payments of INCREASED_VOLUME.
"""

from __future__ import annotations

import hashlib
import json
from datetime import datetime, timedelta

from app.schemas import (BankOutage, IncreasedVolume, LiquidityShock, PaymentDelay, PaymentFailure,
                         SimulateRequest, Snapshot)
from simulation.engine import WAITING, Events, Payment, SimulationError


def snapshot_hash(s: Snapshot) -> str:
    """SHA-256 of the snapshot's content, independent of the order of its lists."""
    d = s.model_dump(mode="json")
    d["banks"].sort(key=lambda b: b["id"])
    d["balances"].sort(key=lambda b: (b["bank_id"], b["currency"]))
    d["payments"].sort(key=lambda p: p["id"])
    return hashlib.sha256(json.dumps(d, sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def deadline_slot(deadline_at: datetime | None, as_of: datetime, slot_minutes: int) -> int | None:
    """The last slot that is still on time: slot t happens at as_of + t * slot_minutes, and Phase 6
    flags a deadline as missed when that time is after deadline_at. Negative when the deadline is
    already past at the snapshot. Floor division of timedeltas is exact (integer microseconds)."""
    if deadline_at is None:
        return None
    return (deadline_at - as_of) // timedelta(minutes=slot_minutes)


def inputs(s: Snapshot, slot_minutes: int | None = None) -> tuple[list[Payment], dict[str, int],
                                                                  dict[str, tuple[str, str]]]:
    """The payments a batch run could contain, the balances and the banks.

    With slot_minutes, each payment also gets its deadline slot (FEASIBLE_FIRST and Phase 7 use it).
    """
    banks = {b.id: (b.bank_code, b.status) for b in s.banks}
    balances = {a.bank_id: a.available_minor for a in s.balances}
    payments = []
    for p in sorted(s.payments, key=lambda p: p.id):
        if p.status not in WAITING:
            continue
        for bank in (p.payer_bank_id, p.payee_bank_id):
            if bank not in balances:
                # POST /payments never queues such a payment, so the data is wrong.
                raise SimulationError("bank_without_account",
                                      f"payment {p.id} uses bank {bank}, which has no account in the snapshot",
                                      {"payment_id": p.id, "bank_id": bank})
        dslot = None if slot_minutes is None else deadline_slot(p.deadline_at, s.as_of, slot_minutes)
        payments.append(Payment(p.id, p.external_ref, p.payer_bank_id, p.payee_bank_id, p.amount_minor,
                                p.priority, p.deadline_at, (0, p.created_at, p.id), p.status, deadline_slot=dslot))
    return payments, balances, banks


def canonical(disruptions) -> list[dict]:
    """The disruptions in a fixed order, so the order they were added in has no effect."""
    out = [d.model_dump(mode="json") for d in disruptions]
    return sorted(out, key=lambda d: (d["type"], d.get("payment_id", ""), d.get("bank_id", "")))


def _invalid(code: str, message: str, **details) -> SimulationError:
    return SimulationError(code, message, details)


def events(req: SimulateRequest, payments: list[Payment], balances: dict[str, int],
           banks: dict[str, tuple[str, str]], digest: str) -> Events:
    known = {p.id for p in req.snapshot.payments}
    waiting = {p.id for p in payments}
    shocks: dict[str, int] = {}
    outages: dict[str, int] = {}
    failures: set[str] = set()
    delays: dict[str, int] = {}
    arrivals: tuple[Payment, ...] = ()
    seen: set[tuple[str, str]] = set()

    for d in req.disruptions:
        target = getattr(d, "payment_id", None) or getattr(d, "bank_id", "")
        if (d.type, target) in seen:
            raise _invalid("duplicate_disruption", f"{d.type} is given twice for the same target",
                           type=d.type, target=target)
        seen.add((d.type, target))

        if isinstance(d, (PaymentDelay, PaymentFailure)):
            if d.payment_id not in known:
                raise _invalid("payment_not_in_snapshot", f"payment {d.payment_id} is not in the snapshot",
                               payment_id=d.payment_id)
            if d.payment_id not in waiting:
                raise _invalid("payment_not_disruptable", "only a QUEUED or DELAYED payment can be delayed or failed",
                               payment_id=d.payment_id)
            if d.payment_id in failures or d.payment_id in delays:
                raise _invalid("conflicting_disruptions", "a payment cannot be both delayed and failed",
                               payment_id=d.payment_id)
            if isinstance(d, PaymentFailure):
                failures.add(d.payment_id)
            else:
                if d.delay_slots >= req.horizon_slots:
                    raise _invalid("delay_beyond_horizon", "delay_slots must be less than horizon_slots",
                                   delay_slots=d.delay_slots, horizon_slots=req.horizon_slots)
                delays[d.payment_id] = d.delay_slots

        elif isinstance(d, (LiquidityShock, BankOutage)):
            if d.bank_id not in banks:
                raise _invalid("bank_not_in_snapshot", f"bank {d.bank_id} is not in the snapshot", bank_id=d.bank_id)
            if isinstance(d, LiquidityShock):
                available = balances.get(d.bank_id, 0)
                if d.amount_minor > available:
                    # Not clamped: the result must describe the shock that was asked for.
                    raise _invalid("shock_exceeds_balance", "the shock is larger than the bank's available balance",
                                   bank_id=d.bank_id, available_minor=available, amount_minor=d.amount_minor)
                shocks[d.bank_id] = d.amount_minor
            else:
                if banks[d.bank_id][1] != "ACTIVE":
                    raise _invalid("bank_not_active", "only an ACTIVE bank can have an outage",
                                   bank_id=d.bank_id, status=banks[d.bank_id][1])
                if d.duration_slots > req.horizon_slots:
                    raise _invalid("outage_beyond_horizon", "duration_slots must not exceed horizon_slots",
                                   duration_slots=d.duration_slots, horizon_slots=req.horizon_slots)
                outages[d.bank_id] = d.duration_slots  # equal to the horizon: never back

        elif isinstance(d, IncreasedVolume):
            arrivals = generate(d, req.seed, digest, req.horizon_slots, balances, banks)

    return Events(shocks=dict(sorted(shocks.items())), outages=dict(sorted(outages.items())),
                  failures=tuple(sorted(failures)), delays=dict(sorted(delays.items())), arrivals=arrivals)


def generate(d: IncreasedVolume, seed: int, digest: str, horizon: int, balances: dict[str, int],
             banks: dict[str, tuple[str, str]]) -> tuple[Payment, ...]:
    """Extra payments derived only from SHA-256 of (seed, snapshot hash, index).

    No random module: its sequences are not guaranteed across Python versions.
    """
    if d.min_amount_minor > d.max_amount_minor:
        raise _invalid("invalid_amount_range", "min_amount_minor must not exceed max_amount_minor")
    if d.spread_slots > horizon:
        raise _invalid("spread_beyond_horizon", "spread_slots must not exceed horizon_slots",
                       spread_slots=d.spread_slots, horizon_slots=horizon)
    active = sorted(b for b, (_, status) in banks.items() if status == "ACTIVE" and b in balances)
    if len(active) < 2:
        raise _invalid("not_enough_banks", "extra payments need at least two ACTIVE banks with accounts",
                       active_banks=len(active))

    out = []
    for i in range(d.count):
        def draw(what: str, i: int = i) -> int:
            return int.from_bytes(hashlib.sha256(f"{seed}\n{digest}\n{i}\n{what}".encode()).digest()[:8])

        payer = active[draw("payer") % len(active)]
        others = [b for b in active if b != payer]
        payee = others[draw("payee") % len(others)]
        amount = d.min_amount_minor + draw("amount") % (d.max_amount_minor - d.min_amount_minor + 1)
        slot = draw("slot") % d.spread_slots
        out.append(Payment(f"gen-{i:04d}-{draw('id'):016x}", f"SIMGEN-{i:04d}", payer, payee, amount,
                           1 + draw("priority") % 5, None, (1, slot, i), "QUEUED", arrival_slot=slot, generated=True))
    return tuple(out)
