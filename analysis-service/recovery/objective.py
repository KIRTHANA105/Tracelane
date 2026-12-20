"""The documented objective, evaluated on any schedule (lower is better). Integers only.

For each payment p that can settle (failed and rejected payments are the same for every
strategy, so they are left out), with a = its arrival slot, d = its deadline slot, H = horizon:

  settled in slot s:  W_delay * (s - a)  +  W_lateness * priority * max(0, s - d)
  not settled:        W_unsettled * priority
                      + W_delay * (H - a) + W_lateness * priority * max(0, H - d)

The second line charges an unsettled payment the delay and lateness it would have had if it
settled just after the horizon, so leaving a payment unsettled is never cheaper than settling it
in the last slot (apart from the liquidity term). Payments without a deadline have no lateness.

Liquidity:  W_liquidity * sum over banks of ceil(peak_b / unit)
  peak_b = the largest net debit of bank b along the sequence, max(0, max over prefixes of
  (paid out - received)); unit = ceil(total eligible amount / 1000), at least 1.

This module is independent of the CP-SAT model: R3 checks that the solver's own objective value
equals this evaluation of the schedule it returns.
"""

from __future__ import annotations

from recovery.problem import Item, Problem


def settled_cost(problem: Problem, item: Item, slot: int) -> tuple[int, int]:
    """(delay cost, lateness cost) of settling item in slot."""
    w = problem.weights
    late = max(0, slot - item.deadline_slot) if item.deadline_slot is not None else 0
    return w["delay"] * (slot - item.arrival), w["lateness"] * item.priority * late


def unsettled_cost(problem: Problem, item: Item) -> int:
    delay, late = settled_cost(problem, item, problem.horizon)
    return problem.weights["unsettled"] * item.priority + delay + late


def peaks(problem: Problem, schedule: list[tuple[str, int]]) -> dict[str, int]:
    """Peak net debit of every bank that pays in the problem (0 if it never goes into debit)."""
    net = {b: 0 for b in sorted({i.payer for i in problem.items})}
    peak = dict(net)
    for pid, _ in schedule:
        item = problem.by_id[pid]
        net[item.payer] = net.get(item.payer, 0) + item.amount
        net[item.payee] = net.get(item.payee, 0) - item.amount
        if net[item.payer] > peak.get(item.payer, 0):
            peak[item.payer] = net[item.payer]
    return peak


def evaluate(problem: Problem, schedule: list[tuple[str, int]]) -> dict:
    slot_of = dict(schedule)
    delay = late = unsettled = 0
    for item in problem.items:
        if item.id in slot_of:
            d, lt = settled_cost(problem, item, slot_of[item.id])
            delay, late = delay + d, late + lt
        else:
            unsettled += unsettled_cost(problem, item)
    unit = problem.liquidity_unit
    liquidity = problem.weights["liquidity"] * sum(-(-p // unit) for p in peaks(problem, schedule).values())
    return {"total": delay + late + liquidity + unsettled, "delay_cost": delay, "lateness_cost": late,
            "liquidity_cost": liquidity, "unsettled_cost": unsettled}
