"""A3: BFS = DFS = Warshall closure = NetworkX. A4: BFS hops = shortest paths.
A6: closed payments (SETTLED, REJECTED, FAILED, RECEIVED) never carry exposure."""

from __future__ import annotations

import random

import networkx as nx
import pytest

from graph.build import build_graph, open_graph
from graph.reachability import bfs_banks, bfs_payments, dfs_banks, undirected_components
from tests.conftest import OPEN, floyd_hops, model, pay, random_snapshot, snap, warshall_reachable

SEEDS = range(500)


def graphs():
    for seed in SEEDS:
        rng = random.Random(seed)
        s = random_snapshot(rng, rng.randint(2, 9), rng.randint(0, 25))
        yield seed, s, open_graph(build_graph(model(s)))


def test_reachability_matches_independent_closure():
    checked = 0
    for seed, s, og in graphs():
        closure = warshall_reachable(s)
        for b in og.nodes:
            via_bfs = set(bfs_banks(og, b)) - {b}
            via_dfs = set(dfs_banks(og, b)) - {b}
            via_nx = nx.descendants(og, b)
            # Warshall includes b itself only if b is on a cycle; compare without it.
            expected = closure[b] - {b}
            assert via_bfs == via_dfs == via_nx == expected, f"seed {seed} bank {b}"
            # Reverse direction: banks whose payments lead into b.
            up = set(bfs_banks(og, b, reverse=True)) - {b}
            assert up == set(dfs_banks(og, b, reverse=True)) - {b} == {a for a, r in closure.items() if b in r and a != b}
            checked += 1
    assert checked > 2000


def test_bfs_hops_are_shortest_paths():
    for seed, s, og in graphs():
        dist = floyd_hops(s)
        for b in og.nodes:
            for other, h in bfs_banks(og, b).items():
                assert dist[(b, other)] == h, f"seed {seed}: {b}->{other}"


def test_payment_bfs_reports_every_open_payment_once_at_its_smallest_hop():
    for seed, s, og in graphs():
        dist = floyd_hops(s)
        for b in og.nodes:
            found, hops = bfs_payments(og, b)
            ids = [r.payment_id for r in found]
            assert len(ids) == len(set(ids)), f"seed {seed}: duplicate"
            # Exactly the open payments whose payer is reachable from b (b included).
            expected = {p["id"] for p in s["payments"] if p["status"] in OPEN and (b, p["payer_bank_id"]) in dist}
            assert set(ids) == expected, f"seed {seed} bank {b}"
            for r in found:
                assert r.hop == dist[(b, r.payer)] + 1
                assert r.via[-1] == r.payment_id and len(r.via) == r.hop
                # via is a real chain of payments: each one is paid by the previous payee.
                edges = {k: (u, v) for u, v, k in og.edges(keys=True)}
                chain = [edges[k] for k in r.via]
                assert chain[0][0] == b
                assert all(chain[i][1] == chain[i + 1][0] for i in range(len(chain) - 1))


def test_max_depth_limits_hops():
    for seed, s, og in list(graphs())[:100]:
        for b in og.nodes:
            full, _ = bfs_payments(og, b)
            for depth in (1, 2, 3):
                limited, hops = bfs_payments(og, b, max_depth=depth)
                assert [r.payment_id for r in limited] == [r.payment_id for r in full if r.hop <= depth]
                assert max(hops.values()) <= depth


def test_dfs_preorder_visits_smallest_first():
    s = snap(["A", "B", "C", "D"], [pay("1", "A", "C", 1), pay("2", "A", "B", 1), pay("3", "B", "D", 1)])
    og = open_graph(build_graph(model(s)))
    assert dfs_banks(og, "A") == ["A", "B", "D", "C"]
    assert list(bfs_banks(og, "A")) == ["A", "B", "C", "D"]


def test_undirected_components():
    s = snap(["A", "B", "C", "D", "E"], [pay("1", "B", "A", 1, "SETTLED"), pay("2", "C", "B", 1), pay("3", "D", "E", 1)])
    assert undirected_components(build_graph(model(s))) == [["A", "B", "C"], ["D", "E"]]


# ---------- A6 ----------

@pytest.mark.parametrize("closed", ["SETTLED", "REJECTED", "FAILED", "RECEIVED"])
def test_closed_payment_breaks_the_chain(closed):
    # A -> B open, B -> C closed, C -> D open: from A, C and D are not reachable.
    s = snap(["A", "B", "C", "D"], [pay("1", "A", "B", 1), pay("2", "B", "C", 1, closed), pay("3", "C", "D", 1)])
    og = open_graph(build_graph(model(s)))
    assert set(bfs_banks(og, "A")) == {"A", "B"}
    assert set(dfs_banks(og, "A")) == {"A", "B"}
    found, _ = bfs_payments(og, "A")
    assert [r.payment_id for r in found] == ["1"]


@pytest.mark.parametrize("st", sorted(OPEN))
def test_open_payment_carries_the_chain(st):
    s = snap(["A", "B", "C"], [pay("1", "A", "B", 1), pay("2", "B", "C", 1, st)])
    og = open_graph(build_graph(model(s)))
    assert set(bfs_banks(og, "A")) == {"A", "B", "C"}


def test_no_closed_payment_is_ever_reported():
    for seed, s, og in graphs():
        closed = {p["id"] for p in s["payments"] if p["status"] not in OPEN}
        for b in og.nodes:
            for rev in (False, True):
                found, _ = bfs_payments(og, b, reverse=rev)
                assert not closed & {r.payment_id for r in found}, f"seed {seed}"
                assert not closed & {pid for r in found for pid in r.via}
