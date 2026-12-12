"""A10: invalid input is rejected with 422 and a field error, never guessed at.
Also the error envelope, the health endpoint and route errors."""

from __future__ import annotations

import copy
import json

import pytest

from tests.conftest import pay, snap

ENDPOINTS = [("/v1/network", {}), ("/v1/affected-payments", {"payment_id": "P1"}), ("/v1/bank-exposure", {"bank_id": "A"})]


def base() -> dict:
    return snap(["A", "B", "C"], [pay("P1", "A", "B", 100), pay("P2", "B", "C", 50)], {"A": 1000})


def post(client, path, s, extra=None):
    return client.post(path, json={"snapshot": s, **(extra or {})})


def fields(r) -> list[str]:
    return [f["field"] for f in r.json()["error"].get("fields", [])]


def test_health(client):
    r = client.get("/health")
    assert r.status_code == 200
    assert r.json() == {"status": "ok", "service": "clearset-analysis", "simulated": True}


@pytest.mark.parametrize("path,extra", ENDPOINTS)
def test_valid_snapshot_accepted(client, path, extra):
    assert post(client, path, base(), extra).status_code == 200


def mutate(fn):
    s = base()
    fn(s)
    return s


CASES = {
    "self-loop": (lambda s: s["payments"].append(pay("P9", "A", "A", 10)), "snapshot.payments[2].payee_bank_id"),
    "unknown payer": (lambda s: s["payments"].append(pay("P9", "Z", "A", 10)), "snapshot.payments[2].payer_bank_id"),
    "unknown payee": (lambda s: s["payments"].append(pay("P9", "A", "Z", 10)), "snapshot.payments[2].payee_bank_id"),
    "duplicate payment id": (lambda s: s["payments"].append(pay("P1", "B", "A", 10)), "snapshot.payments[2].id"),
    "duplicate bank id": (lambda s: s["banks"].append(dict(s["banks"][0])), "snapshot.banks[3].id"),
    "balance of unknown bank": (lambda s: s["balances"].append({"bank_id": "Z", "currency": "INR", "available_minor": 1}),
                                "snapshot.balances[3].bank_id"),
    "duplicate balance": (lambda s: s["balances"].append(dict(s["balances"][0])), "snapshot.balances[3]"),
    "currency mismatch": (lambda s: s["payments"][0].update(currency="USD"), "snapshot.payments[0].currency"),
    "amount zero": (lambda s: s["payments"][0].update(amount_minor=0), "snapshot.payments[0].amount_minor"),
    "amount negative": (lambda s: s["payments"][0].update(amount_minor=-5), "snapshot.payments[0].amount_minor"),
    "amount above 10^15": (lambda s: s["payments"][0].update(amount_minor=10**15 + 1), "snapshot.payments[0].amount_minor"),
    "amount float": (lambda s: s["payments"][0].update(amount_minor=1.5), "snapshot.payments[0].amount_minor"),
    "amount integral float": (lambda s: s["payments"][0].update(amount_minor=100.0), "snapshot.payments[0].amount_minor"),
    "amount string": (lambda s: s["payments"][0].update(amount_minor="100"), "snapshot.payments[0].amount_minor"),
    "negative balance": (lambda s: s["balances"][0].update(available_minor=-1), "snapshot.balances[0].available_minor"),
    "priority out of range": (lambda s: s["payments"][0].update(priority=6), "snapshot.payments[0].priority"),
    "unknown status": (lambda s: s["payments"][0].update(status="LOST"), "snapshot.payments[0].status"),
    "naive timestamp": (lambda s: s["payments"][0].update(created_at="2026-12-11T09:00:00"), "snapshot.payments[0].created_at"),
    "numeric timestamp": (lambda s: s["payments"][0].update(created_at=1765443600), "snapshot.payments[0].created_at"),
    "unknown field": (lambda s: s["payments"][0].update(colour="red"), "snapshot.payments[0].colour"),
    "wrong version": (lambda s: s.update(snapshot_version=2), "snapshot.snapshot_version"),
    "missing payments": (lambda s: s.pop("payments"), "snapshot.payments"),
}


