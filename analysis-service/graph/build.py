"""Graph construction: banks are nodes, payments are directed edges payer -> payee.

A MultiDiGraph keeps every payment as its own edge (key = payment id), so
several payments between the same two banks are never merged or lost.
Nodes and edges are inserted in sorted id order, so everything derived from
the graph is independent of the order of the input lists (determinism).
"""

from __future__ import annotations

import networkx as nx

from app.schemas import Snapshot

# Payments that still have to move money. Only these carry potential exposure:
# a SETTLED payment has already arrived, a REJECTED or FAILED one never will,
# and RECEIVED is a transient state inside payment creation.
OPEN_STATUSES = frozenset({"VALIDATED", "QUEUED", "HELD", "DELAYED"})


def is_open(status: str) -> bool:
    return status in OPEN_STATUSES


def build_graph(s: Snapshot) -> nx.MultiDiGraph:
    """All banks and all payments in the snapshot."""
    balances = {a.bank_id: a.available_minor for a in s.balances}
    g = nx.MultiDiGraph()
    for b in sorted(s.banks, key=lambda b: b.id):
        g.add_node(b.id, bank_code=b.bank_code, name=b.name, status=b.status,
                   available_minor=balances.get(b.id, 0), has_account=b.id in balances)
    for p in sorted(s.payments, key=lambda p: p.id):
        g.add_edge(p.payer_bank_id, p.payee_bank_id, key=p.id, payment_id=p.id,
                   weight=p.amount_minor, priority=p.priority, status=p.status,
                   deadline_at=p.deadline_at, created_at=p.created_at, external_ref=p.external_ref)
    return g


def open_graph(g: nx.MultiDiGraph) -> nx.MultiDiGraph:
    """The same banks, with only the open payments. Every traversal uses this graph."""
    h = nx.MultiDiGraph()
    h.add_nodes_from(g.nodes(data=True))
    for u, v, k, d in g.edges(keys=True, data=True):
        if is_open(d["status"]):
            h.add_edge(u, v, key=k, **d)
    return h


def out_edges_sorted(g: nx.MultiDiGraph, bank: str) -> list[tuple[str, str, str, dict]]:
    """(payer, payee, payment_id, data) for every payment sent by bank, by payment id."""
    return sorted(g.out_edges(bank, keys=True, data=True), key=lambda e: e[2])


def in_edges_sorted(g: nx.MultiDiGraph, bank: str) -> list[tuple[str, str, str, dict]]:
    """(payer, payee, payment_id, data) for every payment received by bank, by payment id."""
    return sorted(g.in_edges(bank, keys=True, data=True), key=lambda e: e[2])


def bank_graph(g: nx.MultiDiGraph) -> nx.DiGraph:
    """Collapse parallel payments into one edge per (payer, payee) pair, for cycle search."""
    d = nx.DiGraph()
    d.add_nodes_from(sorted(g.nodes))
    d.add_edges_from(sorted({(u, v) for u, v in g.edges()}))
    return d
