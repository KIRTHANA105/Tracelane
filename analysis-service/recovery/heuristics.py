"""FIFO, PRIORITY and FEASIBLE_FIRST on the recovery problem, through the Phase 6 engine.

They see exactly the engine inputs the problem was built from (the disrupted timeline) plus the
declared dependencies and the slot capacity, which the engine enforces through its Gate. They do
not try to meet the requirements; the checker reports whether they happen to.
"""

from __future__ import annotations

from dataclasses import dataclass

from recovery.problem import Problem
from simulation import engine
from simulation.engine import SETTLED, WAITING

HEURISTICS = ("FIFO", "PRIORITY", "FEASIBLE_FIRST")


@dataclass(frozen=True)
class HeuristicRun:
    strategy: str
    schedule: list[tuple[str, int]]  # settlements in order: (payment_id, slot)
    unsettled_reasons: dict[str, str | None]  # waiting payment -> its last reason
    attempts: int


def run(problem: Problem, strategy: str) -> HeuristicRun:
    if strategy not in HEURISTICS:
        raise ValueError(f"not a heuristic: {strategy}")
    budget = engine.Budget(engine.MAX_ATTEMPTS)
    r = engine.simulate(list(problem.engine_payments), dict(problem.engine_balances), dict(problem.engine_banks),
                        problem.events, strategy, problem.horizon, budget, gate=problem.gate())
    schedule = [(a.payment_id, a.slot) for a in r.attempts if a.result == SETTLED]
    reasons = {pid: st.reason for pid, st in sorted(r.states.items()) if st.status in WAITING}
    return HeuristicRun(strategy, schedule, reasons, len(r.attempts))
