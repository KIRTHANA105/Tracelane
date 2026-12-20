"""Helpers for the Phase 7 tests: random recovery problems and an independent brute force.

The brute force is written from the definition of a schedule (docs/phase7-plan.md): it enumerates
every sequence of settlements with non-decreasing slots, keeps the ones that respect the hard
constraints, and evaluates the documented objective. It never imports the CP-SAT model.
"""

from __future__ import annotations

import dataclasses
import random
from datetime import datetime, timedelta

from recovery import checker, objective
from recovery.config import RecoverRequest
from recovery.problem import Problem, build
from tests.conftest import AS_OF, pay, snap

AS_OF_DT = datetime.fromisoformat(AS_OF)


def request(snapshot: dict, **kw) -> dict:
    body = {"snapshot": snapshot, "seed": 7, "horizon_slots": 3, "slot_minutes": 60}
    body.update(kw)
    return body


def problem_of(body: dict) -> Problem:
    return build(RecoverRequest.model_validate(body))


def deadline(slot: int, minutes: int = 60) -> str:
    """A deadline whose last on-time slot is `slot` (half a slot after it)."""
    return (AS_OF_DT + timedelta(minutes=slot * minutes + minutes // 2)).isoformat()


def random_body(rng: random.Random, n_payments: int, n_banks: int, horizon: int, extras: bool = True,
                disruptions: bool = True, volume: bool = False, max_amount: int = 800) -> dict:
    banks = [f"B{i}" for i in range(n_banks)]
    payments = []
    for i in range(n_payments):
        payer, payee = rng.sample(banks, 2)
        dl = rng.choice([None, None, deadline(rng.randint(-1, horizon))])
        payments.append(pay(f"P{i}", payer, payee, rng.randint(1, max_amount), rng.choice(["QUEUED", "DELAYED"]),
                            rng.randint(1, 5), dl, created=(AS_OF_DT - timedelta(hours=3, minutes=-i)).isoformat()))
    # Mostly enough money for some payments, sometimes none: liquidity should bind, not block everything.
    def money() -> int:
        x = rng.random()
        return 0 if x < 0.1 else rng.randint(0, max_amount) if x < 0.3 else rng.randint(max_amount // 2, 3 * max_amount)

    balances = {b: money() for b in banks}
    s = snap(banks, payments, balances)
    if rng.random() < 0.1:
        s["banks"][rng.randrange(n_banks)]["status"] = "PAUSED"
    body = request(s, seed=rng.randint(0, 10**6), horizon_slots=horizon)
    dis = []
    if disruptions:
        ids = [p["id"] for p in payments]
        rng.shuffle(ids)
        active = [b["id"] for b in s["banks"] if b["status"] == "ACTIVE"]
        if rng.random() < 0.3 and balances[banks[0]] > 0:
            dis.append({"type": "LIQUIDITY_SHOCK", "bank_id": banks[0], "amount_minor": rng.randint(1, balances[banks[0]])})
        if rng.random() < 0.2 and active:
            dis.append({"type": "BANK_OUTAGE", "bank_id": rng.choice(active), "duration_slots": rng.randint(1, horizon)})
        if rng.random() < 0.3 and horizon > 1 and ids:
            dis.append({"type": "PAYMENT_DELAY", "payment_id": ids.pop(), "delay_slots": rng.randint(1, horizon - 1)})
        if rng.random() < 0.2 and ids:
            dis.append({"type": "PAYMENT_FAILURE", "payment_id": ids.pop()})
        if volume and len(active) >= 2 and rng.random() < 0.5:  # the service refuses volume with fewer
            dis.append({"type": "INCREASED_VOLUME", "count": rng.randint(1, 3), "min_amount_minor": 1,
                        "max_amount_minor": max_amount, "spread_slots": horizon})
    body["disruptions"] = dis
    if extras:
        ids = [p["id"] for p in payments]
        rec: dict = {}
        if rng.random() < 0.35 and len(ids) >= 2:
            deps = set()
            for _ in range(rng.randint(1, 3)):
                a, b = rng.sample(ids, 2)
                deps.add((a, b))
            rec["dependencies"] = [{"payment_id": a, "depends_on_payment_id": b} for a, b in sorted(deps)]
        if rng.random() < 0.35:
            req = rng.sample(ids, min(len(ids), rng.randint(1, 2)))
            rec["required"] = [{"payment_id": p, "by_slot": rng.choice([None, None, rng.randrange(horizon)])}
                               for p in sorted(req)]
        if rng.random() < 0.1:
            rec["hard_deadlines"] = True
        if rng.random() < 0.3:
            rec["slot_capacity"] = rng.randint(1, 3)
        body["recovery"] = rec
    return body


def restrict(problem: Problem, keys: set) -> Problem:
    """The same problem with only these requirement, dependency and capacity groups."""
    return dataclasses.replace(
        problem,
        requirements=tuple(r for r in problem.requirements if ("req", r.payment_id) in keys),
        dependencies=tuple(d for d in problem.dependencies if ("dep", *d) in keys),
        capacity=problem.capacity if ("cap",) in keys else None)


def brute(problem: Problem) -> tuple[int | None, list[tuple[str, int]] | None, int]:
    """(best objective, a best schedule, nodes visited); (None, None, n) if no schedule meets
    the requirements."""
    items = problem.items
    H = problem.horizon
    deps: dict[str, set[str]] = {}
    for p, r in problem.dependencies:
        deps.setdefault(p, set()).add(r)
    best: list = [None, None]
    nodes = [0]

    def meets(seq: list[tuple[str, int]]) -> bool:
        slot_of = dict(seq)
        return all(r.payment_id in slot_of and slot_of[r.payment_id] <= r.by for r in problem.requirements)

    def visit(seq, money, last, per_slot, done):
        nodes[0] += 1
        if meets(seq):
            v = objective.evaluate(problem, seq)["total"]
            if best[0] is None or v < best[0]:
                best[0], best[1] = v, list(seq)
        for it in items:
            if it.id in done or not deps.get(it.id, set()) <= done:
                continue
            if money[it.payer] < it.amount:
                continue
            for t in range(max(last, it.earliest), H):
                if not (problem.available(it.payer, t) and problem.available(it.payee, t)):
                    continue
                if problem.capacity is not None and per_slot.get(t, 0) >= problem.capacity:
                    continue
                money[it.payer] -= it.amount
                money[it.payee] += it.amount
                per_slot[t] = per_slot.get(t, 0) + 1
                done.add(it.id)
                seq.append((it.id, t))
                visit(seq, money, t, per_slot, done)
                seq.pop()
                done.discard(it.id)
                per_slot[t] -= 1
                money[it.payer] += it.amount
                money[it.payee] -= it.amount

    visit([], dict(problem.opening), 0, {}, set())
    if best[1] is not None:
        chk = checker.check(problem, best[1])
        assert chk.ok and not chk.unmet, (chk.violations, chk.unmet)
    return best[0], best[1], nodes[0]
