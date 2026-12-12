"""Properties over random networks:
A1 determinism (byte-identical, also with shuffled input), A2 input never modified,
A7 every finding labelled POTENTIAL_EXPOSURE, A8 money exact and bounded,
A9 parallel payments all kept."""

from __future__ import annotations

import copy
import json
import random

import pytest
from pydantic import ValidationError

from graph import analyses
from tests.conftest import model, pay, random_snapshot, shuffled, snap

SEEDS = range(200)
TRIGGERS = {"QUEUED", "HELD", "DELAYED", "FAILED"}


def requests_for(s: dict, rng: random.Random) -> list[tuple[str, dict]]:
    reqs = [("/v1/network", {"snapshot": s})]
    trig = sorted(p["id"] for p in s["payments"] if p["status"] in TRIGGERS)
    if trig:
        reqs.append(("/v1/affected-payments", {"snapshot": s, "payment_id": rng.choice(trig)}))
        reqs.append(("/v1/affected-payments", {"snapshot": s, "payment_id": rng.choice(trig), "max_depth": rng.randint(1, 3)}))
    reqs.append(("/v1/bank-exposure", {"snapshot": s, "bank_id": rng.choice(s["banks"])["id"]}))
    return reqs


def cases():
    for seed in SEEDS:
        rng = random.Random(seed)
        s = random_snapshot(rng, rng.randint(2, 12), rng.randint(0, 40))
        for path, body in requests_for(s, rng):
            yield seed, rng, path, body


# ---------- A1 ----------

def test_same_input_gives_identical_bytes(client):
    n = 0
    for seed, rng, path, body in cases():
        a = client.post(path, json=body)
        b = client.post(path, json=copy.deepcopy(body))
        assert a.status_code == 200, (seed, path, a.text)
        assert a.content == b.content, (seed, path)
        # Same network, lists in a different order: still the same bytes.
        c = client.post(path, json={**body, "snapshot": shuffled(body["snapshot"], rng)})
        assert c.content == a.content, (seed, path, "order-dependent")
        n += 1
    assert n > 600


# ---------- A2 ----------

def test_request_body_is_not_modified(client):
    for seed, _, path, body in cases():
        before = copy.deepcopy(body)
        client.post(path, json=body)
        assert body == before, seed


def test_analysis_functions_do_not_modify_the_snapshot():
    for seed in range(100):
        rng = random.Random(seed)
        s = model(random_snapshot(rng, rng.randint(2, 10), rng.randint(0, 30)))
        before = s.model_dump()
        analyses.network(s)
        for b in s.banks:
            analyses.bank_exposure(s, b.id)
        for p in s.payments:
            if p.status in TRIGGERS:
                analyses.affected_payments(s, p.id)
        assert s.model_dump() == before, seed


def test_snapshot_models_are_frozen():
    s = model(snap(["A", "B"], [pay("1", "A", "B", 5)]))
    with pytest.raises(ValidationError):
        s.payments[0].amount_minor = 6
    with pytest.raises(ValidationError):
        s.currency = "USD"


# ---------- A7 ----------

FINDING_LISTS = {
    "/v1/network": [("cycles", "groups"), ("cycles", "items")],
    "/v1/affected-payments": [("affected_payments",), ("affected_banks",)],
    "/v1/bank-exposure": [("downstream", "banks"), ("downstream", "payments"), ("upstream", "banks"),
                          ("upstream", "payments"), ("cycles", "items")],
}


def dig(d, path):
    for k in path:
        d = d[k]
    return d


def walk(v):
    yield v
    if isinstance(v, dict):
        for x in v.values():
            yield from walk(x)
    elif isinstance(v, list):
        for x in v:
            yield from walk(x)


