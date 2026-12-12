"""Cycle detection on the bank graph of open payments.

A cycle (A -> B -> C -> A) is a potential gridlock: each bank may be waiting
for money the next one can only send after it is paid. It is a potential
exposure, not a proven one: the banks may have enough liquidity to break it.

Two results:
- groups: strongly connected components with 2+ banks. Cheap (linear time)
  and complete: a bank is on some cycle exactly when it is in such a group.
- cycles: the elementary cycles themselves, which can be exponentially many,
  so the search is bounded (MAX_CYCLES, MAX_CYCLE_LENGTH, and MAX_STEPS for
  the search through one bank) and reports `truncated` when a bound was hit.
"""

from __future__ import annotations

from collections import deque
from dataclasses import dataclass

import networkx as nx

from graph.build import bank_graph

MAX_CYCLES = 1_000
MAX_CYCLE_LENGTH = 10
MAX_STEPS = 200_000  # edges tried by the search through one bank (well under a second)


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


def _cycles_through(d: nx.DiGraph, start: str, max_cycles: int, max_length: int,
                    max_steps: int) -> tuple[list[tuple[str, ...]], bool]:
    """Elementary cycles containing start: a depth-first search of paths that leave and return to it.

    Enumerating every cycle of the component and keeping those with start is
    not bounded: a bank attached to a dense cluster lies on few of the
    cluster's billions of cycles. Here every path begins at start, a path is
    extended only if start is still close enough to return to within
    max_length, nearest banks first, and max_steps bounds the rest.
    """
    back = {start: 0}  # shortest way back to start, in payments
    queue = deque([start])
    while queue:
        b = queue.popleft()
        for p in d.predecessors(b):
            if p not in back:
                back[p] = back[b] + 1
                queue.append(p)

    def steps_from(b: str):
        return iter(sorted((n for n in d.successors(b) if n in back), key=lambda n: (back[n], n)))

    found: list[tuple[str, ...]] = []
    path, on_path, stack, steps = [start], {start}, [steps_from(start)], 0
    while stack:
        nxt = next(stack[-1], None)
        if nxt is None:
            stack.pop()
            on_path.discard(path.pop())
            continue
        steps += 1
        if steps > max_steps:
            return found, True
        if nxt == start:
            if len(found) == max_cycles:
                return found, True
            found.append(canonical(path))
        elif nxt not in on_path and len(path) + back[nxt] <= max_length:
            path.append(nxt)
            on_path.add(nxt)
            stack.append(steps_from(nxt))
    return found, False


def find_cycles(g: nx.MultiDiGraph, through: str | None = None,
                max_cycles: int = MAX_CYCLES, max_length: int = MAX_CYCLE_LENGTH,
                max_steps: int = MAX_STEPS) -> CycleSearch:
    """Elementary cycles, canonical and sorted (by length, then ids).

    through: only cycles that pass through this bank (searched in its
    strongly connected component only). truncated is True if more than
    max_cycles cycles exist within max_length, if the search used up
    max_steps, or if a longer cycle may exist (a group larger than max_length
    banks).
    """
    d = bank_graph(g)
    if through is not None:
        comp = next(c for c in nx.strongly_connected_components(d) if through in c)
        d = d.subgraph(sorted(comp)).copy()
        found, truncated = _cycles_through(d, through, max_cycles, max_length, max_steps)
    else:
        found, truncated = [], False
        for c in nx.simple_cycles(d, length_bound=max_length):
            if len(found) == max_cycles:
                truncated = True
                break
            found.append(canonical(c))
    if not truncated and any(len(grp) > max_length for grp in nx.strongly_connected_components(d)):
        truncated = True  # cycles longer than max_length may exist and were not searched
    found.sort(key=lambda c: (len(c), c))
    return CycleSearch(found, truncated)
