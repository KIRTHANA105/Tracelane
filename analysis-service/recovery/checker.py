"""Independent replay of a schedule against the hard constraints and the requirements.

It shares no code with the CP-SAT model (recovery/cpsat.py) or the heuristics: it reads only the
problem's facts and replays the settlements one by one with integer balances, the way the
settlement executor would. Every strategy's schedule passes through here before it is returned;
a schedule with a violation is never returned as a result.

A schedule is a sequence of (payment_id, slot): the order in which payments settle.

Hard constraints (what the executor or the problem forbids; a violation is a bug):
  known      the payment can settle in this problem (not failed, rejected, or unknown)
  once       each payment settles at most once
  slot       0 <= slot < horizon, and slots never decrease along the sequence
  earliest   not before its arrival slot or the end of its PAYMENT_DELAY
  bank       payer and payee are both ACTIVE in that slot
  liquidity  the payer's balance at that moment covers the amount (balances never go negative)
  dependency a payment settles only after every payment it depends on
  capacity   at most slot_capacity settlements in one slot
Requirements (hard for CP_SAT; the heuristics may not meet them, and then say so):
  required   each required payment settles, by its slot
"""

from __future__ import annotations

from dataclasses import dataclass, field

from recovery.problem import Problem


@dataclass
class Check:
    violations: list[dict] = field(default_factory=list)
    unmet: list[dict] = field(default_factory=list)
    final_balances: dict[str, int] = field(default_factory=dict)
    balance_before: list[int] = field(default_factory=list)  # payer balance before each settlement

    @property
    def ok(self) -> bool:
        return not self.violations


def check(problem: Problem, schedule: list[tuple[str, int]]) -> Check:
    out = Check()
    money = dict(problem.opening)
    settled_at: dict[str, int] = {}  # payment -> index in the sequence
    per_slot: dict[int, int] = {}
    last_slot = 0

    def bad(kind: str, pid: str, message: str) -> None:
        out.violations.append({"kind": kind, "payment_id": pid, "message": message})

    for idx, (pid, slot) in enumerate(schedule):
        item = problem.by_id.get(pid)
        if item is None:
            bad("known", pid, "not a payment that can settle in this problem")
            out.balance_before.append(0)
            continue
        if pid in settled_at:
            bad("once", pid, "settles twice")
        if not isinstance(slot, int) or isinstance(slot, bool) or not 0 <= slot < problem.horizon:
            bad("slot", pid, f"slot {slot} is outside 0..{problem.horizon - 1}")
            out.balance_before.append(money.get(item.payer, 0))
            continue
        if slot < last_slot:
            bad("slot", pid, f"slot {slot} comes after slot {last_slot} in the sequence")
        last_slot = max(last_slot, slot)
        if slot < item.earliest:
            bad("earliest", pid, f"slot {slot} is before its earliest slot {item.earliest}")
        for side, bank in (("payer", item.payer), ("payee", item.payee)):
            if not problem.available(bank, slot):
                bad("bank", pid, f"{side} bank {problem.codes[bank]} is not ACTIVE in slot {slot}")
        for p, r in problem.dependencies:
            if p == pid and r not in settled_at:
                bad("dependency", pid, f"settles before payment {problem.refs.get(r, r)}, which it depends on")
        per_slot[slot] = per_slot.get(slot, 0) + 1
        if problem.capacity is not None and per_slot[slot] > problem.capacity:
            bad("capacity", pid, f"slot {slot} has more than {problem.capacity} settlements")
        out.balance_before.append(money[item.payer])
        if money[item.payer] < item.amount:
            bad("liquidity", pid, f"payer {problem.codes[item.payer]} has {money[item.payer]}, needs {item.amount}")
        money[item.payer] -= item.amount
        money[item.payee] += item.amount
        settled_at[pid] = idx

    slot_of = dict(schedule)
    for r in problem.requirements:
        if r.payment_id not in settled_at:
            out.unmet.append({"payment_id": r.payment_id, "by_slot": r.by, "sources": list(r.sources),
                              "message": "required, but does not settle"})
        elif slot_of[r.payment_id] > r.by:
            out.unmet.append({"payment_id": r.payment_id, "by_slot": r.by, "sources": list(r.sources),
                              "message": f"required by slot {r.by}, settles in slot {slot_of[r.payment_id]}"})
    out.final_balances = money
    return out