@pytest.mark.parametrize("name", sorted(CASES))
@pytest.mark.parametrize("path,extra", ENDPOINTS)
def test_invalid_snapshot_rejected(client, name, path, extra):
    fn, field = CASES[name]
    r = post(client, path, mutate(fn), extra)
    assert r.status_code == 422, r.text
    body = r.json()
    assert body["error"]["code"] == "validation_failed"
    assert field in fields(r), f"{name}: {fields(r)}"


def test_json_exponent_amount_rejected(client):
    raw = json.dumps({"snapshot": base()}).replace('"amount_minor": 100', '"amount_minor": 1e2')
    assert "1e2" in raw
    r = client.post("/v1/network", content=raw, headers={"Content-Type": "application/json"})
    assert r.status_code == 422 and "snapshot.payments[0].amount_minor" in fields(r)


def test_malformed_json(client):
    r = client.post("/v1/network", content=b'{"snapshot":', headers={"Content-Type": "application/json"})
    assert r.status_code == 422 and r.json()["error"]["code"] == "validation_failed"


def test_too_many_payments(client):
    s = base()
    s["payments"] = [pay(f"P{i}", "A", "B", 1) for i in range(20_001)]
    r = post(client, "/v1/network", s)
    assert r.status_code == 422 and "snapshot.payments" in fields(r)


def test_body_too_large(client):
    r = client.post("/v1/network", content=b"x", headers={"Content-Type": "application/json",
                                                           "Content-Length": str(33 * 1024 * 1024)})
    assert r.status_code == 413 and r.json()["error"]["code"] == "request_too_large"


def test_request_parameters(client):
    s = base()
    assert post(client, "/v1/affected-payments", s, {"payment_id": "P1", "max_depth": 0}).status_code == 422
    assert post(client, "/v1/affected-payments", s, {"payment_id": "P1", "max_depth": 51}).status_code == 422
    assert post(client, "/v1/affected-payments", s).status_code == 422  # payment_id missing
    r = post(client, "/v1/affected-payments", s, {"payment_id": "NOPE"})
    assert r.status_code == 422 and r.json()["error"]["code"] == "payment_not_in_snapshot"
    r = post(client, "/v1/bank-exposure", s, {"bank_id": "NOPE"})
    assert r.status_code == 422 and r.json()["error"]["code"] == "bank_not_in_snapshot"


@pytest.mark.parametrize("status", ["SETTLED", "REJECTED", "VALIDATED", "RECEIVED"])
def test_trigger_status_not_analyzable(client, status):
    s = base()
    s["payments"][0]["status"] = status
    r = post(client, "/v1/affected-payments", s, {"payment_id": "P1"})
    assert r.status_code == 422
    e = r.json()["error"]
    assert e["code"] == "payment_not_analyzable"
    assert e["details"] == {"status": status, "allowed_statuses": ["DELAYED", "FAILED", "HELD", "QUEUED"]}


@pytest.mark.parametrize("status", ["QUEUED", "HELD", "DELAYED", "FAILED"])
def test_trigger_status_analyzable(client, status):
    s = base()
    s["payments"][0]["status"] = status
    assert post(client, "/v1/affected-payments", s, {"payment_id": "P1"}).status_code == 200


def test_route_errors_use_the_envelope(client):
    r = client.get("/v1/nope")
    assert r.status_code == 404 and r.json()["error"]["code"] == "not_found"
    r = client.get("/v1/network")
    assert r.status_code == 405 and r.json()["error"]["code"] == "method_not_allowed"


def test_rejected_request_does_not_touch_input(client):
    s = mutate(CASES["self-loop"][0])
    before = copy.deepcopy(s)
    post(client, "/v1/network", s)
    assert s == before
