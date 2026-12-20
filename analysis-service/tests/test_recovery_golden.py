"""Hand-worked Phase 7 examples. Every expected number is computed by hand in the comments.
Default weights: delay 1, lateness 10, liquidity 1, unsettled 1000. All data is simulated."""

from __future__ import annotations

from recovery import checker, compare, explain, heuristics, metrics, objective
from recovery.config import RecoverRequest
from simulation.engine import Payment, feasible_first_key
from tests.conftest import pay, snap
from tests.recovery_support import deadline, problem_of, request


def run(body: dict) -> dict:
    result, _ = compare.recover(RecoverRequest.model_validate(body))
    return {"result": result, **{b["strategy"]: b for b in result["strategies"]}}


def seq(block: dict) -> list[tuple[str, int]]:
    return [(e["payment_id"], e["slot"]) for e in block["schedule"]]


# ---------- objective and metrics ----------

def two_bank_body() -> dict:
    # A has 100, B has 0. P1 A->B 100, priority 3, on time only in slot 0. P2 B->A 50, priority 1.
    s = snap(["A", "B"], [pay("P1", "A", "B", 100, priority=3, deadline=deadline(0)),
                          pay("P2", "B", "A", 50, priority=1)], {"A": 100})
    return request(s, horizon_slots=3)


def test_objective_by_hand():
    p = problem_of(two_bank_body())
    assert p.liquidity_unit == 1  # ceil(150 / 1000)
    # Both in slot 0: no delay, no lateness. A's net debit peaks at 100 after P1; B is never in debit
    # (it receives 100 before paying 50). Liquidity 100 units of 1.
    assert objective.evaluate(p, [("P1", 0), ("P2", 0)]) == {
        "total": 100, "delay_cost": 0, "lateness_cost": 0, "liquidity_cost": 100, "unsettled_cost": 0}
    # Both in slot 1: delay 1 + 1; P1 one slot late: 10 * 3 * 1 = 30; liquidity 100.
    assert objective.evaluate(p, [("P1", 1), ("P2", 1)])["total"] == 132
    # Only P1: P2 unsettled = 1000 * 1 + delay as if settled at slot 3 (3 - 0) = 1003; plus 100.
    assert objective.evaluate(p, [("P1", 0)])["total"] == 1103
    # Nothing: P1 = 1000 * 3 + 3 + 10 * 3 * (3 - 0) = 3093; P2 = 1003.
    assert objective.evaluate(p, [])["total"] == 4096


def test_unsettled_is_never_cheaper_than_the_last_slot():
    p = problem_of(two_bank_body())
    for item in p.items:
        d, lt = objective.settled_cost(p, item, p.horizon - 1)
        assert objective.unsettled_cost(p, item) > d + lt


def test_metrics_by_hand():
    p = problem_of(two_bank_body())
    m = metrics.compute(p, [("P1", 0), ("P2", 0)])
    assert m["payments_total"] == 2 and m["settled_count"] == 2 and m["unsettled_count"] == 0
    assert m["completion_basis_points"] == 10_000
    assert (m["total_delay_slots"], m["average_delay_milli_slots"], m["max_delay_slots"]) == (0, 0, 0)
    assert m["peak_liquidity_requirement_minor"] == 100
    assert m["peak_liquidity_by_bank"] == [{"bank_id": "A", "peak_minor": 100}, {"bank_id": "B", "peak_minor": 0}]
    assert (m["recovery_slots"], m["recovery_minutes"]) == (1, 60)
    m = metrics.compute(p, [("P1", 2)])
    # P1 two slots late at priority 3 = 6; P2 unsettled, no deadline: not past a deadline.
    assert m["priority_weighted_lateness"] == 6 and m["late_settled_count"] == 1
    assert m["unsettled_count"] == 1 and m["unsettled_past_deadline_count"] == 0
    assert m["average_delay_milli_slots"] == 2000 and m["completion_basis_points"] == 5000
    assert metrics.compute(p, [])["average_delay_milli_slots"] is None  # never averaged as 0


