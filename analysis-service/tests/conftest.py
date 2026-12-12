"""Shared fixtures. All data is simulated.

Also holds the *independent* reference implementations the property tests
compare against: they use plain Python on an adjacency matrix and never
import NetworkX or the code under test.
"""

from __future__ import annotations

import itertools
import random

import pytest
from fastapi.testclient import TestClient

from app.main import app
from app.schemas import Snapshot

AS_OF = "2026-12-11T12:00:00+00:00"
ALL_STATUSES = ["RECEIVED", "VALIDATED", "QUEUED", "HELD", "DELAYED", "SETTLED", "REJECTED", "FAILED"]
OPEN = {"VALIDATED", "QUEUED", "HELD", "DELAYED"}


@pytest.fixture
def client() -> TestClient:
    return TestClient(app)


def bank(bid: str, status: str = "ACTIVE") -> dict:
    return {"id": bid, "bank_code": f"SIM{bid}", "name": f"Simulated Bank {bid}", "status": status}


def balance(bid: str, amount: int) -> dict:
    return {"bank_id": bid, "currency": "INR", "available_minor": amount}


def pay(pid: str, payer: str, payee: str, amount: int, status: str = "QUEUED", priority: int = 3,
        deadline: str | None = None, created: str = "2026-12-11T09:00:00+00:00") -> dict:
    return {"id": pid, "external_ref": f"SIM-{pid}", "payer_bank_id": payer, "payee_bank_id": payee,
            "amount_minor": amount, "currency": "INR", "priority": priority, "status": status,
            "deadline_at": deadline, "created_at": created}


def snap(banks: list[str], payments: list[dict], balances: dict[str, int] | None = None) -> dict:
    balances = balances or {}
    return {"snapshot_version": 1, "as_of": AS_OF, "currency": "INR",
            "banks": [bank(b) for b in banks],
            "balances": [balance(b, balances.get(b, 0)) for b in banks],
            "payments": payments}


def model(s: dict) -> Snapshot:
    return Snapshot.model_validate(s)


def random_snapshot(rng: random.Random, n_banks: int, n_payments: int, statuses: list[str] | None = None) -> dict:
    """Random network: parallel payments, cycles and disconnected banks all occur."""
    statuses = statuses or ALL_STATUSES
    banks = [f"B{i:02d}" for i in range(n_banks)]
    payments = []
    for i in range(n_payments):
        payer, payee = rng.sample(banks, 2)  # never a self-loop
        payments.append(pay(f"P{i:04d}", payer, payee, rng.randint(1, 10**6), rng.choice(statuses),
                            rng.randint(1, 5), rng.choice([None, "2026-12-11T10:00:00+00:00", "2026-12-12T10:00:00+00:00"])))
    return snap(banks, payments, {b: rng.randint(0, 10**6) for b in banks})


def shuffled(s: dict, rng: random.Random) -> dict:
    out = dict(s)
    for k in ("banks", "balances", "payments"):
        out[k] = rng.sample(s[k], len(s[k]))
    return out


# ---------- independent reference implementations (no NetworkX) ----------

def open_adjacency(s: dict) -> tuple[list[str], list[list[bool]]]:
    banks = sorted(b["id"] for b in s["banks"])
    idx = {b: i for i, b in enumerate(banks)}
    adj = [[False] * len(banks) for _ in banks]
    for p in s["payments"]:
        if p["status"] in OPEN:
            adj[idx[p["payer_bank_id"]]][idx[p["payee_bank_id"]]] = True
    return banks, adj


def warshall_reachable(s: dict) -> dict[str, set[str]]:
    """Transitive closure (Warshall): bank -> banks reachable by 1+ open payments."""
    banks, adj = open_adjacency(s)
    n = len(banks)
    r = [row[:] for row in adj]
    for k in range(n):
        for i in range(n):
            if r[i][k]:
                for j in range(n):
                    if r[k][j]:
                        r[i][j] = True
    return {banks[i]: {banks[j] for j in range(n) if r[i][j]} for i in range(n)}


def floyd_hops(s: dict) -> dict[tuple[str, str], int]:
    """Shortest number of open payments between every pair (Floyd-Warshall); missing = unreachable."""
    banks, adj = open_adjacency(s)
    n, inf = len(banks), float("inf")
    d = [[0 if i == j else (1 if adj[i][j] else inf) for j in range(n)] for i in range(n)]
    for k in range(n):
        for i in range(n):
            for j in range(n):
                if d[i][k] + d[k][j] < d[i][j]:
                    d[i][j] = d[i][k] + d[k][j]
    return {(banks[i], banks[j]): int(d[i][j]) for i in range(n) for j in range(n) if d[i][j] != inf}


def brute_force_cycles(s: dict) -> set[tuple[str, ...]]:
    """Every elementary cycle over open payments, by trying every ordered bank sequence."""
    banks, adj = open_adjacency(s)
    n = len(banks)
    out = set()
    for k in range(2, n + 1):
        for perm in itertools.permutations(range(n), k):
            if perm[0] != min(perm):
                continue  # canonical rotation: smallest index first
            if all(adj[perm[i]][perm[(i + 1) % k]] for i in range(k)):
                out.add(tuple(banks[i] for i in perm))
    return out
