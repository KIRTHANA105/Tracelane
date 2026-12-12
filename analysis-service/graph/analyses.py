"""The three analyses: network overview, affected payments, bank exposure.

Every function is pure: it reads a frozen Snapshot and returns new dicts.
Every graph finding carries label POTENTIAL_EXPOSURE, and every response
carries DISCLAIMER. Money stays in integers end to end.
"""

from __future__ import annotations

from collections import defaultdict

import networkx as nx

from app.schemas import Snapshot
from graph.build import OPEN_STATUSES, build_graph, in_edges_sorted, is_open, open_graph, out_edges_sorted
from graph.cycles import MAX_CYCLE_LENGTH, MAX_CYCLES, cycle_groups, find_cycles
from graph.reachability import Reached, bfs_payments, undirected_components

LABEL = "POTENTIAL_EXPOSURE"
DISCLAIMER = ("Potential exposure only. A path in the payment graph shows where a delay could spread; "
              "it does not prove that one payment depends on another. Only the settlement simulator "
              "can confirm an actual blocking dependency.")

# A payment that may not arrive: still pending, or failed.
ANALYZABLE_TRIGGER_STATUSES = frozenset({"QUEUED", "HELD", "DELAYED", "FAILED"})


class AnalysisError(Exception):
    """A request the service understood but cannot analyze (422)."""

    def __init__(self, code: str, message: str, details: dict | None = None):
        super().__init__(message)
        self.code, self.message, self.details = code, message, details or {}


def _ts(t) -> str | None:
    return None if t is None else t.isoformat()


def _meta(s: Snapshot) -> dict:
    return {"as_of": _ts(s.as_of), "currency": s.currency, "bank_count": len(s.banks), "payment_count": len(s.payments)}


def _bank_ref(g: nx.MultiDiGraph, bank: str) -> dict:
    return {"bank_id": bank, "bank_code": g.nodes[bank]["bank_code"]}


def _flows(g: nx.MultiDiGraph, bank: str) -> dict:
    """Open incoming and outgoing totals for one bank (g = open graph)."""
    out = [d["weight"] for _, _, d in g.out_edges(bank, data=True)]
    inc = [d["weight"] for _, _, d in g.in_edges(bank, data=True)]
    return {"open_outgoing_count": len(out), "open_outgoing_minor": sum(out),
            "open_incoming_count": len(inc), "open_incoming_minor": sum(inc)}


def _payment_finding(r: Reached, g: nx.MultiDiGraph, as_of) -> dict:
    d = r.data
    return {
        "payment_id": r.payment_id,
        "external_ref": d["external_ref"],
        "payer": _bank_ref(g, r.payer),
        "payee": _bank_ref(g, r.payee),
        "amount_minor": d["weight"],
        "priority": d["priority"],
        "status": d["status"],
        "deadline_at": _ts(d["deadline_at"]),
        "overdue": d["deadline_at"] is not None and d["deadline_at"] < as_of,
        "hop": r.hop,
        "via": list(r.via),
        "label": LABEL,
    }


def _bank_findings(g: nx.MultiDiGraph, hops: dict[str, int], start: str) -> list[dict]:
    return [{**_bank_ref(g, b), "hop": h, "label": LABEL}
            for b, h in sorted(hops.items(), key=lambda kv: (kv[1], kv[0])) if b != start]


def _summary(found: list[Reached], banks: list[dict]) -> dict:
    return {"payment_count": len(found), "total_minor": sum(r.data["weight"] for r in found),
            "bank_count": len(banks), "max_hop": max((r.hop for r in found), default=0)}


