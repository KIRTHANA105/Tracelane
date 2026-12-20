"""R6: the optimizer is not guaranteed to win, and the result says so (all data simulated).

tests/fixtures/optimizer_not_best.json holds two seeded problems found by searching random networks of
36 payments with a deterministic budget of 20 milli-units (the search script is described in
docs/phase7-plan.md). They stay reproducible because the solver is deterministic for the same OR-Tools
version; if an upgrade changes them, this test fails and says which case moved.
"""

from __future__ import annotations

import json
from pathlib import Path

import pytest

from recovery import compare
from recovery.config import RecoverRequest

FIXTURES = json.loads((Path(__file__).parent / "fixtures" / "optimizer_not_best.json").read_text())


def run(name: str) -> dict:
    result, _ = compare.recover(RecoverRequest.model_validate(FIXTURES[name]))
    return result


def test_budget_stopped_optimizer_loses_on_the_objective():
    r = run("LOWER_OBJECTIVE")
    cp = r["strategies"][3]
    assert cp["outcome"] == "FEASIBLE" and cp["has_schedule"]
    assert cp["solver"]["gap"] > 0 and cp["solver"]["objective_bound"] < cp["objective"]["total"]
    cmp = r["comparison"]
    assert not cmp["optimizer_is_best"] and "CP_SAT" not in cmp["best_by_objective"]["strategies"]
    lower = next(c for c in cmp["optimizer_not_best"] if c["kind"] == "LOWER_OBJECTIVE")
    for b in lower["better"]:
        assert b["objective_total"] < cp["objective"]["total"]
        block = next(x for x in r["strategies"] if x["strategy"] == b["strategy"])
        assert block["requirements_met"] and block["objective"]["total"] == b["objective_total"]
    assert any(n["kind"] == "NOT_PROVEN_OPTIMAL" for n in cmp["optimizer_notes"])
    # The best is computed from the blocks, not assumed.
    eligible = [x["objective"]["total"] for x in r["strategies"] if x["has_schedule"] and x["requirements_met"]]
    assert cmp["best_by_objective"]["objective_total"] == min(eligible)


def test_budget_stopped_optimizer_with_no_schedule():
    r = run("NO_SCHEDULE")
    cp = r["strategies"][3]
    assert cp["outcome"] == "NO_SOLUTION_FOUND"
    assert cp["schedule"] is None and cp["objective"] is None and cp["explanation"] is None
    assert r["comparison"]["optimizer_not_best"][0]["kind"] == "NO_SCHEDULE"
    assert r["comparison"]["best_by_objective"] is not None  # the heuristics still have schedules


@pytest.mark.parametrize("name", ["LOWER_OBJECTIVE", "NO_SCHEDULE"])
def test_with_the_default_budget_the_same_problem_is_solved(name):
    """The same problem with the default budget: the loss above is the budget's, not the model's."""
    body = {k: v for k, v in FIXTURES[name].items() if k != "settings"}
    cp = compare.recover(RecoverRequest.model_validate(body))[0]["strategies"][3]
    assert cp["outcome"] in ("OPTIMAL", "FEASIBLE") and cp["has_schedule"]
