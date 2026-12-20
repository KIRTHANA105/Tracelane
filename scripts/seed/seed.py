#!/usr/bin/env python3
"""Tracelane demo seed. Calls the real API (nothing is written to the database directly).

    python scripts/seed/seed.py [BASE_URL]        default http://127.0.0.1:8080

Builds, on an EMPTY database: 5 fictional banks (all labelled simulated) funded through the liquidity API,
35 payments (priorities 1-5, some with deadlines, a cycle E -> W -> C -> E, and cases that can never settle),
one settlement batch that is calculated and run, and two scenarios (a liquidity shock; a delayed incoming
payment), each with FIFO, PRIORITY, FEASIBLE_FIRST and CP_SAT results stored. All data is SIMULATED.

Re-runnable: every request uses a fixed idempotency key, external_ref, batch_ref or scenario name, so a second
run finds what exists and replays it instead of adding to it. It stops if the database holds other data,
because a scenario snapshot takes every open payment and the optimizer accepts at most 40.
Python 3 standard library only. Amounts are integer paise (the script writes them as rupees x 100).
"""

from __future__ import annotations

import json
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime, timedelta, timezone

BASE = (sys.argv[1] if len(sys.argv) > 1 else "http://127.0.0.1:8080").rstrip("/")
API = BASE + "/api/v1"
RS = 100  # paise per rupee

# ---- The data (fictional; every name says Simulated) --------------------------------------------------------

BANKS = {  # code: (name, opening liquidity in rupees)
    "NORTHB": ("Simulated North Bank", 20_000),
    "SOUTHB": ("Simulated South Bank", 12_000),
    "EASTBK": ("Simulated East Bank", 8_000),
    "WESTBK": ("Simulated West Bank", 15_000),
    "CENTBK": ("Simulated Central Bank", 5_000),
}

# (payer, payee, rupees, priority 1..5, deadline in hours from now or None). Order = creation order = FIFO order.
# Liquidity is deliberately tight: EASTBK, CENTBK and SOUTHB owe far more than they hold, with mixed priorities
# and deadlines, so the order in which payments are tried decides how many settle and when.
PAYMENTS = [
    # EASTBK holds 8,000 and owes 18,000: a knapsack. FIFO tries the big low-priority ones first.
    ("EASTBK", "WESTBK", 5000, 2, None),
    ("EASTBK", "NORTHB", 4000, 5, 3),
    ("EASTBK", "CENTBK", 3500, 5, 4),
    ("EASTBK", "SOUTHB", 3000, 4, 8),
    ("EASTBK", "WESTBK", 1500, 2, None),
    ("EASTBK", "NORTHB", 1000, 1, None),
    # CENTBK holds 5,000 and owes 13,200.
    ("CENTBK", "SOUTHB", 4500, 2, None),
    ("CENTBK", "EASTBK", 3000, 5, 2),
    ("CENTBK", "WESTBK", 2500, 3, 5),
    ("CENTBK", "NORTHB", 2000, 4, None),
    ("CENTBK", "SOUTHB", 1200, 1, None),
    # SOUTHB holds 12,000 and owes 18,000.
    ("SOUTHB", "WESTBK", 7000, 3, 6),
    ("SOUTHB", "EASTBK", 4000, 4, 3),
    ("SOUTHB", "CENTBK", 3500, 2, None),
    ("SOUTHB", "NORTHB", 2500, 5, 2),
    ("SOUTHB", "WESTBK", 1000, 1, None),
    # WESTBK holds 15,000 and owes 20,500.
    ("WESTBK", "NORTHB", 6000, 3, None),
    ("WESTBK", "EASTBK", 5500, 2, 6),
    ("WESTBK", "CENTBK", 4000, 5, 3),
    ("WESTBK", "SOUTHB", 3000, 4, None),
    ("WESTBK", "EASTBK", 2000, 1, 8),
    # NORTHB is comfortable: it funds the others.
    ("NORTHB", "SOUTHB", 6000, 3, 6),
    ("NORTHB", "EASTBK", 2500, 2, None),
    ("NORTHB", "WESTBK", 4000, 4, 4),
    ("NORTHB", "CENTBK", 3000, 1, None),
    ("NORTHB", "SOUTHB", 1500, 5, 2),
    # A cycle EASTBK -> WESTBK -> CENTBK -> EASTBK (created in reverse, so the first pass cannot settle it).
    ("CENTBK", "EASTBK", 2500, 3, None),
    ("WESTBK", "CENTBK", 2500, 3, None),
    ("EASTBK", "WESTBK", 2500, 3, None),
    # Cases no strategy can settle: far beyond what the payer holds or could ever receive.
    ("CENTBK", "WESTBK", 9000, 3, None),
    ("EASTBK", "SOUTHB", 12000, 2, 3),
    # Small ones.
    ("NORTHB", "CENTBK", 800, 3, None),
    ("WESTBK", "NORTHB", 700, 3, None),
    ("SOUTHB", "CENTBK", 600, 2, None),
    ("EASTBK", "NORTHB", 900, 3, 5),
]
assert len(PAYMENTS) == 35

