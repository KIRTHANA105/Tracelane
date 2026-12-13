"""Hand-worked scenarios. Every expected value below is derived by hand.

Chain network (as_of 12:00, 60-minute slots), balances A 100, B 0, C 0:

    P1 B->C 100, arrived 09:00   can only settle after B has been paid
    P2 A->B 100, arrived 10:00

FIFO baseline, slot 0: pass 1 delays P1 and settles P2; pass 2 settles P1.
"""

from __future__ import annotations

import pytest

from simulation import engine
from tests.conftest import pay, snap

CHAIN = snap(["A", "B", "C"],
             [pay("P1", "B", "C", 100, created="2026-12-11T09:00:00+00:00"),
              pay("P2", "A", "B", 100, priority=5, created="2026-12-11T10:00:00+00:00")],
             {"A": 100})


def body(snapshot=CHAIN, disruptions=(), strategy="FIFO", **extra) -> dict:
    return {"snapshot": snapshot, "strategy": strategy, "seed": 7, "disruptions": list(disruptions), **extra}


def run(client, **kw) -> dict:
    r = client.post("/v1/simulate", json=body(**kw))
    assert r.status_code == 200, r.text
    return r.json()


def attempts(block) -> list[tuple]:
    return [(a["slot"], a["pass_no"], a["payment_id"], a["result"]) for a in block["attempts"]]


def outcome(block, pid) -> dict:
    return next(o for o in block["outcomes"] if o["payment_id"] == pid)


def balances(block) -> dict:
    return {b["bank_id"]: b["available_minor"] for b in block["final_balances"]}


def changes(res) -> dict:
    return {i["payment_id"]: (i["change"], i["cause"]) for i in res["affected"]["payments"]}


def delay(pid="P2", slots=3):
    return {"type": "PAYMENT_DELAY", "payment_id": pid, "delay_slots": slots}


def shock(bank="A", amount=1):
    return {"type": "LIQUIDITY_SHOCK", "bank_id": bank, "amount_minor": amount}


def outage(bank="B", slots=2):
    return {"type": "BANK_OUTAGE", "bank_id": bank, "duration_slots": slots}


def failure(pid="P2"):
    return {"type": "PAYMENT_FAILURE", "payment_id": pid}


def volume(count=5, low=1, high=50, spread=3):
    return {"type": "INCREASED_VOLUME", "count": count, "min_amount_minor": low, "max_amount_minor": high,
            "spread_slots": spread}


def test_fifo_baseline_needs_two_passes(client):
    res = run(client)
    assert attempts(res["baseline"]) == [(0, 1, "P1", "QUEUED"), (0, 1, "P2", "SETTLED"), (0, 2, "P1", "SETTLED")]
    assert res["baseline"]["attempts"][0]["reason"] == "INSUFFICIENT_LIQUIDITY: payer SIMB needs 100, available 0"
    assert balances(res["baseline"]) == {"A": 0, "B": 0, "C": 100}
    assert res["baseline"]["metrics"] == {
        "payments_total": 2, "settled_count": 2, "settled_amount_minor": 200, "unsettled_count": 0,
        "unsettled_amount_minor": 0, "failed_count": 0, "rejected_count": 0, "completion_basis_points": 10_000,
        "total_delay_slots": 0, "max_delay_slots": 0, "deadlines_missed_count": 0, "attempts_count": 3}
    assert res["label"] == "SIMULATION_CONFIRMED" and res["disclaimer"]


def test_priority_order_settles_in_one_pass(client):
    res = run(client, strategy="PRIORITY")
    assert attempts(res["baseline"]) == [(0, 1, "P2", "SETTLED"), (0, 1, "P1", "SETTLED")]


def test_priority_order_uses_deadline_before_arrival(client):
    s = snap(["A", "B"], [pay("P1", "A", "B", 1, created="2026-12-11T09:00:00+00:00"),
                          pay("P2", "A", "B", 1, deadline="2026-12-12T00:00:00+00:00"),
                          pay("P3", "A", "B", 1, deadline="2026-12-11T13:00:00+00:00", created="2026-12-11T11:00:00+00:00"),
                          pay("P4", "A", "B", 1, priority=4, created="2026-12-11T11:30:00+00:00")], {"A": 10})
    res = run(client, snapshot=s, strategy="PRIORITY")
    assert [a["payment_id"] for a in res["baseline"]["attempts"]] == ["P4", "P3", "P2", "P1"]


