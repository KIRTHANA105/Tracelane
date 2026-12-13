"""Properties S4 and S7-S10 over 200 seeded random scenarios.

The checks work from the response alone (they replay the attempt log with plain
integer arithmetic), not from the simulator's internal state.
"""

from __future__ import annotations

import hashlib
import json
import os
import random
import subprocess
import sys
from functools import lru_cache
from pathlib import Path

from fastapi.testclient import TestClient

from app.main import app
from app.schemas import SimulateRequest
from simulation import engine, scenario
from tests.conftest import random_snapshot, shuffled

CASES = 200
STATUSES = ["QUEUED", "QUEUED", "QUEUED", "DELAYED", "HELD", "SETTLED"]


def case(i: int) -> dict:
    rng = random.Random(1000 + i)
    s = random_snapshot(rng, rng.randint(3, 8), rng.randint(1, 30), STATUSES)
    for p in s["payments"]:
        p["created_at"] = f"2026-12-11T09:{rng.randint(0, 59):02d}:00+00:00"
    if rng.random() < 0.2:
        s["banks"][0]["status"] = rng.choice(["PAUSED", "OFFLINE"])
    horizon = rng.randint(2, 8)
    active = [b["id"] for b in s["banks"] if b["status"] == "ACTIVE"]
    funds = {b["bank_id"]: b["available_minor"] for b in s["balances"]}
    waiting = [p["id"] for p in s["payments"] if p["status"] in ("QUEUED", "DELAYED")]

    ds = []
    targets = rng.sample(waiting, min(len(waiting), 2))
    if targets and rng.random() < 0.6:
        ds.append({"type": "PAYMENT_DELAY", "payment_id": targets[0], "delay_slots": rng.randint(1, horizon - 1)})
    if len(targets) > 1 and rng.random() < 0.5:
        ds.append({"type": "PAYMENT_FAILURE", "payment_id": targets[1]})
    rich = sorted(b for b, v in funds.items() if v > 0)
    if rich and rng.random() < 0.5:
        bank = rng.choice(rich)
        ds.append({"type": "LIQUIDITY_SHOCK", "bank_id": bank, "amount_minor": rng.randint(1, funds[bank])})
    if active and rng.random() < 0.5:
        ds.append({"type": "BANK_OUTAGE", "bank_id": rng.choice(active), "duration_slots": rng.randint(1, horizon)})
    if len(active) > 1 and rng.random() < 0.5:
        ds.append({"type": "INCREASED_VOLUME", "count": rng.randint(1, 15), "min_amount_minor": 1,
                   "max_amount_minor": 500_000, "spread_slots": rng.randint(1, horizon)})
    rng.shuffle(ds)
    return {"snapshot": s, "strategy": rng.choice(["FIFO", "PRIORITY"]), "seed": rng.randint(0, 2**63 - 1),
            "horizon_slots": horizon, "disruptions": ds}


def post(client: TestClient, body: dict) -> bytes:
    r = client.post("/v1/simulate", json=body)
    assert r.status_code == 200, r.text
    return r.content


@lru_cache(maxsize=1)
def results() -> tuple[tuple[dict, dict], ...]:
    client = TestClient(app)
    return tuple((case(i), json.loads(post(client, case(i)))) for i in range(CASES))


def digest_all() -> str:
    client = TestClient(app)
    h = hashlib.sha256()
    for i in range(CASES):
        h.update(post(client, case(i)))
    return h.hexdigest()


def test_the_cases_exercise_everything():
    """Guards the other tests: a generator that stopped producing a case would hide it."""
    types = {d["type"] for body, _ in results() for d in body["disruptions"]}
    assert types == {"PAYMENT_DELAY", "PAYMENT_FAILURE", "LIQUIDITY_SHOCK", "BANK_OUTAGE", "INCREASED_VOLUME"}
    changes = {i["change"] for _, r in results() for i in r["affected"]["payments"]}
    assert changes == {"NO_LONGER_SETTLES", "SETTLES_LATER", "NOW_SETTLES"}
    reasons = {a["reason"].split(":")[0] for _, r in results() for a in r["disrupted"]["attempts"] if a["reason"]}
    assert reasons == {"INSUFFICIENT_LIQUIDITY", "PAYER_BANK_NOT_ACTIVE", "PAYEE_BANK_NOT_ACTIVE"}
    assert any(a["pass_no"] > 2 for _, r in results() for a in r["disrupted"]["attempts"])


# ---------- S4: same inputs, byte-identical results ----------

def test_same_inputs_give_identical_bytes_whatever_the_list_order(client):
    rng = random.Random(4)
    for i in range(CASES):
        body = case(i)
        first = post(client, body)
        assert post(client, body) == first
        mixed = {**body, "snapshot": shuffled(body["snapshot"], rng),
                 "disruptions": rng.sample(body["disruptions"], len(body["disruptions"]))}
        assert post(client, mixed) == first, f"case {i}"


def test_results_do_not_depend_on_the_process_or_its_hash_seed():
    def in_new_process(hash_seed: str) -> str:
        out = subprocess.run(
            [sys.executable, "-c", "from tests.test_simulation_properties import digest_all; print(digest_all())"],
            cwd=Path(__file__).resolve().parent.parent, env={**os.environ, "PYTHONHASHSEED": hash_seed},
            capture_output=True, text=True, check=True)
        return out.stdout.strip()

    assert in_new_process("1") == in_new_process("2") == digest_all()