def test_every_finding_is_labelled_potential_exposure(client):
    labelled = 0
    for seed, _, path, body in cases():
        r = client.post(path, json=body)
        d = r.json()
        assert d["disclaimer"] == analyses.DISCLAIMER
        assert "potential exposure" in d["disclaimer"].lower()
        for lst in FINDING_LISTS[path]:
            for item in dig(d, lst):
                assert item.get("label") == "POTENTIAL_EXPOSURE", (seed, path, lst, item)
                labelled += 1
        # Anything shaped like a finding (has a hop, or is a cycle) is labelled, wherever it is.
        for x in walk(d):
            if isinstance(x, dict) and ("hop" in x or "steps" in x):
                assert x.get("label") == "POTENTIAL_EXPOSURE", (seed, path, x)
        text = r.text.lower()
        assert "proven dependency" not in text and "proven_dependency" not in text
        assert "\"label\":\"" not in text.replace('"label":"potential_exposure"', "")  # no other label value
    assert labelled > 2000


# ---------- A8 ----------

def reject_float(s):
    raise AssertionError(f"float in response: {s}")


def test_money_is_integer_and_totals_are_exact(client):
    for seed, _, path, body in cases():
        r = client.post(path, json=body)
        d = json.loads(r.text, parse_float=reject_float)
        amounts = {p["id"]: p["amount_minor"] for p in body["snapshot"]["payments"]}
        if path == "/v1/network":
            assert d["totals"]["total_minor"] == sum(amounts.values())
            for e in d["edges"]:
                assert e["total_minor"] == sum(amounts[i] for i in e["payment_ids"])
                assert e["total_minor"] == sum(s["total_minor"] for s in e["by_status"].values())
            for c in d["cycles"]["items"]:
                for st in c["steps"]:
                    assert st["total_minor"] == sum(amounts[i] for i in st["payment_ids"])
        else:
            blocks = [d] if path == "/v1/affected-payments" else [d["downstream"], d["upstream"]]
            for blk in blocks:
                lst = blk["affected_payments"] if "affected_payments" in blk else blk["payments"]
                assert blk["summary"]["total_minor"] == sum(amounts[p["payment_id"]] for p in lst)
                assert all(p["amount_minor"] == amounts[p["payment_id"]] for p in lst)


def test_totals_that_overflow_int64_are_an_explicit_error(client):
    # 10,000 payments of 10^15 = 10^19 > 2^63 - 1 (about 9.22 * 10^18).
    s = snap(["A", "B"], [pay(f"P{i}", "A", "B", 10**15) for i in range(10_000)])
    r = client.post("/v1/network", json={"snapshot": s})
    assert r.status_code == 422, r.text[:200]
    assert r.json()["error"]["code"] == "amount_overflow"
    # Just below the limit still works: 9,000 * 10^15 = 9 * 10^18.
    s["payments"] = s["payments"][:9_000]
    r = client.post("/v1/network", json={"snapshot": s})
    assert r.status_code == 200 and r.json()["totals"]["total_minor"] == 9 * 10**18


# ---------- A9 ----------

def test_parallel_payments_are_all_kept(client):
    s = snap(["A", "B"], [pay(f"P{i}", "A", "B", i + 1, st) for i, st in enumerate(["QUEUED"] * 5 + ["SETTLED"] * 2)])
    d = client.post("/v1/network", json={"snapshot": s}).json()
    [e] = d["edges"]
    assert (e["payment_count"], e["total_minor"], e["open_count"], e["open_total_minor"]) == (7, 28, 5, 15)
    assert e["payment_ids"] == [f"P{i}" for i in range(7)]
    x = client.post("/v1/bank-exposure", json={"snapshot": s, "bank_id": "A"}).json()
    assert [p["payment_id"] for p in x["downstream"]["payments"]] == [f"P{i}" for i in range(5)]


def test_no_payment_is_lost_in_aggregation(client):
    for seed in SEEDS:
        rng = random.Random(seed)
        s = random_snapshot(rng, rng.randint(2, 6), rng.randint(0, 40))  # few banks: many parallel payments
        d = client.post("/v1/network", json={"snapshot": s}).json()
        listed = [i for e in d["edges"] for i in e["payment_ids"]]
        assert sorted(listed) == sorted(p["id"] for p in s["payments"]), seed
        assert sum(e["payment_count"] for e in d["edges"]) == len(s["payments"])