def test_payment_delay(client):
    res = run(client, disruptions=[delay()])
    assert attempts(res["disrupted"]) == [(0, 1, "P1", "QUEUED"), (3, 1, "P1", "QUEUED"),
                                          (3, 1, "P2", "SETTLED"), (3, 2, "P1", "SETTLED")]
    assert res["disrupted"]["slots_run"] == [0, 3]
    assert [outcome(res["disrupted"], p)["delay_slots"] for p in ("P1", "P2")] == [3, 3]
    assert res["disrupted"]["metrics"]["total_delay_slots"] == 6
    assert changes(res) == {"P1": ("SETTLES_LATER", "KNOCK_ON"), "P2": ("SETTLES_LATER", "TARGETED")}
    exposure = res["potential_exposure"]
    assert exposure["label"] == "POTENTIAL_EXPOSURE" and exposure["disclaimer"]
    assert exposure["by_trigger"] == [{"payment_id": "P2", "exposed_payment_ids": ["P1"]}]
    assert exposure["overlap_with_confirmed"] == {"both": ["P1"], "exposed_not_confirmed": [],
                                                  "confirmed_not_exposed": []}


def test_payment_failure(client):
    res = run(client, disruptions=[failure()])
    assert attempts(res["disrupted"]) == [(0, 1, "P1", "QUEUED")]
    assert outcome(res["disrupted"], "P2")["status"] == "FAILED"
    assert outcome(res["disrupted"], "P2")["delay_slots"] is None
    assert outcome(res["disrupted"], "P1")["status"] == "DELAYED"
    assert changes(res) == {"P1": ("NO_LONGER_SETTLES", "KNOCK_ON"), "P2": ("NO_LONGER_SETTLES", "TARGETED")}
    assert res["disrupted"]["metrics"]["failed_count"] == 1
    assert res["disrupted"]["metrics"]["max_delay_slots"] is None


def test_a_failed_payment_can_free_money_for_another(client):
    s = snap(["A", "B", "C"], [pay("P1", "A", "B", 100, created="2026-12-11T09:00:00+00:00"),
                               pay("P2", "A", "C", 60, created="2026-12-11T10:00:00+00:00")], {"A": 100})
    res = run(client, snapshot=s, disruptions=[failure("P1")])
    assert changes(res) == {"P1": ("NO_LONGER_SETTLES", "TARGETED"), "P2": ("NOW_SETTLES", "KNOCK_ON")}


def test_liquidity_shock(client):
    res = run(client, disruptions=[shock("A", 1)])
    reasons = {a["payment_id"]: a["reason"] for a in res["disrupted"]["attempts"]}
    assert reasons["P2"] == "INSUFFICIENT_LIQUIDITY: payer SIMA needs 100, available 99"
    assert balances(res["disrupted"]) == {"A": 99, "B": 0, "C": 0}
    assert changes(res) == {"P1": ("NO_LONGER_SETTLES", "KNOCK_ON"), "P2": ("NO_LONGER_SETTLES", "TARGETED")}
    assert res["potential_exposure"] is None  # only delayed and failed payments have a graph trigger


def test_bank_outage_then_recovery(client):
    res = run(client, disruptions=[outage("B", 2)])
    assert [a["reason"] for a in res["disrupted"]["attempts"][:2]] == [
        "PAYER_BANK_NOT_ACTIVE: payer bank SIMB is OFFLINE",
        "PAYEE_BANK_NOT_ACTIVE: payee bank SIMB is OFFLINE"]
    assert attempts(res["disrupted"])[2:] == [(2, 1, "P1", "QUEUED"), (2, 1, "P2", "SETTLED"), (2, 2, "P1", "SETTLED")]
    assert changes(res) == {"P1": ("SETTLES_LATER", "TARGETED"), "P2": ("SETTLES_LATER", "TARGETED")}


def test_bank_outage_for_the_whole_horizon(client):
    res = run(client, disruptions=[outage("B", 10)])
    assert res["disrupted"]["slots_run"] == [0]
    assert res["disrupted"]["metrics"]["unsettled_count"] == 2
    assert res["disrupted"]["metrics"]["completion_basis_points"] == 0


def test_increased_volume(client):
    res = run(client, disruptions=[volume(count=20, low=5, high=9, spread=4)])
    extra = res["generated_payments"]
    assert len(extra) == 20 and len({p["payment_id"] for p in extra}) == 20
    for p in extra:
        assert 5 <= p["amount_minor"] <= 9 and 0 <= p["arrival_slot"] < 4 and 1 <= p["priority"] <= 5
        assert p["payer_bank_id"] != p["payee_bank_id"]
    assert res["disrupted"]["metrics"]["payments_total"] == 22
    assert res["baseline"]["metrics"]["payments_total"] == 2
    for p in extra:
        o = outcome(res["disrupted"], p["payment_id"])
        if o["status"] == "SETTLED":
            assert o["delay_slots"] == o["settled_slot"] - p["arrival_slot"] >= 0
    # Generated payments have no baseline, so they are never listed as affected.
    assert all(i["payment_id"] in {"P1", "P2"} for i in res["affected"]["payments"])


