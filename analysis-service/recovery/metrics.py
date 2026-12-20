"""The comparison metrics of one strategy, computed from its replayed schedule (never from solver
variables). Definitions (also in docs/api.md):

  payments_total             payments in the problem: those that can settle, plus the ones the
                             scenario failed and the generated ones rejected on arrival
  settled_count              payments the schedule settles
  unsettled_count            payments that could settle but are still waiting at the horizon
  failed_count, rejected_count
                             settled + unsettled + failed + rejected = payments_total
  completion_basis_points    settled * 10000 // payments_total (10000 = 100%)
  total_delay_slots          sum over settled payments of (settled slot - arrival slot)
  average_delay_milli_slots  total_delay_slots * 1000 // settled_count (null if nothing settles)
  max_delay_slots            largest delay of a settled payment (null if nothing settles)
                             Unsettled payments have no delay: they are counted, never averaged as 0.
  peak_liquidity_requirement_minor
                             sum over banks of the bank's peak net debit along the sequence: the
                             least money the banks together must hold at the start for this exact
                             sequence (per bank in peak_liquidity_by_bank)
  priority_weighted_lateness sum over settled payments with a deadline of priority * slots late
  late_settled_count         settled payments with lateness > 0
  unsettled_past_deadline_count
                             unsettled payments whose deadline slot is inside the horizon
  recovery_slots             last settlement slot + 1 (null if nothing settles); recovery_minutes
                             is that times slot_minutes
The optimizer's wall-clock runtime is not here: it is machine-dependent and is reported outside
the deterministic result (see compare.py).
"""

from __future__ import annotations

from recovery.objective import peaks
from recovery.problem import Problem


def compute(problem: Problem, schedule: list[tuple[str, int]]) -> dict:
    total = len(problem.items) + len(problem.failed) + len(problem.rejected)
    settled = len(schedule)
    delays, lateness, late_count = [], 0, 0
    slot_of = dict(schedule)
    for pid, slot in schedule:
        item = problem.by_id[pid]
        delays.append(slot - item.arrival)
        if item.deadline_slot is not None and slot > item.deadline_slot:
            lateness += item.priority * (slot - item.deadline_slot)
            late_count += 1
    unsettled = [i for i in problem.items if i.id not in slot_of]
    peak = peaks(problem, schedule)
    return {
        "payments_total": total,
        "settled_count": settled,
        "unsettled_count": len(unsettled),
        "failed_count": len(problem.failed),
        "rejected_count": len(problem.rejected),
        "settled_amount_minor": sum(problem.by_id[pid].amount for pid, _ in schedule),
        "unsettled_amount_minor": sum(i.amount for i in unsettled),
        "completion_basis_points": settled * 10_000 // total if total else None,
        "total_delay_slots": sum(delays),
        "average_delay_milli_slots": sum(delays) * 1000 // settled if settled else None,
        "max_delay_slots": max(delays) if delays else None,
        "peak_liquidity_requirement_minor": sum(peak.values()),
        "peak_liquidity_by_bank": [{"bank_id": b, "peak_minor": v} for b, v in sorted(peak.items())],
        "priority_weighted_lateness": lateness,
        "late_settled_count": late_count,
        "unsettled_past_deadline_count": sum(1 for i in unsettled
                                             if i.deadline_slot is not None and i.deadline_slot < problem.horizon),
        "recovery_slots": schedule[-1][1] + 1 if schedule else None,
        "recovery_minutes": (schedule[-1][1] + 1) * problem.slot_minutes if schedule else None,
    }
