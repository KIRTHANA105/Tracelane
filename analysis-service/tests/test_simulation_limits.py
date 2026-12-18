"""Limits and the validate endpoint (Phase 6, Stop B).

The worst-case test is the reason MAX_ATTEMPTS is 25,000: the Go client refuses a response over
16 MiB, and a response of 50,000 attempts can be larger than that (measured: see engine.py).
"""

from __future__ import annotations

import json
import random
import uuid
from datetime import datetime, timedelta, timezone

import pytest

from simulation import engine
from tests.conftest import pay, snap
from tests.test_simulation_golden import CHAIN, body

GO_CLIENT_CAP = 16 << 20  # analysis.DefaultMaxResponse
MARGIN = 0.75  # the worst case must use at most this share of the cap


def worst_case(n_payments: int = 5_000, chain: int = 1, volume: int = 0) -> dict:
    """The largest request the API can send: 1,000 banks with 200-character names, `n_payments` payments
    with 100-character references and 11-character bank codes, 10 delays and 10 failures (20 exposure
    triggers), the longest liquidity reasons, and a long queue that waits for liquidity pass after pass."""
    rng = random.Random(7)
    new_id = lambda: str(uuid.UUID(int=rng.getrandbits(128), version=4))  # noqa: E731
    t0 = datetime(2026, 12, 11, 9, tzinfo=timezone.utc)
    banks = [{"id": new_id(), "bank_code": f"MAXBANK{i:04d}", "name": "N" * 200, "status": "ACTIVE"}
             for i in range(1_000)]
    ids = [b["id"] for b in banks]
    big = 10**15 - 1
    balances = [{"bank_id": i, "currency": "INR", "available_minor": big - 1} for i in ids]
    for b in balances[: chain + 1]:
        b["available_minor"] = 0
    balances[chain]["available_minor"] = 10**6
    payments: list[dict] = []

    def add(payer: str, payee: str, amount: int) -> None:
        payments.append({"id": new_id(), "external_ref": "R" * 100, "payer_bank_id": payer, "payee_bank_id": payee,
                         "amount_minor": amount, "currency": "INR", "priority": 3, "status": "QUEUED",
                         "deadline_at": None, "created_at": (t0 + timedelta(seconds=len(payments))).isoformat()})

    for k in range(chain - 1, -1, -1):  # each settles one pass later than the one before it
        add(ids[chain - k], ids[chain - k - 1], 10**6)
    while len(payments) < n_payments:  # stuck: the payer is short by 1
        a, b = rng.sample(range(chain + 1, 1_000), 2)
        add(ids[a], ids[b], big)
    n_triggers = 19 if volume else 20  # at most 20 disruptions in all
    triggers = [p["id"] for p in payments[chain:chain + n_triggers]]
    dis = [{"type": "PAYMENT_DELAY", "payment_id": p, "delay_slots": 1} for p in triggers[:10]]
    dis += [{"type": "PAYMENT_FAILURE", "payment_id": p} for p in triggers[10:]]
    if volume:  # extra payments of the longest kind: stuck, at slot 0
        dis.append({"type": "INCREASED_VOLUME", "count": volume, "min_amount_minor": big,
                    "max_amount_minor": big, "spread_slots": 1})
    return {"snapshot": {"snapshot_version": 1, "as_of": t0.isoformat(), "currency": "INR", "banks": banks,
                         "balances": balances, "payments": payments},
            "strategy": "FIFO", "seed": 1, "horizon_slots": 50, "slot_minutes": 60, "disruptions": dis}


