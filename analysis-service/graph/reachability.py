"""BFS and DFS reachability over the payment graph.

Written by hand (not nx.bfs_tree) so the traversal order, the hop counts and
the chosen path are explicit and deterministic: neighbours and payments are
always visited in sorted id order. Tests check both against an independent
transitive closure and against NetworkX.
"""

from __future__ import annotations

from collections import deque
from dataclasses import dataclass, field

import networkx as nx

from graph.build import in_edges_sorted, out_edges_sorted


def bfs_banks(g: nx.MultiDiGraph, start: str, reverse: bool = False, max_depth: int | None = None) -> dict[str, int]:
    """Bank -> hop count (shortest number of payments) from start. start itself is 0.

    reverse=True follows payments backwards (payee -> payer): the banks whose
    payments lead into start.
    """
    hops = {start: 0}
    queue = deque([start])
    while queue:
        bank = queue.popleft()
        if max_depth is not None and hops[bank] >= max_depth:
            continue
        nxt = sorted(set(g.predecessors(bank) if reverse else g.successors(bank)))
        for other in nxt:
            if other not in hops:
                hops[other] = hops[bank] + 1
                queue.append(other)
    return hops


def dfs_banks(g: nx.MultiDiGraph, start: str, reverse: bool = False) -> list[str]:
    """Banks reachable from start (start included), in DFS preorder, iterative (no recursion limit)."""
    seen: set[str] = set()
    order: list[str] = []
    stack = [start]
    while stack:
        bank = stack.pop()
        if bank in seen:
            continue
        seen.add(bank)
        order.append(bank)
        nxt = sorted(set(g.predecessors(bank) if reverse else g.successors(bank)))
        stack.extend(reversed(nxt))  # smallest id is visited first
    return order


def undirected_components(g: nx.MultiDiGraph) -> list[list[str]]:
    """Groups of banks linked by any payment, in either direction (DFS). Sorted, deterministic."""
    seen: set[str] = set()
    comps: list[list[str]] = []
    for start in sorted(g.nodes):
        if start in seen:
            continue
        comp: list[str] = []
        stack = [start]
        seen.add(start)
        while stack:
            bank = stack.pop()
            comp.append(bank)
            for other in sorted(set(g.successors(bank)) | set(g.predecessors(bank)), reverse=True):
                if other not in seen:
                    seen.add(other)
                    stack.append(other)
        comps.append(sorted(comp))
    return comps


@dataclass(frozen=True)
class Reached:
    """One payment found by a payment-level BFS."""
    payment_id: str
    payer: str
    payee: str
    data: dict
    hop: int            # 1 = a payment sent (downstream) or received (upstream) by the start bank
    via: tuple[str, ...] = field(default=())  # payment ids leading to it, ending with itself


def bfs_payments(g: nx.MultiDiGraph, start: str, reverse: bool = False, max_depth: int | None = None,
                 exclude: frozenset[str] = frozenset()) -> tuple[list[Reached], dict[str, int]]:
    """Payment-level BFS from a bank.

    Downstream (reverse=False): the payments sent by start (hop 1), then the
    payments sent by their payees (hop 2), and so on. Upstream (reverse=True):
    the same backwards, over payments received.

    Each payment is reported once, at its smallest hop, with `via`: the chain
    of payments from start to it, the first one found in BFS order (banks
    sorted by id, payments by id). Payments in `exclude` are neither reported
    nor followed. Returns the payments (by hop, then id) and the banks' hops.
    """
    hops = {start: 0}
    path_to: dict[str, tuple[str, ...]] = {start: ()}
    queue = deque([start])
    found: list[Reached] = []
    while queue:
        bank = queue.popleft()
        hop = hops[bank] + 1
        if max_depth is not None and hop > max_depth:
            continue
        edges = in_edges_sorted(g, bank) if reverse else out_edges_sorted(g, bank)
        for payer, payee, pid, data in edges:
            if pid in exclude:
                continue
            other = payer if reverse else payee
            via = path_to[bank] + (pid,)
            found.append(Reached(pid, payer, payee, data, hop, via))
            if other not in hops:
                hops[other] = hop
                path_to[other] = via
                queue.append(other)
    found.sort(key=lambda r: (r.hop, r.payment_id))
    return found, hops
