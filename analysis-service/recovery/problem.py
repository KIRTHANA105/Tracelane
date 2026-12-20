"""The recovery problem: built once from a request, then read by all four strategies, the checker,
the objective and the metrics. Frozen, so no strategy can change what the next one sees.

Time is the Phase 6 slot grid: slot t is the batch run at as_of + t * slot_minutes, t = 0..H-1.
The problem is the *disrupted* timeline: shocks lower opening balances, outages make banks
unavailable until their return slot, failed payments cannot settle, delayed payments cannot
settle before their release slot, generated payments not before their arrival slot.
"""

from __future__ import annotations

import hashlib
import json
from dataclasses import dataclass
from types import MappingProxyType

from recovery.config import RecoverRequest
from simulation import scenario
from simulation.engine import Events, Gate, Payment, SimulationError

# Eligible payments the optimizer accepts. Set from measured solve times so that typical solves
# end well under 8 s on the deterministic budget: see docs/phase7-plan.md, "Measured solve times".
MAX_RECOVERY_PAYMENTS = 40
# Money bounds that keep every CP-SAT sum exact in int64 (and far below 2**53).
MAX_OPTIMIZER_AMOUNT = 10**13
MAX_OPTIMIZER_TOTAL = 4 * 10**15

LIQUIDITY_UNIT_PER_MILLE = 1_000  # one liquidity unit = 1/1000 of the total eligible amount


@dataclass(frozen=True)
class Item:
    """A payment that can settle in this problem."""

    id: str
    ref: str
    payer: str
    payee: str
    amount: int
    priority: int
    arrival: int  # slot it exists from (0 for snapshot payments)
    earliest: int  # max(arrival, release of a PAYMENT_DELAY)
    deadline_slot: int | None  # last slot still on time; negative if already past
    generated: bool


@dataclass(frozen=True)
class Req:
    """A hard requirement: payment_id settles by slot by (H - 1 when no slot was given)."""

    payment_id: str
    by: int
    sources: tuple[str, ...]  # EXPLICIT and/or HARD_DEADLINE


@dataclass(frozen=True)
class Problem:
    sha256: str
    snapshot_sha256: str
    horizon: int
    slot_minutes: int
    seed: int
    items: tuple[Item, ...]  # sorted by id
    by_id: MappingProxyType  # id -> Item
    opening: MappingProxyType  # bank -> balance at slot 0, after shocks
    codes: MappingProxyType  # bank -> bank_code
    base_status: MappingProxyType  # bank -> status in the snapshot
    outages: MappingProxyType  # bank -> first slot it is ACTIVE again
    failed: tuple[str, ...]  # payments FAILED by the scenario
    rejected: MappingProxyType  # generated payment -> reason it was REJECTED on arrival
    refs: MappingProxyType  # every payment id of the problem -> external ref
    dependencies: tuple[tuple[str, str], ...]  # (payment, depends_on), sorted
    requirements: tuple[Req, ...]  # sorted by payment id
    capacity: int | None
    weights: MappingProxyType  # delay, lateness, liquidity, unsettled
    liquidity_unit: int
    config: dict  # canonical recovery config, as hashed
    disruptions: list  # canonical disruptions, as hashed
    # The Phase 6 engine's inputs, so the heuristics run on exactly the same data.
    engine_payments: tuple[Payment, ...]
    engine_balances: MappingProxyType
    engine_banks: MappingProxyType
    events: Events

    def available(self, bank: str, slot: int) -> bool:
        """The bank is ACTIVE in this slot (an outage ends at the start of its return slot)."""
        if self.base_status[bank] != "ACTIVE":
            return False
        back = self.outages.get(bank)
        return back is None or slot >= back

    def allowed_slots(self, item: Item) -> list[int]:
        return [t for t in range(item.earliest, self.horizon)
                if self.available(item.payer, t) and self.available(item.payee, t)]

    def gate(self) -> Gate | None:
        if not self.dependencies and self.capacity is None:
            return None
        deps: dict[str, list[str]] = {}
        for p, r in self.dependencies:
            deps.setdefault(p, []).append(r)
        return Gate(deps={p: tuple(rs) for p, rs in sorted(deps.items())}, capacity=self.capacity)

    def requirement(self, pid: str) -> Req | None:
        for r in self.requirements:
            if r.payment_id == pid:
                return r
        return None


def _invalid(code: str, message: str, **details) -> SimulationError:
    return SimulationError(code, message, details)