def test_all_four_agree_when_the_answer_is_obvious():
    r = run(two_bank_body())
    for name in compare.STRATEGIES:
        assert seq(r[name]) == [("P1", 0), ("P2", 0)], name
        assert r[name]["objective"]["total"] == 100
    assert r["CP_SAT"]["outcome"] == "OPTIMAL"
    cmp = r["result"]["comparison"]
    assert cmp["best_by_objective"] == {"objective_total": 100, "strategies": list(compare.STRATEGIES)}
    assert cmp["optimizer_is_best"] and cmp["optimizer_not_best"] == []


# ---------- FEASIBLE_FIRST ----------

def due_vs_priority_body() -> dict:
    # A has 100. X: A->B 100, priority 5. Y: A->C 60, priority 1, due in slot 0. Only one can settle.
    s = snap(["A", "B", "C"], [pay("X", "A", "B", 100, priority=5), pay("Y", "A", "C", 60, priority=1,
                                                                          deadline=deadline(0))], {"A": 100})
    return request(s, horizon_slots=2)


def test_feasible_first_puts_due_payments_first_and_can_lose_for_it():
    r = run(due_vs_priority_body())
    assert seq(r["PRIORITY"]) == [("X", 0)]  # priority 5 first
    assert seq(r["FEASIBLE_FIRST"]) == [("Y", 0)]  # Y's deadline slot is reached: it goes first
    # PRIORITY: Y unsettled = 1000 + (2 - 0) + 10 * 1 * (2 - 0) = 1022; liquidity: A peaks at 100 -> 1122.
    # FEASIBLE_FIRST: X unsettled = 5000 + 2 = 5002; A peaks at 60 -> 5062.
    assert r["PRIORITY"]["objective"]["total"] == 1122
    assert r["FEASIBLE_FIRST"]["objective"]["total"] == 5062
    assert r["CP_SAT"]["objective"]["total"] == 1122 and r["CP_SAT"]["outcome"] == "OPTIMAL"
    cmp = r["result"]["comparison"]
    assert cmp["best_by_objective"]["strategies"] == ["FIFO", "PRIORITY", "CP_SAT"]
    # The optimizer is best by objective, but FEASIBLE_FIRST needs less liquidity (60 < 100): reported.
    worse = [c for c in cmp["optimizer_not_best"] if c["kind"] == "WORSE_ON_METRIC"]
    assert {"kind": "WORSE_ON_METRIC", "metric": "peak_liquidity_requirement_minor", "better_is": "lower",
            "optimizer_value": 100, "better": [{"strategy": "FEASIBLE_FIRST", "value": 60}]} in worse


def test_feasible_first_prefers_the_payment_that_unblocks_more():
    # A has 100. P1 A->C 50 and P2 A->B 50 tie on the first three criteria. B waits to pay P3 B->D 50
    # and has nothing: settling P2 first unblocks P3 (1), P1 unblocks nothing (0). Then P1 and P3 tie
    # on everything up to amount, and arrival order (id) decides.
    s = snap(["A", "B", "C", "D"], [pay("P1", "A", "C", 50), pay("P2", "A", "B", 50), pay("P3", "B", "D", 50)],
             {"A": 100})
    r = run(request(s))
    assert seq(r["FEASIBLE_FIRST"]) == [("P2", 0), ("P1", 0), ("P3", 0)]
    assert seq(r["FIFO"]) == [("P1", 0), ("P2", 0), ("P3", 0)]


def test_feasible_first_key_order():
    def p(pid, prio, dl, amount=10):
        return Payment(pid, pid, "A", "B", amount, prio, None, (0, 0, pid), "QUEUED", deadline_slot=dl)
    at_slot_2 = sorted([p("late-low", 1, 1), p("high", 5, None), p("soon", 3, 4), p("later", 3, 6),
                        p("nodl", 3, None)], key=lambda x: feasible_first_key(x, 2, 0))
    assert [x.id for x in at_slot_2] == ["late-low", "high", "soon", "later", "nodl"]


