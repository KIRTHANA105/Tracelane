"""Cycle detection on the bank graph of open payments.

A cycle (A -> B -> C -> A) is a potential gridlock: each bank may be waiting
for money the next one can only send after it is paid. It is a potential
exposure, not a proven one: the banks may have enough liquidity to break it.

Two results:
- groups: strongly connected components with 2+ banks. Cheap (linear time)
  and complete: a bank is on some cycle exactly when it is in such a group.
- cycles: the elementary cycles themselves, which can be exponentially many,
  so the search is bounded (MAX_CYCLES, MAX_CYCLE_LENGTH) and reports
  `truncated` when a bound was hit.
"""

from __future__ import annotations

from dataclasses import dataclass

import networkx as nx

from graph.build import bank_graph

MAX_CYCLES = 1_000
MAX_CYCLE_LENGTH = 10


def canonical(cycle: list[str]) -> tuple[str, ...]:
    """Rotate a cycle so it starts at its smallest bank id (keeps the direction)."""
    i = cycle.index(min(cycle))
    return tuple(cycle[i:] + cycle[:i])


def cycle_groups(g: nx.MultiDiGraph) -> list[list[str]]:
    d = bank_graph(g)
    groups = [sorted(c) for c in nx.strongly_connected_components(d) if len(c) > 1]
    return sorted(groups)


@dataclass(frozen=True)
class CycleSearch:
    cycles: list[tuple[str, ...]]
    truncated: bool


def find_cycles(g: nx.MultiDiGraph, through: str | None = None,
                max_cycles: int = MAX_CYCLES, max_length: int = MAX_CYCLE_LENGTH) -> CycleSearch:
    """Elementary cycles, canonical and sorted (by length, then ids).

    through: only cycles that pass through this bank (searched in its
    strongly connected component only). truncated is True if more than
    max_cycles cycles exist within max_length, or if a longer cycle may exist
    (a group larger than max_length banks).
    """
    d = bank_graph(g)
    if through is not None:
        comp = next(c for c in nx.strongly_connected_components(d) if through in c)
        d = d.subgraph(sorted(comp)).copy()
    found: list[tuple[str, ...]] = []
    truncated = False
    for c in nx.simple_cycles(d, length_bound=max_length):
        cyc = canonical(c)
        if through is not None and through not in cyc:
            continue
        if len(found) == max_cycles:
            truncated = True
            break
        found.append(cyc)
    if not truncated and any(len(grp) > max_length for grp in nx.strongly_connected_components(d)):
        truncated = True  # cycles longer than max_length may exist and were not searched
    found.sort(key=lambda c: (len(c), c))
    return CycleSearch(found, truncated)
