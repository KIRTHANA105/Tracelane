"""R3 and R5: the CP-SAT model against an independent brute force on tiny instances.

R3  the optimizer's objective equals the brute-force optimum, and it reports OPTIMAL
R3b the solver's objective equals the documented objective evaluated on its schedule
R3c an OPTIMAL objective is never worse than a heuristic that meets the requirements
R5  INFEASIBLE exactly when the brute force finds no schedule; never a schedule; the conflict is
    infeasible on its own, minimal when it says so, and each relaxation is what the brute force says
All data is simulated.
"""

from __future__ import annotations

import random

import pytest

from recovery import checker, compare, cpsat, explain, objective
from recovery.config import RecoverRequest
from tests.recovery_support import brute, problem_of, random_body, restrict

BUDGET, WALL = 60.0, 15


def tiny_cases(n: int, seed: int):
    rng = random.Random(seed)
    for k in range(n):
        yield k, random_body(rng, n_payments=rng.choice([3, 4, 5, 5, 6, 6]), n_banks=rng.randint(2, 4),
                             horizon=rng.choice([1, 2, 3, 3]), extras=True, disruptions=True)


@pytest.mark.parametrize("chunk", range(8))
def test_objective_equals_brute_force_optimum(chunk):
    """R3, R3b, R5 (status): 400 tiny instances, 50 per chunk."""
    seen = {"OPTIMAL": 0, "INFEASIBLE": 0}
    rich, nodes = 0, []
    for k, body in tiny_cases(50, 1000 + chunk):
        p = problem_of(body)
        best, sched, n = brute(p)
        nodes.append(n)
        rich += bool(sched) and len(sched) >= 3
        res = cpsat.solve(p, BUDGET, cpsat.Deadline(WALL))
        ctx = f"chunk {chunk} case {k}: {body}"
        if best is None:
            assert res.status == "INFEASIBLE", ctx
            assert res.schedule is None and res.objective is None, ctx
        else:
            assert res.status == "OPTIMAL", ctx
            assert res.objective == best, f"cp {res.objective} brute {best} {sched}; {ctx}"
            chk = checker.check(p, res.schedule)
            assert chk.ok and not chk.unmet, ctx
            assert objective.evaluate(p, res.schedule)["total"] == res.objective, ctx  # R3b
        seen[res.status] += 1
    # The generator must exercise both outcomes and real choices, or the test proves less than it claims.
    assert seen["OPTIMAL"] >= 30 and seen["INFEASIBLE"] >= 3, seen
    assert rich >= 12, f"only {rich} optimal schedules settle 3 or more payments"
    big = sum(n >= 100 for n in nodes)
    assert big >= 10, f"only {big} of 50 instances have 100 or more valid partial schedules"


@pytest.mark.parametrize("chunk", range(3))
def test_optimal_never_worse_than_a_heuristic_meeting_the_requirements(chunk):
    """R3c, and its contrapositive for R5: if CP_SAT proves INFEASIBLE, no heuristic can meet the
    requirements (its schedule would be a feasible one)."""
    for k, body in tiny_cases(40, 2000 + chunk):
        result, _ = compare.recover(RecoverRequest.model_validate(body))
        blocks = {b["strategy"]: b for b in result["strategies"]}
        cp = blocks["CP_SAT"]
        for name in ("FIFO", "PRIORITY", "FEASIBLE_FIRST"):
            h = blocks[name]
            if cp["outcome"] == "OPTIMAL" and h["requirements_met"]:
                assert cp["objective"]["total"] <= h["objective"]["total"], (name, k, body)
            if cp["outcome"] == "INFEASIBLE":
                assert h["requirements_met"] is False, (name, k, body)


def infeasible_cases(n: int, seed: int):
    rng = random.Random(seed)
    found = 0
    while found < n:
        body = random_body(rng, n_payments=rng.randint(2, 5), n_banks=rng.randint(2, 3), horizon=rng.randint(1, 3))
        body.setdefault("recovery", {})
        if not body["recovery"].get("required"):
            ids = [p["id"] for p in body["snapshot"]["payments"]]
            body["recovery"]["required"] = [{"payment_id": i, "by_slot": 0} for i in sorted(rng.sample(ids, 2))]
        p = problem_of(body)
        if brute(p)[0] is None:
            found += 1
            yield body, p


def test_infeasible_explanations_are_true():
    """R5: 60 infeasible tiny instances."""
    minimal_seen = 0
    for body, p in infeasible_cases(60, 3000):
        result, _ = compare.recover(RecoverRequest.model_validate(body))
        cp = result["strategies"][3]
        assert cp["outcome"] == "INFEASIBLE" and cp["schedule"] is None and cp["metrics"] is None
        assert cp["objective"] is None and cp["has_schedule"] is False
        ex = cp["explanation"]
        assert ex["summary"] and (ex["static_findings"] or ex["conflict"]), body
        keys = {tuple(c["group"].split(":")) for c in ex["conflict"]}
        all_keys = set(cpsat.constraint_keys(p))
        assert keys <= all_keys, body
        if keys:
            assert brute(restrict(p, keys))[0] is None, ("conflict alone is feasible", body)
        if ex["conflict_minimal"]:
            minimal_seen += 1
            for k in keys:
                assert brute(restrict(p, keys - {k}))[0] is not None, ("conflict not minimal", k, body)
        for rel in ex["relaxations"]:
            k = tuple(rel["group"].split(":"))
            feasible = brute(restrict(p, all_keys - {k}))[0] is not None
            assert rel["feasible_without_it"] is feasible, (rel, body)
    assert minimal_seen >= 30


def test_static_findings_are_each_a_proof():
    """Every static finding names a requirement that cannot be met even alone (brute force)."""
    checked = 0
    for body, p in infeasible_cases(60, 4000):
        for f in explain.static_findings(p):
            if f["kind"].startswith("REQUIRED_") and f["kind"] != "REQUIRED_DEPENDS_ON_IMPOSSIBLE":
                alone = restrict(p, {("req", f["payment_ids"][0])})
                assert brute(alone)[0] is None, (f, body)
                checked += 1
    assert checked >= 10