# ---------- dependencies and capacity in the heuristics ----------

def test_a_declared_dependency_is_enforced_by_the_heuristics():
    s = snap(["A", "B", "C"], [pay("P1", "A", "B", 10), pay("P2", "A", "C", 10)], {"A": 100})
    body = request(s, recovery={"dependencies": [{"payment_id": "P1", "depends_on_payment_id": "P2"}]})
    r = run(body)
    # FIFO tries P1 first: refused (waits for P2); P2 settles; the next pass settles P1.
    assert seq(r["FIFO"]) == [("P2", 0), ("P1", 0)]
    run_ = heuristics.run(problem_of(body), "FIFO")
    assert run_.attempts == 3
    for name in compare.STRATEGIES:
        order = [pid for pid, _ in seq(r[name])]
        assert order.index("P2") < order.index("P1"), name


def test_slot_capacity_spreads_settlements():
    s = snap(["A", "B"], [pay("P1", "A", "B", 10), pay("P2", "A", "B", 10), pay("P3", "A", "B", 10)], {"A": 100})
    r = run(request(s, recovery={"slot_capacity": 1}))
    assert seq(r["FIFO"]) == [("P1", 0), ("P2", 1), ("P3", 2)]
    # Equal payments: the optimizer may order them differently, but one per slot, all three settled.
    assert sorted(t for _, t in seq(r["CP_SAT"])) == [0, 1, 2]


# ---------- infeasible ----------

def test_static_infeasibility_amount_beyond_reachable_funds():
    s = snap(["A", "B"], [pay("P1", "A", "B", 500)], {"A": 100})
    r = run(request(s, recovery={"required": [{"payment_id": "P1"}]}))
    cp = r["CP_SAT"]
    assert cp["outcome"] == "INFEASIBLE" and cp["schedule"] is None and cp["objective"] is None
    ex = cp["explanation"]
    f = ex["static_findings"][0]
    assert f["kind"] == "REQUIRED_EXCEEDS_REACHABLE_FUNDS"
    assert f["data"] == {"amount_minor": 500, "opening_minor": 100, "reachable_minor": 100, "by_slot": 2}
    assert "needs 500" in f["message"] and "at most 100" in f["message"]
    assert [c["group"] for c in ex["conflict"]] == ["req:P1"] and ex["conflict_minimal"] is True
    assert ex["relaxations"][0]["feasible_without_it"] is True
    for name in ("FIFO", "PRIORITY", "FEASIBLE_FIRST"):
        assert r[name]["requirements_met"] is False and r[name]["unmet_requirements"][0]["payment_id"] == "P1"
    cmp = r["result"]["comparison"]
    assert cmp["best_by_objective"] is None and not cmp["optimizer_is_best"]
    assert cmp["optimizer_not_best"][0]["kind"] == "NO_SCHEDULE"


def test_combinatorial_infeasibility_names_both_requirements():
    # Each payment alone can settle (A has 100), together they cannot: no static finding.
    s = snap(["A", "B", "C"], [pay("P1", "A", "B", 100), pay("P2", "A", "C", 100)], {"A": 100})
    r = run(request(s, horizon_slots=2, recovery={"required": [{"payment_id": "P1"}, {"payment_id": "P2"}]}))
    ex = r["CP_SAT"]["explanation"]
    assert ex["static_findings"] == []
    assert [c["group"] for c in ex["conflict"]] == ["req:P1", "req:P2"] and ex["conflict_minimal"] is True
    assert [x["feasible_without_it"] for x in ex["relaxations"]] == [True, True]
    assert ex["summary"].startswith("These constraints cannot all hold together")
    assert "required in the recovery settings" in ex["summary"]


