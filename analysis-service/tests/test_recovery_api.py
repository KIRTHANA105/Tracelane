"""POST /v1/recover: envelope, validation and limits (R10), and timing kept out of the result (R15).
All data is simulated."""

from __future__ import annotations

import json
import random

import pytest

from app.main import encode
from recovery import problem as problem_module
from recovery.problem import MAX_OPTIMIZER_AMOUNT, MAX_RECOVERY_PAYMENTS
from tests.conftest import pay, snap
from tests.recovery_support import random_body, request


def small() -> dict:
    return snap(["A", "B", "C"], [pay("P1", "A", "B", 100), pay("P2", "B", "C", 50)], {"A": 100})


def test_envelope_result_bytes_and_timing(client):
    r = client.post("/v1/recover", json=request(small()))
    assert r.status_code == 200, r.text
    raw = r.content
    body = r.json()
    assert list(body) == ["result", "timing"]
    # The result is the exact substring Go will hash and store: re-encoding it gives the same bytes.
    result_bytes = encode(body["result"])
    assert raw == b'{"result":' + result_bytes + b',"timing":' + encode(body["timing"]) + b"}"
    assert b"wall_ms" not in result_bytes and b"_ms\"" not in result_bytes  # R15
    assert set(body["timing"]["wall_ms"]) == {"FIFO", "PRIORITY", "FEASIBLE_FIRST", "CP_SAT"}
    res = body["result"]
    assert res["label"] == "SIMULATED_RECOVERY_PLAN" and "not a prediction" in res["disclaimer"].lower()
    assert [b["strategy"] for b in res["strategies"]] == ["FIFO", "PRIORITY", "FEASIBLE_FIRST", "CP_SAT"]
    assert res["engine_version"].startswith("rec-1+ortools-")
    for b in res["strategies"]:
        assert {"objective", "requirements_met", "metrics", "schedule", "outcome"} <= set(b)


def test_timing_varies_but_the_result_does_not(client):
    """R15: two calls, possibly different wall times, identical result bytes."""
    rng = random.Random(3)
    body = random_body(rng, 30, 6, 6) | {"settings": {"deterministic_budget_milli": 100}}
    a, b = client.post("/v1/recover", json=body), client.post("/v1/recover", json=body)
    assert a.status_code == b.status_code == 200
    assert encode(a.json()["result"]) == encode(b.json()["result"])


@pytest.mark.parametrize("change, code", [
    ({"recovery": {"dependencies": [{"payment_id": "P1", "depends_on_payment_id": "P1"}]}}, "dependency_self"),
    ({"recovery": {"dependencies": [{"payment_id": "P1", "depends_on_payment_id": "ZZ"}]}},
     "dependency_unknown_payment"),
    ({"recovery": {"dependencies": [{"payment_id": "P1", "depends_on_payment_id": "P2"}] * 2}},
     "duplicate_dependency"),
    ({"recovery": {"required": [{"payment_id": "ZZ"}]}}, "required_unknown_payment"),
    ({"recovery": {"required": [{"payment_id": "P1"}, {"payment_id": "P1"}]}}, "duplicate_required"),
    ({"recovery": {"required": [{"payment_id": "P1", "by_slot": 3}]}}, "by_slot_beyond_horizon"),
    ({"recovery": {"required": [{"payment_id": "S1"}]}}, "required_payment_not_open"),
])
def test_recovery_config_is_checked_against_the_problem(client, change, code):
    s = small()
    s["payments"].append(pay("S1", "A", "B", 5, status="SETTLED"))
    r = client.post("/v1/recover", json=request(s) | change)
    assert r.status_code == 422 and r.json()["error"]["code"] == code, r.text


@pytest.mark.parametrize("change", [
    {"settings": {"deterministic_budget_milli": 9}}, {"settings": {"deterministic_budget_milli": 2001}},
    {"settings": {"deterministic_budget_milli": 0.5}}, {"settings": {"max_wall_seconds": 16}},
    {"settings": {"weights": {"delay": -1}}}, {"settings": {"weights": {"speed": 1}}},
    {"recovery": {"slot_capacity": 0}}, {"recovery": {"hard_deadlines": "yes"}},
    {"recovery": {"required": [{"payment_id": "P1", "by_slot": 1.0}]}}, {"recovery": {"magic": True}},
    {"strategy": "CP_SAT"},
])
def test_types_and_ranges_are_strict(client, change):
    r = client.post("/v1/recover", json=request(small()) | change)
    assert r.status_code == 422 and r.json()["error"]["code"] == "validation_failed", r.text


def test_more_payments_than_the_cap_is_refused_not_truncated(client):
    n = MAX_RECOVERY_PAYMENTS + 1
    s = snap(["A", "B"], [pay(f"P{i:03d}", "A", "B", 1) for i in range(n)], {"A": 10})
    r = client.post("/v1/recover", json=request(s))
    assert r.status_code == 422
    e = r.json()["error"]
    assert e["code"] == "optimization_too_large"
    assert e["details"] == {"payments": n, "max_payments": MAX_RECOVERY_PAYMENTS}
    # Failed payments do not count: the cap is on payments that can settle.
    body = request(s, disruptions=[{"type": "PAYMENT_FAILURE", "payment_id": "P000"}])
    assert client.post("/v1/recover", json=body).status_code == 200


def test_money_beyond_the_optimizer_bound_is_refused_not_rounded(client):
    s = snap(["A", "B"], [pay("P1", "A", "B", MAX_OPTIMIZER_AMOUNT + 1)], {"A": 10})
    r = client.post("/v1/recover", json=request(s))
    assert r.status_code == 422 and r.json()["error"]["code"] == "money_too_large_for_optimizer"


def test_the_cap_is_the_documented_constant():
    assert problem_module.MAX_RECOVERY_PAYMENTS == MAX_RECOVERY_PAYMENTS


def test_infeasible_over_http_has_no_schedule(client):
    s = snap(["A", "B"], [pay("P1", "A", "B", 500)], {"A": 100})
    r = client.post("/v1/recover", json=request(s, recovery={"required": [{"payment_id": "P1"}]}))
    cp = r.json()["result"]["strategies"][3]
    assert r.status_code == 200 and cp["outcome"] == "INFEASIBLE"
    assert cp["schedule"] is None and cp["metrics"] is None and cp["objective"] is None
    assert json.dumps(cp["explanation"]).count("REQUIRED_EXCEEDS_REACHABLE_FUNDS") == 1