# ---------- S7 and S8: money and settlement ----------

def replay(body: dict, res: dict, name: str) -> None:
    s = body["snapshot"]
    amounts = {p["id"]: (p["payer_bank_id"], p["payee_bank_id"], p["amount_minor"]) for p in s["payments"]}
    amounts |= {p["payment_id"]: (p["payer_bank_id"], p["payee_bank_id"], p["amount_minor"])
                for p in res["generated_payments"]}
    money = {b["bank_id"]: b["available_minor"] for b in s["balances"]}
    shocked = 0
    if name == "disrupted":
        for d in body["disruptions"]:
            if d["type"] == "LIQUIDITY_SHOCK":
                money[d["bank_id"]] -= d["amount_minor"]
                shocked += d["amount_minor"]

    run, settled = res[name], []
    for a in run["attempts"]:
        payer, payee, amount = amounts[a["payment_id"]]
        if a["result"] == "SETTLED":
            assert money[payer] >= amount, "overdraft"
            money[payer] -= amount
            money[payee] += amount
            settled.append(a["payment_id"])
        elif a["reason"].startswith("INSUFFICIENT_LIQUIDITY"):
            assert money[payer] < amount, "a payment that could be paid was delayed"
        assert min(money.values()) >= 0

    final = {b["bank_id"]: b["available_minor"] for b in run["final_balances"]}
    assert final == money and all(type(v) is int for v in final.values())
    assert sum(final.values()) == sum(b["available_minor"] for b in s["balances"]) - shocked

    assert len(settled) == len(set(settled)), "a payment settled twice"
    for o in run["outcomes"]:
        assert (o["status"] == "SETTLED") == (o["payment_id"] in settled)
        if o["status"] in ("FAILED", "REJECTED"):
            assert o["attempts"] == 0
    assert run["metrics"]["settled_amount_minor"] == sum(amounts[p][2] for p in settled)


def test_money_is_exact_and_nothing_settles_twice():
    for body, res in results():
        replay(body, res, "baseline")
        replay(body, res, "disrupted")


def test_no_run_ends_while_a_waiting_payment_could_still_settle():
    for body, res in results():
        ran = SimulateRequest.model_validate(body)
        amounts = {p.id: (p.payer_bank_id, p.amount_minor) for p in ran.snapshot.payments}
        final = {b["bank_id"]: b["available_minor"] for b in res["baseline"]["final_balances"]}
        status = {b.id: b.status for b in ran.snapshot.banks}
        payees = {p.id: p.payee_bank_id for p in ran.snapshot.payments}
        for o in res["baseline"]["outcomes"]:
            if o["status"] == "DELAYED":
                payer, amount = amounts[o["payment_id"]]
                assert final[payer] < amount or status[payer] != "ACTIVE" or status[payees[o["payment_id"]]] != "ACTIVE"


def test_skipping_quiet_slots_does_not_change_the_outcome():
    for i in range(CASES):
        req = SimulateRequest.model_validate(case(i))
        payments, balances, banks = scenario.inputs(req.snapshot)
        ev = scenario.events(req, payments, balances, banks, scenario.snapshot_hash(req.snapshot))
        runs = [engine.simulate(payments, balances, banks, ev, req.strategy, req.horizon_slots,
                                engine.Budget(10**7), skip_quiet=q) for q in (True, False)]
        views = [({p: (s.status, s.reason, s.settled_slot, s.settled_pass) for p, s in r.states.items()}, r.balances)
                 for r in runs]
        assert views[0] == views[1], f"case {i}"


# ---------- S9: no disruption means no difference ----------

def test_without_disruptions_the_two_runs_are_identical(client):
    for i in range(CASES):
        body = case(i) | {"disruptions": []}
        res = json.loads(post(client, body))
        assert res["disrupted"] == res["baseline"], f"case {i}"
        assert res["affected"]["payments"] == [] and res["potential_exposure"] is None
        assert res["baseline"] == results()[i][1]["baseline"]  # disruptions never leak into the baseline


# ---------- S10: affected comes only from comparing the runs ----------

def test_affected_matches_an_independent_comparison():
    for i, (body, res) in enumerate(results()):
        def settled_in(name):
            return {a["payment_id"]: a["slot"] for a in res[name]["attempts"] if a["result"] == "SETTLED"}

        base, dis = settled_in("baseline"), settled_in("disrupted")
        expected = {}
        for p in body["snapshot"]["payments"]:
            pid = p["id"]
            if pid in base and pid not in dis:
                expected[pid] = "NO_LONGER_SETTLES"
            elif pid in dis and pid not in base:
                expected[pid] = "NOW_SETTLES"
            elif pid in base and dis[pid] > base[pid]:
                expected[pid] = "SETTLES_LATER"
        got = {x["payment_id"]: x["change"] for x in res["affected"]["payments"]}
        assert got == expected, f"case {i}"
        assert all(x["label"] == "SIMULATION_CONFIRMED" for x in res["affected"]["payments"])