# Payments (by index in PAYMENTS) put in the settlement batch: the cycle, two small ones, and one that cannot settle.
BATCH_MEMBERS = [26, 27, 28, 29, 32, 33]
BATCH_REF = "SEED-BATCH-1"

# Scenarios. Both use 8 slots of 60 minutes. A payment is addressed by its index in PAYMENTS.
SCENARIOS = [
    {"name": "Seed: liquidity shock at EASTBK", "seed": 11,
     "disruption": {"type": "LIQUIDITY_SHOCK", "bank": "EASTBK", "rupees": 3000}},
    {"name": "Seed: delayed incoming payment to CENTBK", "seed": 22,
     "disruption": {"type": "PAYMENT_DELAY", "payment": 18, "delay_slots": 3}},  # WESTBK -> CENTBK 4,000 (p5)
]
HORIZON, SLOT_MINUTES = 8, 60


# ---- HTTP ---------------------------------------------------------------------------------------------------

def call(method: str, path: str, body=None, key: str | None = None, ok=(200, 201, 202), timeout=60):
    """Returns (status, parsed JSON). Raises on a status outside `ok`."""
    headers = {"Accept": "application/json"}
    data = None
    if body is not None:
        data = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    if key:
        headers["Idempotency-Key"] = key
    req = urllib.request.Request(API + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            status, raw = r.status, r.read()
    except urllib.error.HTTPError as e:
        status, raw = e.code, e.read()
    except urllib.error.URLError as e:
        sys.exit(f"cannot reach {API}: {e.reason}. Is the stack running (docker compose up --build)?")
    parsed = json.loads(raw) if raw else None
    if status not in ok:
        raise RuntimeError(f"{method} {path} -> {status}: {raw[:400].decode(errors='replace')}")
    return status, parsed


def pages(path: str):
    """Every row of a paginated list."""
    cursor, sep = None, "&" if "?" in path else "?"
    while True:
        status, d = call("GET", f"{path}{sep}limit=100" + (f"&cursor={cursor}" if cursor else ""))
        yield from d["data"]
        cursor = d["page"]["next_cursor"]
        if not cursor:
            return


def step(text: str) -> None:
    print(f"\n== {text}")


# ---- Steps --------------------------------------------------------------------------------------------------

def check_database() -> None:
    own = {c for c in BANKS} | {"SIMFUND"}
    others = [b["bank_code"] for b in pages("/banks") if b["bank_code"] not in own]
    if others:
        sys.exit(f"The database already holds other banks ({', '.join(others[:5])}...). The seed needs an empty "
                 "database: reset it first (see README, \"Reset the dev database\").")


def make_banks() -> dict[str, dict]:
    step("banks and liquidity (simulated)")
    existing = {b["bank_code"]: b for b in pages("/banks")}
    out = {}
    for code, (name, rupees) in BANKS.items():
        bank = existing.get(code)
        if bank is None:
            _, bank = call("POST", "/banks", {"bank_code": code, "name": name})
        accounts = list(pages(f"/accounts?bank_id={bank['id']}"))
        account = accounts[0] if accounts else call("POST", "/accounts", {"bank_id": bank["id"], "currency": "INR"})[1]
        call("POST", f"/accounts/{account['id']}/liquidity",
             {"direction": "TOP_UP", "amount_minor": rupees * RS, "reason": "simulated seed funding"},
             key=f"seed-v1-fund-{code}")
        out[code] = {"id": bank["id"], "account": account["id"]}
        print(f"  {code}  {name:24s} funded {rupees:>7,} INR")
    return out


def make_payments(banks: dict[str, dict]) -> list[dict]:
    step("payments")
    base = datetime.now(timezone.utc).replace(minute=30, second=0, microsecond=0)  # deadlines at hh:30
    out = []
    for i, (payer, payee, rupees, priority, hours) in enumerate(PAYMENTS):
        body = {"external_ref": f"SEED-{i + 1:03d}", "payer_bank_id": banks[payer]["id"],
                "payee_bank_id": banks[payee]["id"], "amount_minor": rupees * RS, "currency": "INR", "priority": priority}
        if hours is not None:
            body["deadline_at"] = (base + timedelta(hours=hours + 1)).isoformat()
        _, p = call("POST", "/payments", body, key=f"seed-v1-pay-{i + 1:03d}")
        out.append(p)
    by_status: dict[str, int] = {}
    for p in out:
        by_status[p["status"]] = by_status.get(p["status"], 0) + 1
    print(f"  {len(out)} payments: {by_status}")
    return out


def run_batch(payments: list[dict]) -> None:
    step("settlement batch")
    found = [b for b in pages("/clearing/batches") if b["batch_ref"] == BATCH_REF]
    if found:
        print(f"  {BATCH_REF} exists ({found[0]['status']}); not run again")
        return
    ids = [payments[i]["id"] for i in BATCH_MEMBERS]
    _, batch = call("POST", "/clearing/batches", {"strategy": "FIFO", "batch_ref": BATCH_REF, "payment_ids": ids})
    call("POST", f"/clearing/batches/{batch['id']}/calculate")
    call("POST", f"/settlement/batches/{batch['id']}/run")
    for _ in range(60):
        _, b = call("GET", f"/clearing/batches/{batch['id']}")
        if b["status"] in ("COMPLETED", "FAILED"):
            break
        time.sleep(0.5)
    _, res = call("GET", f"/settlement/batches/{batch['id']}/results")
    s = res["summary"]
    print(f"  {BATCH_REF}: {b['status']}, {s['settled_count']} settled, {s['unsettled_count']} unsettled "
          f"({s['passes']} passes)")


def make_scenario(spec: dict, banks: dict[str, dict], payments: list[dict]) -> str:
    existing = [s for s in pages("/scenarios") if s["name"] == spec["name"]]
    if existing:
        print(f"  '{spec['name']}' exists; replaying its results")
        return existing[0]["id"]
    _, sc = call("POST", "/scenarios", {"name": spec["name"], "seed": spec["seed"], "horizon_slots": HORIZON,
                                        "slot_minutes": SLOT_MINUTES})
    d = spec["disruption"]
    body = {"type": d["type"]}
    if d["type"] == "LIQUIDITY_SHOCK":
        body.update(bank_id=banks[d["bank"]]["id"], amount_minor=d["rupees"] * RS)
    else:
        body.update(payment_id=payments[d["payment"]]["id"], delay_slots=d["delay_slots"])
    call("POST", f"/scenarios/{sc['id']}/disruptions", body)
    print(f"  created '{spec['name']}': {sc['snapshot']['payment_count']} open payments in the snapshot")
    return sc["id"]


def analyze_all(sc_id: str) -> dict:
    for strategy in ("FIFO", "PRIORITY", "FEASIBLE_FIRST", "CP_SAT"):
        status, r = call("POST", f"/scenarios/{sc_id}/analyze", {"strategy": strategy}, timeout=60)
        print(f"  {strategy:15s} {'saved' if r.get('saved') else 'replayed (same hash)'}")
    return call("GET", f"/scenarios/{sc_id}/comparison")[1]


def table(c: dict) -> None:
    blocks = {b["strategy"]: b for b in c["recovery"]["strategies"]}
    rt = c["runtime_ms"]

    def m(b, k, f=str):
        return "-" if not b["metrics"] or b["metrics"][k] is None else f(b["metrics"][k])

    rows = [("outcome", lambda b: b["outcome"]),
            ("settled", lambda b: m(b, "settled_count")),
            ("unsettled", lambda b: m(b, "unsettled_count")),
            ("avg delay (slots)", lambda b: m(b, "average_delay_milli_slots", lambda v: f"{v / 1000:.3f}")),
            ("max delay (slots)", lambda b: m(b, "max_delay_slots")),
            ("peak liquidity (INR)", lambda b: m(b, "peak_liquidity_requirement_minor", lambda v: f"{v / 100:,.0f}")),
            ("weighted lateness", lambda b: m(b, "priority_weighted_lateness")),
            ("objective", lambda b: "-" if not b["objective"] else str(b["objective"]["total"])),
            ("runtime (ms)", lambda b: str(rt.get(b["strategy"], "-")))]
    names = list(blocks)
    print(f"  {'':22s}" + "".join(f"{n:>16s}" for n in names))
    for label, f in rows:
        print(f"  {label:22s}" + "".join(f"{f(blocks[n]):>16s}" for n in names))
    cmp = c["recovery"]["comparison"]
    best = cmp["best_by_objective"]
    print(f"  best by objective: {', '.join(best['strategies']) if best else 'none'}; optimizer is best: {cmp['optimizer_is_best']}")
    for n in cmp["optimizer_not_best"]:
        print(f"  optimizer NOT best: {n['kind']}" + (f" on {n['metric']} ({n['optimizer_value']} vs "
              f"{', '.join(f'{b['strategy']}={b['value']}' for b in n['better'])})" if n["kind"] == "WORSE_ON_METRIC" else
              f" - {n['message']}"))


def main() -> None:
    print(f"Tracelane seed against {API}  (all data simulated)")
    check_database()
    banks = make_banks()
    payments = make_payments(banks)
    run_batch(payments)
    step("scenarios")
    ids = [make_scenario(s, banks, payments) for s in SCENARIOS]
    for spec, sc_id in zip(SCENARIOS, ids):
        step(f"strategies: {spec['name']}")
        c = analyze_all(sc_id)
        table(c)
    print("\nDone. Open http://localhost:3000/scenarios and use Recent scenarios to open either one.")


if __name__ == "__main__":
    main()
