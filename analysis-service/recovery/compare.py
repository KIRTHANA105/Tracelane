"""Run FIFO, PRIORITY, FEASIBLE_FIRST and CP_SAT on one recovery problem and compare them.

Every schedule is replayed by the independent checker before anything is returned: a hard-
constraint violation, a CP_SAT schedule that misses a requirement, or a solver objective that
differs from the documented objective is an internal error, never a result.

The result is deterministic for the same request (same bytes). Wall-clock times are returned
next to it in `timing`, outside the bytes that are hashed and stored.
"""

from __future__ import annotations

import time

from recovery import checker, cpsat, explain, heuristics, metrics, objective
from recovery.config import RecoverRequest
from recovery.problem import Problem, build

ENGINE_VERSION = f"rec-1+ortools-{cpsat.ORTOOLS_VERSION}"
LABEL = "SIMULATED_RECOVERY_PLAN"
DISCLAIMER = ("Simulated recovery plans for this snapshot, scenario and settings only. Not a prediction about any "
              "real payment system. The optimizer minimizes the documented objective within its budget; it is not "
              "guaranteed to be the best on every metric, and it may stop at its limit or find no schedule.")
STRATEGIES = ("FIFO", "PRIORITY", "FEASIBLE_FIRST", "CP_SAT")

# Comparison metrics and which direction is better. Null values (nothing settled) are not compared.
METRIC_DIRECTIONS = (
    ("settled_count", "higher"), ("unsettled_count", "lower"), ("completion_basis_points", "higher"),
    ("average_delay_milli_slots", "lower"), ("max_delay_slots", "lower"),
    ("peak_liquidity_requirement_minor", "lower"), ("priority_weighted_lateness", "lower"),
    ("recovery_slots", "lower"),
)


class ScheduleCheckFailed(RuntimeError):
    """A strategy produced a schedule the checker rejects: a bug, reported as a 500, never returned."""


def _schedule_block(problem: Problem, schedule: list[tuple[str, int]], chk: checker.Check) -> list[dict]:
    out = []
    for n, (pid, slot) in enumerate(schedule):
        it = problem.by_id[pid]
        out.append({"seq": n + 1, "payment_id": pid, "external_ref": it.ref, "slot": slot,
                    "earliest_slot": it.earliest, "delay_slots": slot - it.arrival,
                    "late_slots": max(0, slot - it.deadline_slot) if it.deadline_slot is not None else 0,
                    "payer_balance_before_minor": chk.balance_before[n]})
    return out


def _evaluated(problem: Problem, strategy: str, schedule: list[tuple[str, int]]) -> tuple[checker.Check, dict]:
    chk = checker.check(problem, schedule)
    if not chk.ok:
        raise ScheduleCheckFailed(f"{strategy} schedule breaks hard constraints: {chk.violations[:3]}")
    return chk, objective.evaluate(problem, schedule)


def _heuristic(problem: Problem, strategy: str) -> tuple[dict, int]:
    t0 = time.perf_counter()
    run = heuristics.run(problem, strategy)
    chk, obj = _evaluated(problem, strategy, run.schedule)
    ms = int((time.perf_counter() - t0) * 1000)
    return {
        "strategy": strategy, "outcome": "COMPLETED", "has_schedule": True,
        "requirements_met": not chk.unmet, "unmet_requirements": chk.unmet,
        "objective": obj, "metrics": metrics.compute(problem, run.schedule),
        "schedule": _schedule_block(problem, run.schedule, chk),
        "unsettled": [{"payment_id": pid, "reason": reason} for pid, reason in run.unsettled_reasons.items()],
        "solver": None, "explanation": None, "reproducible": True,
    }, ms


def _optimizer(problem: Problem, req: RecoverRequest) -> tuple[dict, dict]:
    s = req.settings
    budget = s.deterministic_budget_milli / 1000
    deadline = cpsat.Deadline(s.max_wall_seconds)
    res = cpsat.solve(problem, budget, deadline)
    solver = {"status": res.status, "ortools_version": cpsat.ORTOOLS_VERSION, "num_workers": 1,
              "random_seed": problem.seed % (2**31 - 1), "deterministic_budget_milli": s.deterministic_budget_milli,
              "max_wall_seconds": s.max_wall_seconds, "objective": None, "solver_reported_objective": None,
              "objective_bound": res.bound, "gap": None, **res.stats}
    timing = {"CP_SAT": res.wall_ms}
    block = {"strategy": "CP_SAT", "outcome": res.status, "has_schedule": res.schedule is not None,
             "requirements_met": None, "unmet_requirements": [], "objective": None, "metrics": None,
             "schedule": None, "unsettled": None, "solver": solver, "explanation": None,
             "reproducible": res.reproducible}
    if res.schedule is not None:
        chk, obj = _evaluated(problem, "CP_SAT", res.schedule)
        if chk.unmet:
            raise ScheduleCheckFailed(f"CP_SAT schedule misses requirements: {chk.unmet[:3]}")
        # The solver's peak and liquidity-unit variables are only bounded from below, so they are exact at an
        # optimum but may carry slack in a solution stopped on the budget: there the solver's value can be
        # higher than the schedule's true cost. The documented objective of the schedule is what is reported.
        if obj["total"] > res.objective or (res.status == "OPTIMAL" and obj["total"] != res.objective):
            raise ScheduleCheckFailed(f"CP_SAT objective {res.objective} ({res.status}) does not match the "
                                      f"evaluation {obj['total']}")
        solver.update(objective=obj["total"], solver_reported_objective=res.objective,
                      gap=obj["total"] - res.bound)
        settled = {pid for pid, _ in res.schedule}
        block.update(requirements_met=True, objective=obj, metrics=metrics.compute(problem, res.schedule),
                     schedule=_schedule_block(problem, res.schedule, chk),
                     unsettled=[{"payment_id": it.id, "reason": "NOT_SCHEDULED: the optimizer's schedule leaves "
                                 "this payment unsettled"} for it in problem.items if it.id not in settled])
    elif res.status == "INFEASIBLE":
        t0 = time.perf_counter()
        block["explanation"] = explain.explain(problem, budget, deadline)
        block["reproducible"] = res.reproducible and block["explanation"]["reproducible"]
        timing["CP_SAT_explanation"] = int((time.perf_counter() - t0) * 1000)
    return block, timing