def test_the_seed_drives_the_generated_payments(client):
    def extra(seed):
        r = client.post("/v1/simulate", json=body(disruptions=[volume(count=30)]) | {"seed": seed})
        return [(p["payer_bank_id"], p["payee_bank_id"], p["amount_minor"], p["arrival_slot"])
                for p in r.json()["generated_payments"]]

    assert extra(1) == extra(1)
    assert extra(1) != extra(2)


def test_volume_to_an_offline_bank_is_rejected(client):
    res = run(client, disruptions=[volume(count=30, spread=1), outage("B", 2)])
    rejected = [o for o in res["disrupted"]["outcomes"] if o["status"] == "REJECTED"]
    assert rejected and all("BANK_NOT_ACTIVE" in o["reason"] and o["attempts"] == 0 for o in rejected)
    assert res["disrupted"]["metrics"]["rejected_count"] == len(rejected)


def test_deadline_flags_follow_simulated_time(client):
    s = snap(["A", "B"], [pay("P1", "A", "B", 1, deadline="2026-12-11T12:30:00+00:00")], {"A": 5})
    assert run(client, snapshot=s)["baseline"]["outcomes"][0]["deadline_missed"] is False
    late = run(client, snapshot=s, disruptions=[delay("P1", 1)])  # settles at 13:00
    assert late["disrupted"]["outcomes"][0]["deadline_missed"] is True


def test_held_and_validated_payments_never_settle(client):
    s = snap(["A", "B"], [pay("P1", "A", "B", 1, status="HELD"), pay("P2", "A", "B", 1, status="VALIDATED")], {"A": 5})
    assert run(client, snapshot=s)["baseline"]["attempts"] == []


@pytest.mark.parametrize("disruptions, code", [
    ([delay("nope")], "payment_not_in_snapshot"),
    ([delay("P2", 10)], "delay_beyond_horizon"),
    ([delay(), failure()], "conflicting_disruptions"),
    ([delay(), delay("P2", 1)], "duplicate_disruption"),
    ([volume(), volume(count=1)], "duplicate_disruption"),
    ([shock("A", 101)], "shock_exceeds_balance"),
    ([shock("Z")], "bank_not_in_snapshot"),
    ([outage("B", 11)], "outage_beyond_horizon"),
    ([volume(low=9, high=1)], "invalid_amount_range"),
    ([volume(spread=11)], "spread_beyond_horizon"),
])
def test_invalid_disruptions_are_refused(client, disruptions, code):
    r = client.post("/v1/simulate", json=body(disruptions=disruptions))
    assert r.status_code == 422 and r.json()["error"]["code"] == code, r.text


def test_disruptions_are_checked_against_the_snapshot_state(client):
    s = snap(["A", "B"], [pay("P1", "A", "B", 1, status="HELD")], {"A": 5})
    r = client.post("/v1/simulate", json=body(snapshot=s, disruptions=[failure("P1")]))
    assert r.json()["error"]["code"] == "payment_not_disruptable"

    s = snap(["A", "B"], [], {"A": 5})
    s["banks"][0]["status"] = "PAUSED"
    r = client.post("/v1/simulate", json=body(snapshot=s, disruptions=[outage("A")]))
    assert r.json()["error"]["code"] == "bank_not_active"
    r = client.post("/v1/simulate", json=body(snapshot=s, disruptions=[volume()]))
    assert r.json()["error"]["code"] == "not_enough_banks"


def test_a_queued_payment_without_an_account_is_refused(client):
    s = snap(["A", "B"], [pay("P1", "A", "B", 1)])
    s["balances"] = s["balances"][:1]
    r = client.post("/v1/simulate", json=body(snapshot=s))
    assert r.status_code == 422 and r.json()["error"]["code"] == "bank_without_account"


@pytest.mark.parametrize("change", [
    {"strategy": "CP_SAT"}, {"seed": -1}, {"seed": 1.5}, {"horizon_slots": 51}, {"horizon_slots": 0},
    {"slot_minutes": 1441}, {"disruptions": [shock()] * 21}, {"disruptions": [volume(count=1001)]},
    {"disruptions": [shock(amount=1.0)]}, {"disruptions": [{"type": "EARTHQUAKE"}]}, {"extra": 1},
])
def test_limits_and_types_are_enforced(client, change):
    r = client.post("/v1/simulate", json=body() | change)
    assert r.status_code == 422 and r.json()["error"]["code"] == "validation_failed", r.text


def test_the_attempt_limit_is_an_explicit_error(client, monkeypatch):
    # The chain needs 3 baseline and 3 disrupted attempts.
    monkeypatch.setattr(engine, "MAX_ATTEMPTS", 6)
    assert client.post("/v1/simulate", json=body()).status_code == 200
    monkeypatch.setattr(engine, "MAX_ATTEMPTS", 5)
    r = client.post("/v1/simulate", json=body())
    assert r.status_code == 422 and r.json()["error"]["code"] == "simulation_too_large"
    assert "baseline" not in r.json()