def _cycle_findings(g: nx.MultiDiGraph, cycles: list[tuple[str, ...]]) -> list[dict]:
    if not cycles:
        return []
    by_pair: dict[tuple[str, str], list[tuple[str, int]]] = defaultdict(list)
    for u, v, k, d in g.edges(keys=True, data=True):
        by_pair[(u, v)].append((k, d["weight"]))
    out = []
    for cyc in cycles:
        steps = []
        for i, u in enumerate(cyc):
            v = cyc[(i + 1) % len(cyc)]
            pays = sorted(by_pair[(u, v)])
            steps.append({"payer": _bank_ref(g, u), "payee": _bank_ref(g, v),
                          "payment_ids": [k for k, _ in pays], "total_minor": sum(a for _, a in pays)})
        out.append({"bank_ids": list(cyc), "length": len(cyc), "steps": steps, "label": LABEL})
    return out


def _cycles_block(g: nx.MultiDiGraph, through: str | None = None) -> dict:
    search = find_cycles(g, through=through)
    block = {"items": _cycle_findings(g, search.cycles), "truncated": search.truncated,
             "limits": {"max_cycles": MAX_CYCLES, "max_length": MAX_CYCLE_LENGTH}}
    if through is None:
        block = {"groups": [{"bank_ids": grp, "size": len(grp), "label": LABEL} for grp in cycle_groups(g)], **block}
    return block


def network(s: Snapshot) -> dict:
    """Every bank and payment in the snapshot, with open-payment flows, components and cycles."""
    full = build_graph(s)
    og = open_graph(full)

    nodes = []
    for b in sorted(full.nodes):
        a = full.nodes[b]
        f = _flows(og, b)
        nodes.append({**_bank_ref(full, b), "name": a["name"], "status": a["status"],
                      "has_account": a["has_account"], "available_balance_minor": a["available_minor"], **f,
                      "insufficient_liquidity": a["available_minor"] < f["open_outgoing_minor"]})

    pairs: dict[tuple[str, str], list] = defaultdict(list)
    for u, v, k, d in full.edges(keys=True, data=True):
        pairs[(u, v)].append((k, d))
    edges = []
    for (u, v) in sorted(pairs):
        items = sorted(pairs[(u, v)], key=lambda kd: kd[0])
        by_status: dict[str, dict] = {}
        for _, d in items:
            st = by_status.setdefault(d["status"], {"count": 0, "total_minor": 0})
            st["count"] += 1
            st["total_minor"] += d["weight"]
        open_items = [d["weight"] for _, d in items if is_open(d["status"])]
        edges.append({"payer_bank_id": u, "payee_bank_id": v, "payment_count": len(items),
                      "total_minor": sum(d["weight"] for _, d in items),
                      "open_count": len(open_items), "open_total_minor": sum(open_items),
                      "by_status": dict(sorted(by_status.items())), "payment_ids": [k for k, _ in items]})

    by_status: dict[str, dict] = {}
    for p in s.payments:
        st = by_status.setdefault(p.status, {"count": 0, "total_minor": 0})
        st["count"] += 1
        st["total_minor"] += p.amount_minor
    comps = undirected_components(full)
    return {
        "disclaimer": DISCLAIMER,
        "snapshot": _meta(s),
        "open_statuses": sorted(OPEN_STATUSES),
        "nodes": nodes,
        "edges": edges,
        "components": [{"bank_ids": c, "size": len(c)} for c in comps if len(c) > 1],
        "isolated_bank_count": sum(1 for c in comps if len(c) == 1),
        "cycles": _cycles_block(og),
        "totals": {"payment_count": len(s.payments), "total_minor": sum(p.amount_minor for p in s.payments),
                   "open_count": og.number_of_edges(),
                   "open_total_minor": sum(d["weight"] for _, _, d in og.edges(data=True)),
                   "by_status": dict(sorted(by_status.items())),
                   "insufficient_liquidity_bank_count": sum(1 for n in nodes if n["insufficient_liquidity"])},
    }