def test_capacity_too_small_is_found_statically():
    s = snap(["A", "B", "C", "D"], [pay("P1", "A", "B", 10), pay("P2", "C", "D", 10)], {"A": 10, "C": 10})
    r = run(request(s, horizon_slots=1, recovery={"slot_capacity": 1,
                                                   "required": [{"payment_id": "P1"}, {"payment_id": "P2"}]}))
    ex = r["CP_SAT"]["explanation"]
    assert ex["static_findings"][0]["kind"] == "CAPACITY_TOO_SMALL"
    assert sorted(c["group"] for c in ex["conflict"]) == ["cap", "req:P1", "req:P2"]


def test_a_required_payment_in_a_dependency_cycle():
    s = snap(["A", "B"], [pay("P1", "A", "B", 10), pay("P2", "B", "A", 10)], {"A": 10, "B": 10})
    body = request(s, recovery={"required": [{"payment_id": "P1"}], "dependencies": [
        {"payment_id": "P1", "depends_on_payment_id": "P2"}, {"payment_id": "P2", "depends_on_payment_id": "P1"}]})
    ex = run(body)["CP_SAT"]["explanation"]
    assert any(f["kind"] == "DEPENDENCY_CYCLE" and f["payment_ids"] == ["P1", "P2"] for f in ex["static_findings"])


def test_hard_deadline_already_passed():
    s = snap(["A", "B"], [pay("P1", "A", "B", 10, deadline=deadline(-1))], {"A": 10})
    r = run(request(s, recovery={"hard_deadlines": True}))
    assert r["result"]["problem"]["requirements"] == [{"payment_id": "P1", "by_slot": -1,
                                                       "sources": ["HARD_DEADLINE"]}]
    assert r["CP_SAT"]["explanation"]["static_findings"][0]["kind"] == "REQUIRED_DEADLINE_ALREADY_PASSED"


def test_a_failed_payment_cannot_be_required():
    s = snap(["A", "B"], [pay("P1", "A", "B", 10)], {"A": 10})
    r = run(request(s, disruptions=[{"type": "PAYMENT_FAILURE", "payment_id": "P1"}],
                    recovery={"required": [{"payment_id": "P1"}]}))
    assert r["CP_SAT"]["explanation"]["static_findings"][0]["kind"] == "REQUIRED_PAYMENT_FAILED"


# ---------- the checker ----------

def test_the_checker_catches_every_kind_of_violation():
    s = snap(["A", "B", "C"], [pay("P1", "A", "B", 60), pay("P2", "A", "C", 60), pay("P3", "B", "C", 10)],
             {"A": 100})
    p = problem_of(request(s, horizon_slots=3, disruptions=[
        {"type": "PAYMENT_DELAY", "payment_id": "P3", "delay_slots": 1},
        {"type": "BANK_OUTAGE", "bank_id": "C", "duration_slots": 2}],
        recovery={"dependencies": [{"payment_id": "P3", "depends_on_payment_id": "P1"}], "slot_capacity": 1}))

    def kinds(schedule):
        return {v["kind"] for v in checker.check(p, schedule).violations}

    assert kinds([("P1", 0)]) == set()
    assert kinds([("P1", 0), ("P1", 1)]) >= {"once"}
    assert kinds([("P9", 0)]) == {"known"}
    assert kinds([("P1", 3)]) == {"slot"}
    assert kinds([("P1", 1), ("P3", 0)]) >= {"slot"}  # slots go backwards
    assert kinds([("P1", 0), ("P3", 0)]) >= {"earliest", "bank"}  # P3 delayed to slot 1; C offline until 2
    assert kinds([("P2", 2), ("P1", 2)]) >= {"liquidity", "capacity"}  # 120 from 100; two in one slot
    assert kinds([("P3", 2)]) >= {"dependency", "liquidity"}  # before P1; B has nothing yet
    ok = checker.check(p, [("P1", 0), ("P3", 2)])
    assert ok.ok and ok.final_balances == {"A": 40, "B": 50, "C": 10}
