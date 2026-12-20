"""Phase 7 properties on random problems (all data simulated).

R1  all four strategies run on the same problem, and nothing changes it
R1b with no recovery extras, the FIFO, PRIORITY and FEASIBLE_FIRST blocks agree with Phase 6 analyze
R2  every returned schedule passes the independent checker (compare.recover refuses otherwise)
R7  money is exact: no overdraft, final total = opening total
R8  a problem without requirements is never INFEASIBLE (settling nothing is allowed)
R9  recovery code never imports the graph analysis (reachability is not a dependency)
"""

from __future__ import annotations

import ast
import random
from pathlib import Path

import pytest

from app.schemas import SimulateRequest
from recovery import checker, compare, cpsat, heuristics
from recovery.config import RecoverRequest
from recovery.problem import build
from simulation import report
from tests.recovery_support import random_body

RECOVERY_DIR = Path(__file__).resolve().parents[1] / "recovery"


def medium_cases(n: int, seed: int, **kw):
    rng = random.Random(seed)
    for k in range(n):
        yield k, random_body(rng, n_payments=rng.randint(3, 14), n_banks=rng.randint(2, 5),
                             horizon=rng.randint(1, 6), volume=True, **kw)


@pytest.mark.parametrize("chunk", range(6))
def test_every_schedule_passes_the_checker_and_money_is_exact(chunk):
    """R2, R7: 300 random problems (50 per chunk), with every disruption type and every recovery
    option. compare.recover itself raises if any schedule fails the checker; this test checks
    again from the returned bytes."""
    outcomes = set()
    for k, body in medium_cases(50, 5000 + chunk):
        req = RecoverRequest.model_validate(body)
        p = build(req)
        result, _ = compare.recover(req)
        for b in result["strategies"]:
            outcomes.add(b["outcome"])
            if not b["has_schedule"]:
                assert b["schedule"] is None and b["metrics"] is None and b["objective"] is None
                continue
            schedule = [(e["payment_id"], e["slot"]) for e in b["schedule"]]
            chk = checker.check(p, schedule)
            assert chk.ok, (b["strategy"], chk.violations, body)
            assert b["requirements_met"] == (not chk.unmet)
            assert all(v >= 0 for v in chk.final_balances.values())
            assert sum(chk.final_balances.values()) == sum(p.opening.values())
            m = b["metrics"]
            assert m["settled_count"] + m["unsettled_count"] + m["failed_count"] + m["rejected_count"] == \
                m["payments_total"]
    assert {"COMPLETED", "OPTIMAL"} <= outcomes


def test_all_four_strategies_see_the_same_unchanged_problem(monkeypatch):
    """R1: one Problem object reaches every strategy, and it is equal before and after."""
    seen = []
    real_h, real_s = heuristics.run, cpsat.solve
    monkeypatch.setattr(heuristics, "run", lambda p, s: (seen.append((s, id(p), repr(p))), real_h(p, s))[1])
    monkeypatch.setattr(cpsat, "solve", lambda p, *a: (seen.append(("CP_SAT", id(p), repr(p))), real_s(p, *a))[1])
    for _, body in medium_cases(15, 6000):
        seen.clear()
        req = RecoverRequest.model_validate(body)
        result, _ = compare.recover(req)
        assert [s for s, _, _ in seen] == ["FIFO", "PRIORITY", "FEASIBLE_FIRST", "CP_SAT"]
        assert len({i for _, i, _ in seen}) == 1 and len({r for _, _, r in seen}) == 1
        assert build(req).sha256 == result["problem"]["sha256"]
        assert repr(build(req)) == seen[0][2]  # what they saw is what the request means


def test_the_problem_hash_covers_everything_that_defines_the_problem():
    rng = random.Random(6100)
    body = random_body(rng, 6, 3, 4, extras=False, disruptions=False)
    base = build(RecoverRequest.model_validate(body)).sha256
    changes = [
        {"seed": body["seed"] + 1}, {"horizon_slots": 5}, {"slot_minutes": 30},
        {"disruptions": [{"type": "PAYMENT_FAILURE", "payment_id": "P0"}]},
        {"recovery": {"slot_capacity": 2}}, {"recovery": {"hard_deadlines": True}},
        {"recovery": {"required": [{"payment_id": "P0"}]}},
        {"settings": {"weights": {"delay": 2}}},
    ]
    for c in changes:
        assert build(RecoverRequest.model_validate(body | c)).sha256 != base, c
    # The solver budget is not part of the problem: the same problem, solved with less effort.
    assert build(RecoverRequest.model_validate(body | {"settings": {"deterministic_budget_milli": 100}})).sha256 == base


def test_heuristic_blocks_agree_with_phase6_analyze():
    """R1b: without dependencies or capacity, the three heuristics settle exactly what
    /v1/simulate's disrupted run settles, with the same counts and delays."""
    compared = 0
    for _, body in medium_cases(60, 7000, extras=False):
        result, _ = compare.recover(RecoverRequest.model_validate(body))
        for b in result["strategies"][:3]:
            sim = report.analyze(SimulateRequest.model_validate(
                {k: body[k] for k in ("snapshot", "seed", "horizon_slots", "slot_minutes", "disruptions")}
                | {"strategy": b["strategy"]}))["disrupted"]
            settled = [(a["payment_id"], a["slot"]) for a in sim["attempts"] if a["result"] == "SETTLED"]
            assert [(e["payment_id"], e["slot"]) for e in b["schedule"]] == settled
            mine, theirs = b["metrics"], sim["metrics"]
            for key in ("payments_total", "settled_count", "unsettled_count", "failed_count", "rejected_count",
                        "settled_amount_minor", "unsettled_amount_minor", "completion_basis_points",
                        "total_delay_slots", "max_delay_slots"):
                assert mine[key] == theirs[key], (key, b["strategy"])
            compared += 1
    assert compared == 180


def test_without_requirements_the_optimizer_is_never_infeasible():
    """R8."""
    for _, body in medium_cases(60, 8000):
        body.get("recovery", {}).pop("required", None)
        body.get("recovery", {}).pop("hard_deadlines", None)
        result, _ = compare.recover(RecoverRequest.model_validate(body))
        assert result["strategies"][3]["outcome"] in ("OPTIMAL", "FEASIBLE"), body


def test_recovery_code_does_not_use_graph_reachability():
    """R9: dependencies come only from the request; the recovery package never imports graph/."""
    for f in sorted(RECOVERY_DIR.glob("*.py")):
        tree = ast.parse(f.read_text(encoding="utf-8"))
        for node in ast.walk(tree):
            names = []
            if isinstance(node, ast.Import):
                names = [a.name for a in node.names]
            elif isinstance(node, ast.ImportFrom):
                names = [node.module or ""]
            for n in names:
                assert not n.startswith(("graph", "networkx")), f"{f.name} imports {n}"


def test_feasible_first_in_analyze_is_deterministic_and_counts_like_the_others():
    for _, body in medium_cases(20, 9000, extras=False):
        req = {k: body[k] for k in ("snapshot", "seed", "horizon_slots", "slot_minutes", "disruptions")}
        a = report.analyze(SimulateRequest.model_validate(req | {"strategy": "FEASIBLE_FIRST"}))
        b = report.analyze(SimulateRequest.model_validate(req | {"strategy": "FEASIBLE_FIRST"}))
        assert a == b
        m = a["disrupted"]["metrics"]
        assert m["settled_count"] + m["unsettled_count"] + m["failed_count"] + m["rejected_count"] == \
            m["payments_total"]