def comparison(blocks: list[dict]) -> dict:
    """Computed only from the four blocks."""
    rows = [{"strategy": b["strategy"], "outcome": b["outcome"],
             "objective_total": b["objective"]["total"] if b["objective"] else None,
             "requirements_met": b["requirements_met"],
             "eligible_for_best": bool(b["has_schedule"] and b["requirements_met"])} for b in blocks]
    eligible = [r for r in rows if r["eligible_for_best"]]
    best = None
    if eligible:
        low = min(r["objective_total"] for r in eligible)
        best = {"objective_total": low, "strategies": [r["strategy"] for r in eligible if r["objective_total"] == low]}

    cp = next(b for b in blocks if b["strategy"] == "CP_SAT")
    cp_row = next(r for r in rows if r["strategy"] == "CP_SAT")
    not_best: list[dict] = []
    if not cp["has_schedule"]:
        not_best.append({"kind": "NO_SCHEDULE", "message": f"The optimizer returned no schedule ({cp['outcome']})."})
    else:
        better = [r for r in eligible if r["strategy"] != "CP_SAT" and r["objective_total"] < cp_row["objective_total"]]
        if better:
            not_best.append({"kind": "LOWER_OBJECTIVE", "message": "Another strategy reached a lower objective than "
                             "the optimizer within its budget.", "optimizer_objective": cp_row["objective_total"],
                             "better": [{"strategy": r["strategy"], "objective_total": r["objective_total"]}
                                        for r in better]})
        for name, direction in METRIC_DIRECTIONS:
            mine = cp["metrics"][name]
            if mine is None:
                continue
            wins = []
            for b in blocks:
                if b["strategy"] == "CP_SAT" or not b["has_schedule"] or b["metrics"][name] is None:
                    continue
                v = b["metrics"][name]
                if (v > mine) if direction == "higher" else (v < mine):
                    wins.append({"strategy": b["strategy"], "value": v})
            if wins:
                not_best.append({"kind": "WORSE_ON_METRIC", "metric": name, "better_is": direction,
                                 "optimizer_value": mine, "better": wins})
    notes = []
    if cp["outcome"] == "FEASIBLE":
        notes.append({"kind": "NOT_PROVEN_OPTIMAL", "message": "The optimizer stopped at its budget; its objective "
                      "is not proven optimal.", "objective": cp["solver"]["objective"],
                      "bound": cp["solver"]["objective_bound"], "gap": cp["solver"]["gap"]})
    if not cp["reproducible"]:
        notes.append({"kind": "WALL_CLOCK_LIMIT", "message": "The wall-clock safety ceiling stopped the optimizer "
                      "before its deterministic budget: this result depends on machine speed and may not replay."})
    return {"rows": rows, "best_by_objective": best,
            "optimizer_is_best": bool(best and "CP_SAT" in best["strategies"]),
            "optimizer_not_best": not_best, "optimizer_notes": notes}


def recover(req: RecoverRequest) -> tuple[dict, dict]:
    """(result, timing). result is deterministic; timing holds wall-clock milliseconds."""
    problem = build(req)
    blocks, timing = [], {}
    for strategy in ("FIFO", "PRIORITY", "FEASIBLE_FIRST"):
        block, ms = _heuristic(problem, strategy)
        blocks.append(block)
        timing[strategy] = ms
    block, cp_timing = _optimizer(problem, req)
    blocks.append(block)
    timing.update(cp_timing)
    w = problem.weights
    result = {
        "engine_version": ENGINE_VERSION,
        "label": LABEL,
        "disclaimer": DISCLAIMER,
        "problem": {
            "sha256": problem.sha256, "snapshot_sha256": problem.snapshot_sha256, "seed": problem.seed,
            "horizon_slots": problem.horizon, "slot_minutes": problem.slot_minutes,
            "as_of": req.snapshot.as_of.isoformat(), "currency": req.snapshot.currency,
            "payment_count": len(problem.items) + len(problem.failed) + len(problem.rejected),
            "eligible_count": len(problem.items), "failed_payment_ids": list(problem.failed),
            "rejected_payment_ids": list(problem.rejected),
            "disruptions": problem.disruptions, "recovery": problem.config,
            "requirements": [{"payment_id": r.payment_id, "by_slot": r.by, "sources": list(r.sources)}
                             for r in problem.requirements],
            "weights": dict(w), "liquidity_unit_minor": problem.liquidity_unit,
        },
        "strategies": blocks,
        "comparison": comparison(blocks),
    }
    return result, {"wall_ms": timing, "note": "Machine-dependent; not part of the deterministic result."}