@pytest.mark.parametrize("shape", [dict(), dict(n_payments=4_000, volume=1_000)], ids=["5000 payments", "with 1000 extra payments"])
def test_worst_case_response_fits(client, shape):
    assert engine.MAX_ATTEMPTS == 25_000
    r = client.post("/v1/simulate", json=worst_case(**shape))
    assert r.status_code == 200, r.text[:300]
    d = r.json()
    used = d["baseline"]["metrics"]["attempts_count"] + d["disrupted"]["metrics"]["attempts_count"]
    # Still the worst case: the test is only meaningful while it uses nearly all of the attempt budget.
    assert used >= 0.9 * engine.MAX_ATTEMPTS, f"only {used} attempts: retune worst_case()"
    assert len(d["potential_exposure"]["by_trigger"]) == (19 if shape else 20)
    print(f"\nworst case {shape}: {used} attempts, {len(r.content)} bytes = {len(r.content) / GO_CLIENT_CAP:.0%} of the 16 MiB cap")
    assert len(r.content) <= MARGIN * GO_CLIENT_CAP


def test_the_old_limit_would_not_have_fitted(client, monkeypatch):
    """Evidence for lowering the limit, kept as a test: projected to 50,000 attempts, the same shape is over the cap."""
    monkeypatch.setattr(engine, "MAX_ATTEMPTS", 50_000)
    r = client.post("/v1/simulate", json=worst_case(chain=3))
    assert r.status_code == 200, r.text[:300]
    d = r.json()
    used = d["baseline"]["metrics"]["attempts_count"] + d["disrupted"]["metrics"]["attempts_count"]
    assert used >= 0.85 * 50_000
    attempts_bytes = sum(len(json.dumps(d[k]["attempts"], separators=(",", ":"))) for k in ("baseline", "disrupted"))
    fixed = len(r.content) - attempts_bytes
    projected = fixed + attempts_bytes * 50_000 // used
    print(f"\nat {used} attempts: {len(r.content)} bytes; projected to 50,000: {projected} = {projected / GO_CLIENT_CAP:.0%} of the cap")
    assert projected > GO_CLIENT_CAP


# ---------- /v1/validate ----------

def vbody(snapshot=CHAIN, disruptions=(), **extra) -> dict:
    return {"snapshot": snapshot, "seed": 7, "disruptions": list(disruptions), **extra}


def test_validate_accepts_a_good_scenario_and_says_nothing_was_simulated(client):
    r = client.post("/v1/validate", json=vbody(disruptions=[{"type": "PAYMENT_FAILURE", "payment_id": "P1"}]))
    assert r.status_code == 200
    assert r.json()["valid"] is True and "baseline" not in r.json() and r.json()["disclaimer"]


BAD = [
    ({"type": "PAYMENT_FAILURE", "payment_id": "NOPE"}, "payment_not_in_snapshot"),
    ({"type": "LIQUIDITY_SHOCK", "bank_id": "A", "amount_minor": 101}, "shock_exceeds_balance"),
    ({"type": "BANK_OUTAGE", "bank_id": "ZZ", "duration_slots": 1}, "bank_not_in_snapshot"),
    ({"type": "PAYMENT_DELAY", "payment_id": "P1", "delay_slots": 10}, "delay_beyond_horizon"),
    ({"type": "INCREASED_VOLUME", "count": 1, "min_amount_minor": 5, "max_amount_minor": 1, "spread_slots": 1},
     "invalid_amount_range"),
]


@pytest.mark.parametrize("disruption,code", BAD)
def test_validate_refuses_what_analyze_refuses_with_the_same_code(client, disruption, code):
    v = client.post("/v1/validate", json=vbody(disruptions=[disruption]))
    s = client.post("/v1/simulate", json=body(disruptions=[disruption]))
    assert v.status_code == s.status_code == 422
    assert v.json()["error"]["code"] == s.json()["error"]["code"] == code


def test_validate_refuses_duplicates_and_conflicts(client):
    f = {"type": "PAYMENT_FAILURE", "payment_id": "P1"}
    d = {"type": "PAYMENT_DELAY", "payment_id": "P1", "delay_slots": 1}
    assert client.post("/v1/validate", json=vbody(disruptions=[f, f])).json()["error"]["code"] == "duplicate_disruption"
    assert client.post("/v1/validate", json=vbody(disruptions=[f, d])).json()["error"]["code"] == "conflicting_disruptions"