def affected_payments(s: Snapshot, payment_id: str, max_depth: int | None = None) -> dict:
    """Open payments potentially exposed if payment_id does not arrive.

    Its payee then has less money than expected, so the payee's own open
    payments may not settle, then their payees' payments, and so on (BFS).
    """
    trigger = next((p for p in s.payments if p.id == payment_id), None)
    if trigger is None:
        raise AnalysisError("payment_not_in_snapshot", f"payment {payment_id} is not in the snapshot")
    if trigger.status not in ANALYZABLE_TRIGGER_STATUSES:
        raise AnalysisError("payment_not_analyzable",
                            f"a {trigger.status} payment cannot cause exposure; analyze a QUEUED, HELD, DELAYED or FAILED payment",
                            {"status": trigger.status, "allowed_statuses": sorted(ANALYZABLE_TRIGGER_STATUSES)})
    full = build_graph(s)
    og = open_graph(full)
    found, hops = bfs_payments(og, trigger.payee_bank_id, max_depth=max_depth, exclude=frozenset({trigger.id}))
    banks = _bank_findings(og, hops, trigger.payee_bank_id)
    return {
        "disclaimer": DISCLAIMER,
        "snapshot": _meta(s),
        "payment": {"payment_id": trigger.id, "external_ref": trigger.external_ref,
                    "payer": _bank_ref(full, trigger.payer_bank_id), "payee": _bank_ref(full, trigger.payee_bank_id),
                    "amount_minor": trigger.amount_minor, "status": trigger.status},
        "start_bank": _bank_ref(full, trigger.payee_bank_id),
        "max_depth": max_depth,
        "affected_payments": [_payment_finding(r, og, s.as_of) for r in found],
        "affected_banks": banks,
        "summary": _summary(found, banks),
    }


def bank_exposure(s: Snapshot, bank_id: str) -> dict:
    """One bank's open position, its counterparties, and its potential downstream and upstream exposure."""
    full = build_graph(s)
    if bank_id not in full:
        raise AnalysisError("bank_not_in_snapshot", f"bank {bank_id} is not in the snapshot")
    og = open_graph(full)
    a = full.nodes[bank_id]
    f = _flows(og, bank_id)
    bal, out, inc = a["available_minor"], f["open_outgoing_minor"], f["open_incoming_minor"]

    cp: dict[str, dict] = {}
    for payer, payee, _, d in out_edges_sorted(og, bank_id) + in_edges_sorted(og, bank_id):
        other, side = (payee, "outgoing") if payer == bank_id else (payer, "incoming")
        e = cp.setdefault(other, {**_bank_ref(og, other), "outgoing_count": 0, "outgoing_minor": 0,
                                  "incoming_count": 0, "incoming_minor": 0})
        e[side + "_count"] += 1
        e[side + "_minor"] += d["weight"]
    for e in cp.values():
        e["net_minor"] = e["incoming_minor"] - e["outgoing_minor"]

    down, down_hops = bfs_payments(og, bank_id)
    up, up_hops = bfs_payments(og, bank_id, reverse=True)
    down_banks, up_banks = _bank_findings(og, down_hops, bank_id), _bank_findings(og, up_hops, bank_id)
    return {
        "disclaimer": DISCLAIMER,
        "snapshot": _meta(s),
        "bank": {**_bank_ref(full, bank_id), "name": a["name"], "status": a["status"], "has_account": a["has_account"]},
        "position": {"available_balance_minor": bal, **f, "net_position_minor": inc - out,
                     "shortfall_minor": max(0, out - bal - inc),
                     "shortfall_if_no_incoming_minor": max(0, out - bal),
                     "insufficient_liquidity": bal < out},
        "counterparties": [cp[k] for k in sorted(cp)],
        # If this bank stops paying: whose payments may not settle.
        "downstream": {"banks": down_banks, "payments": [_payment_finding(r, og, s.as_of) for r in down],
                       "summary": _summary(down, down_banks)},
        # If payments into this bank are delayed: where those delays could come from.
        "upstream": {"banks": up_banks, "payments": [_payment_finding(r, og, s.as_of) for r in up],
                     "summary": _summary(up, up_banks)},
        "cycles": _cycles_block(og, through=bank_id),
    }
