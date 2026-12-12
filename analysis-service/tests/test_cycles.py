"""A5: cycle detection matches brute force; groups (SCCs) match cycle membership.
A11: the search is bounded and says so (truncated)."""

from __future__ import annotations

import random
import time

from graph.build import build_graph, open_graph
from graph.cycles import canonical, cycle_groups, find_cycles
from tests.conftest import brute_force_cycles, model, pay, random_snapshot, snap


def test_cycles_match_brute_force_on_random_graphs():
    nonempty = 0
    for seed in range(300):
        rng = random.Random(seed)
        s = random_snapshot(rng, rng.randint(2, 6), rng.randint(0, 18))
        og = open_graph(build_graph(model(s)))
        got = find_cycles(og)
        expected = brute_force_cycles(s)
        assert not got.truncated
        assert set(got.cycles) == expected, f"seed {seed}"
        assert len(got.cycles) == len(expected)  # no duplicates
        # A bank is in a group of 2+ exactly when it lies on some cycle.
        on_cycle = {b for c in expected for b in c}
        assert {b for grp in cycle_groups(og) for b in grp} == on_cycle, f"seed {seed}"
        # through=bank returns exactly the cycles containing that bank.
        for b in og.nodes:
            assert set(find_cycles(og, through=b).cycles) == {c for c in expected if b in c}
        nonempty += bool(expected)
    assert nonempty > 100  # the generator really produces cycles


def test_canonical_rotation_keeps_direction():
    assert canonical(["C", "A", "B"]) == ("A", "B", "C")
    assert canonical(["B", "A", "C"]) == ("A", "C", "B")


def test_parallel_and_closed_payments():
    # Two open payments A->B and one B->A form one cycle (A, B); a SETTLED C->A does not close C.
    s = snap(["A", "B", "C"], [pay("1", "A", "B", 5), pay("2", "A", "B", 7), pay("3", "B", "A", 1),
                               pay("4", "A", "C", 1), pay("5", "C", "A", 1, "SETTLED")])
    og = open_graph(build_graph(model(s)))
    assert find_cycles(og).cycles == [("A", "B")]
    assert cycle_groups(og) == [["A", "B"]]


def test_cycle_count_is_bounded():
    # A complete directed graph on 7 banks has sum C(7,k)*(k-1)! = 2,365 elementary cycles (k = 2..7).
    banks = [f"K{i}" for i in range(7)]
    pays = [pay(f"{u}{v}", u, v, 1) for u in banks for v in banks if u != v]
    og = open_graph(build_graph(model(snap(banks, pays))))
    full = find_cycles(og, max_cycles=10**6)
    assert len(full.cycles) == 2365 and not full.truncated
    capped = find_cycles(og, max_cycles=1000)
    assert len(capped.cycles) == 1000 and capped.truncated
    # Deterministic even when truncated.
    assert find_cycles(og, max_cycles=1000).cycles == capped.cycles


def test_cycle_length_is_bounded():
    # One ring of 12 banks: its only cycle is longer than max_length 10.
    banks = [f"R{i:02d}" for i in range(12)]
    pays = [pay(str(i), banks[i], banks[(i + 1) % 12], 1) for i in range(12)]
    og = open_graph(build_graph(model(snap(banks, pays))))
    r = find_cycles(og, max_length=10)
    assert r.cycles == [] and r.truncated
    r = find_cycles(og, max_length=12)
    assert len(r.cycles) == 1 and not r.truncated


def test_search_through_one_bank_is_bounded():
    # X hangs off a complete graph of 14 banks by one 2-bank cycle. The cluster has
    # billions of cycles and none of them contains X: listing them all and
    # keeping those with X would not finish. The search must return quickly,
    # with the one cycle through X, and say that it stopped early.
    k = [f"K{i:02d}" for i in range(14)]
    pays = [pay(f"{u}{v}", u, v, 1) for u in k for v in k if u != v] + [pay("in", "X", "K00", 1), pay("out", "K00", "X", 1)]
    og = open_graph(build_graph(model(snap(k + ["X"], pays))))
    t = time.monotonic()
    r = find_cycles(og, through="X")
    assert time.monotonic() - t < 10
    assert r.cycles == [("K00", "X")] and r.truncated
    # Inside the cluster the cycle cap applies, deterministically.
    r = find_cycles(og, through="K05")
    assert len(r.cycles) == 1000 and r.truncated and all("K05" in c for c in r.cycles)
    assert r == find_cycles(og, through="K05")