def canonical_json(v) -> bytes:
    return json.dumps(v, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode()


def build(req: RecoverRequest) -> Problem:
    s = req.snapshot
    digest = scenario.snapshot_hash(s)
    originals, balances, banks = scenario.inputs(s, req.slot_minutes)
    ev = scenario.events(req, originals, balances, banks, digest)
    H = req.horizon_slots
    base_status = {b: st for b, (_, st) in banks.items()}
    codes = {b: c for b, (c, _) in banks.items()}

    def available(bank: str, t: int) -> bool:
        if base_status[bank] != "ACTIVE":
            return False
        back = ev.outages.get(bank)
        return back is None or t >= back

    rejected: dict[str, str] = {}
    for p in ev.arrivals:  # the creation rule of POST /payments, at the arrival slot; payer first
        for side, bank in (("PAYER", p.payer), ("PAYEE", p.payee)):
            if not available(bank, p.arrival_slot):
                rejected[p.id] = f"{side}_BANK_NOT_ACTIVE: {side.lower()} bank {codes[bank]} is not ACTIVE"
                break

    failed = set(ev.failures)
    items = []
    for p in (*originals, *ev.arrivals):
        if p.id in failed or p.id in rejected:
            continue
        earliest = max(p.arrival_slot, ev.delays.get(p.id, 0))
        items.append(Item(p.id, p.external_ref, p.payer, p.payee, p.amount, p.priority, p.arrival_slot, earliest,
                          p.deadline_slot, p.generated))
    items.sort(key=lambda i: i.id)

    if len(items) > MAX_RECOVERY_PAYMENTS:
        raise _invalid("optimization_too_large",
                       f"the recovery problem has {len(items)} payments that can settle; the limit is "
                       f"{MAX_RECOVERY_PAYMENTS}", payments=len(items), max_payments=MAX_RECOVERY_PAYMENTS)

    opening = dict(balances)
    for b, a in ev.shocks.items():
        opening[b] -= a
    amounts = [i.amount for i in items]
    if (any(a > MAX_OPTIMIZER_AMOUNT for a in amounts) or any(v > MAX_OPTIMIZER_AMOUNT for v in opening.values())
            or sum(amounts) + sum(opening.values()) > MAX_OPTIMIZER_TOTAL):
        # Refused, never scaled or rounded: the optimizer works on exact minor units only.
        raise _invalid("money_too_large_for_optimizer",
                       f"amounts and balances must be at most {MAX_OPTIMIZER_AMOUNT} each and "
                       f"{MAX_OPTIMIZER_TOTAL} in total for the optimizer",
                       max_amount_minor=MAX_OPTIMIZER_AMOUNT, max_total_minor=MAX_OPTIMIZER_TOTAL)

    refs = {p.id: p.external_ref for p in (*originals, *ev.arrivals)}
    snapshot_ids = {p.id for p in s.payments}

    def known(pid: str, field: str) -> None:
        if pid in refs:
            return
        if pid in snapshot_ids:
            raise _invalid(f"{field}_payment_not_open",
                           f"payment {pid} is in the snapshot but is not QUEUED or DELAYED, so it is not part of "
                           f"the recovery", payment_id=pid)
        raise _invalid(f"{field}_unknown_payment", f"payment {pid} is not in the snapshot or the generated payments",
                       payment_id=pid)

    deps = []
    for d in req.recovery.dependencies:
        known(d.payment_id, "dependency")
        known(d.depends_on_payment_id, "dependency")
        if d.payment_id == d.depends_on_payment_id:
            raise _invalid("dependency_self", "a payment cannot depend on itself", payment_id=d.payment_id)
        deps.append((d.payment_id, d.depends_on_payment_id))
    if len(set(deps)) != len(deps):
        raise _invalid("duplicate_dependency", "the same dependency is given twice")
    deps.sort()

    explicit: dict[str, int] = {}
    for r in req.recovery.required:
        known(r.payment_id, "required")
        if r.payment_id in explicit:
            raise _invalid("duplicate_required", f"payment {r.payment_id} is required twice", payment_id=r.payment_id)
        if r.by_slot is not None and r.by_slot >= H:
            raise _invalid("by_slot_beyond_horizon", "by_slot must be less than horizon_slots",
                           payment_id=r.payment_id, by_slot=r.by_slot, horizon_slots=H)
        explicit[r.payment_id] = H - 1 if r.by_slot is None else r.by_slot

    by_deadline: dict[str, int] = {}
    if req.recovery.hard_deadlines:
        # Only deadlines inside the horizon: a later deadline cannot be missed within it.
        for p in (*originals, *ev.arrivals):
            if p.id not in failed and p.id not in rejected and p.deadline_slot is not None and p.deadline_slot < H:
                by_deadline[p.id] = p.deadline_slot
    reqs = []
    for pid in sorted({*explicit, *by_deadline}):
        sources = tuple(src for src, m in (("EXPLICIT", explicit), ("HARD_DEADLINE", by_deadline)) if pid in m)
        reqs.append(Req(pid, min(m[pid] for m in (explicit, by_deadline) if pid in m), sources))

    total = sum(amounts)
    unit = max(1, -(-total // LIQUIDITY_UNIT_PER_MILLE))
    w = req.settings.weights
    weights = {"delay": w.delay, "lateness": w.lateness, "liquidity": w.liquidity, "unsettled": w.unsettled}
    config = {
        "dependencies": [{"payment_id": p, "depends_on_payment_id": r} for p, r in deps],
        "required": [{"payment_id": r.payment_id, "by_slot": r.by_slot}
                     for r in sorted(req.recovery.required, key=lambda r: r.payment_id)],
        "hard_deadlines": req.recovery.hard_deadlines,
        "slot_capacity": req.recovery.slot_capacity,
    }
    disruptions = scenario.canonical(req.disruptions)
    problem_doc = {"snapshot_sha256": digest, "seed": req.seed, "horizon_slots": H, "slot_minutes": req.slot_minutes,
                   "disruptions": disruptions, "recovery": config, "weights": weights}
    return Problem(
        sha256=hashlib.sha256(canonical_json(problem_doc)).hexdigest(),
        snapshot_sha256=digest, horizon=H, slot_minutes=req.slot_minutes, seed=req.seed,
        items=tuple(items), by_id=MappingProxyType({i.id: i for i in items}),
        opening=MappingProxyType(dict(sorted(opening.items()))), codes=MappingProxyType(codes),
        base_status=MappingProxyType(base_status), outages=MappingProxyType(dict(ev.outages)),
        failed=tuple(sorted(failed)), rejected=MappingProxyType(dict(sorted(rejected.items()))),
        refs=MappingProxyType(refs), dependencies=tuple(deps), requirements=tuple(reqs),
        capacity=req.recovery.slot_capacity, weights=MappingProxyType(weights), liquidity_unit=unit,
        config=config, disruptions=disruptions,
        engine_payments=tuple(originals), engine_balances=MappingProxyType(dict(balances)),
        engine_banks=MappingProxyType(dict(banks)), events=ev,
    )
