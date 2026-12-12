"""A14: hand-checked fixtures. Every expected number below is worked out by hand.

Mixed network (as_of 12:00 UTC), balances A 100, B 0, C 50, D 0, E 10:

    P1 A->B 100 QUEUED  (prio 5, deadline 10:00 -> overdue)
    P2 B->C  80 DELAYED
    P3 C->A  30 QUEUED
    P4 C->D  40 HELD
    P5 A->B  20 QUEUED  (parallel to P1)
    P6 D->E  10 SETTLED   closed
    P7 E->A   5 FAILED    closed
    P8 B->D  15 REJECTED  closed

Open graph: A->B (P1, P5), B->C (P2), C->A (P3), C->D (P4).
Its only cycle is A -> B -> C -> A.
"""

from __future__ import annotations

from tests.conftest import pay, snap

MIXED = snap(
    ["A", "B", "C", "D", "E"],
    [pay("P1", "A", "B", 100, "QUEUED", 5, "2026-12-11T10:00:00+00:00"),
     pay("P2", "B", "C", 80, "DELAYED"),
     pay("P3", "C", "A", 30),
     pay("P4", "C", "D", 40, "HELD"),
     pay("P5", "A", "B", 20),
     pay("P6", "D", "E", 10, "SETTLED"),
     pay("P7", "E", "A", 5, "FAILED"),
     pay("P8", "B", "D", 15, "REJECTED")],
    {"A": 100, "B": 0, "C": 50, "D": 0, "E": 10},
)


def ids(items, key="payment_id"):
    return [(i[key], i["hop"]) for i in items]


def test_network(client):
    r = client.post("/v1/network", json={"snapshot": MIXED})
    assert r.status_code == 200
    d = r.json()
    nodes = {n["bank_id"]: n for n in d["nodes"]}
    #           balance, open out (n, sum), open in (n, sum), insufficient (balance < open out)
    expect = {"A": (100, 2, 120, 1, 30, True), "B": (0, 1, 80, 2, 120, True), "C": (50, 2, 70, 1, 80, True),
              "D": (0, 0, 0, 1, 40, False), "E": (10, 0, 0, 0, 0, False)}
    for b, (bal, oc, om, ic, im, ins) in expect.items():
        n = nodes[b]
        assert (n["available_balance_minor"], n["open_outgoing_count"], n["open_outgoing_minor"],
                n["open_incoming_count"], n["open_incoming_minor"], n["insufficient_liquidity"]) == (bal, oc, om, ic, im, ins), b
    edges = {(e["payer_bank_id"], e["payee_bank_id"]): e for e in d["edges"]}
    assert list(edges) == [("A", "B"), ("B", "C"), ("B", "D"), ("C", "A"), ("C", "D"), ("D", "E"), ("E", "A")]
    ab = edges[("A", "B")]
    assert (ab["payment_count"], ab["total_minor"], ab["open_count"], ab["open_total_minor"], ab["payment_ids"]) == (2, 120, 2, 120, ["P1", "P5"])
    assert ab["by_status"] == {"QUEUED": {"count": 2, "total_minor": 120}}
    assert (edges[("B", "D")]["open_count"], edges[("B", "D")]["by_status"]) == (0, {"REJECTED": {"count": 1, "total_minor": 15}})
    assert d["components"] == [{"bank_ids": ["A", "B", "C", "D", "E"], "size": 5}]
    assert d["isolated_bank_count"] == 0
    assert d["cycles"]["groups"] == [{"bank_ids": ["A", "B", "C"], "size": 3, "label": "POTENTIAL_EXPOSURE"}]
    assert d["cycles"]["truncated"] is False
    [cyc] = d["cycles"]["items"]
    assert cyc["bank_ids"] == ["A", "B", "C"] and cyc["length"] == 3
    assert [(s["payer"]["bank_id"], s["payee"]["bank_id"], s["payment_ids"], s["total_minor"]) for s in cyc["steps"]] == [
        ("A", "B", ["P1", "P5"], 120), ("B", "C", ["P2"], 80), ("C", "A", ["P3"], 30)]
    t = d["totals"]
    assert (t["payment_count"], t["total_minor"], t["open_count"], t["open_total_minor"], t["insufficient_liquidity_bank_count"]) == (8, 300, 5, 270, 3)
    assert t["by_status"] == {"DELAYED": {"count": 1, "total_minor": 80}, "FAILED": {"count": 1, "total_minor": 5},
                              "HELD": {"count": 1, "total_minor": 40}, "QUEUED": {"count": 3, "total_minor": 150},
                              "REJECTED": {"count": 1, "total_minor": 15}, "SETTLED": {"count": 1, "total_minor": 10}}
    assert d["snapshot"] == {"as_of": "2026-12-11T12:00:00+00:00", "currency": "INR", "bank_count": 5, "payment_count": 8}


def test_affected_by_delayed_payment(client):
    # P2 (B->C) is late, so C has 80 less. C pays P3 (to A) and P4 (to D): hop 1.
    # A then pays P1 and P5 (to B): hop 2, reached via P3. B's only other payment is P2 itself
    # (excluded) and the REJECTED P8 (closed). D pays nothing open.
    d = client.post("/v1/affected-payments", json={"snapshot": MIXED, "payment_id": "P2"}).json()
    assert d["start_bank"] == {"bank_id": "C", "bank_code": "SIMC"}
    assert ids(d["affected_payments"]) == [("P3", 1), ("P4", 1), ("P1", 2), ("P5", 2)]
    vias = {p["payment_id"]: p["via"] for p in d["affected_payments"]}
    assert vias == {"P3": ["P3"], "P4": ["P4"], "P1": ["P3", "P1"], "P5": ["P3", "P5"]}
    assert [(b["bank_id"], b["hop"]) for b in d["affected_banks"]] == [("A", 1), ("D", 1), ("B", 2)]
    assert d["summary"] == {"payment_count": 4, "total_minor": 190, "bank_count": 3, "max_hop": 2}
    overdue = {p["payment_id"]: p["overdue"] for p in d["affected_payments"]}
    assert overdue == {"P3": False, "P4": False, "P1": True, "P5": False}
    assert d["payment"]["status"] == "DELAYED" and d["max_depth"] is None


def test_affected_with_max_depth(client):
    d = client.post("/v1/affected-payments", json={"snapshot": MIXED, "payment_id": "P2", "max_depth": 1}).json()
    assert ids(d["affected_payments"]) == [("P3", 1), ("P4", 1)]
    assert d["summary"] == {"payment_count": 2, "total_minor": 70, "bank_count": 2, "max_hop": 1}


def test_affected_by_failed_payment(client):
    # P7 (E->A) failed, so A has 5 less. A pays P1, P5 (hop 1, to B); B pays P2 (hop 2, to C);
    # C pays P3 (back to A, hop 3) and P4 (hop 3, to D).
    d = client.post("/v1/affected-payments", json={"snapshot": MIXED, "payment_id": "P7"}).json()
    assert ids(d["affected_payments"]) == [("P1", 1), ("P5", 1), ("P2", 2), ("P3", 3), ("P4", 3)]
    assert {p["payment_id"]: p["via"] for p in d["affected_payments"]}["P4"] == ["P1", "P2", "P4"]
    assert d["summary"] == {"payment_count": 5, "total_minor": 270, "bank_count": 3, "max_hop": 3}


def test_bank_exposure(client):
    d = client.post("/v1/bank-exposure", json={"snapshot": MIXED, "bank_id": "C"}).json()
    assert d["position"] == {"available_balance_minor": 50, "open_outgoing_count": 2, "open_outgoing_minor": 70,
                             "open_incoming_count": 1, "open_incoming_minor": 80, "net_position_minor": 10,
                             "shortfall_minor": 0,                  # 70 - 50 - 80 < 0
                             "shortfall_if_no_incoming_minor": 20,  # 70 - 50
                             "insufficient_liquidity": True}
    assert [(c["bank_id"], c["outgoing_minor"], c["incoming_minor"], c["net_minor"]) for c in d["counterparties"]] == [
        ("A", 30, 0, -30), ("B", 0, 80, 80), ("D", 40, 0, -40)]
    # Downstream of C: P3, P4 (hop 1); P1, P5 (hop 2, via A); P2 (hop 3, via B, back to C).
    assert ids(d["downstream"]["payments"]) == [("P3", 1), ("P4", 1), ("P1", 2), ("P5", 2), ("P2", 3)]
    assert d["downstream"]["summary"] == {"payment_count": 5, "total_minor": 270, "bank_count": 3, "max_hop": 3}
    # Upstream of C: P2 (hop 1, from B); P1, P5 (hop 2, into B from A); P3 (hop 3, into A from C).
    assert ids(d["upstream"]["payments"]) == [("P2", 1), ("P1", 2), ("P5", 2), ("P3", 3)]
    assert [(b["bank_id"], b["hop"]) for b in d["upstream"]["banks"]] == [("B", 1), ("A", 2)]
    assert d["upstream"]["summary"] == {"payment_count": 4, "total_minor": 230, "bank_count": 2, "max_hop": 3}
    assert [c["bank_ids"] for c in d["cycles"]["items"]] == [["A", "B", "C"]]
    assert "groups" not in d["cycles"]


def test_bank_with_no_open_payments(client):
    d = client.post("/v1/bank-exposure", json={"snapshot": MIXED, "bank_id": "E"}).json()
    assert d["position"]["open_outgoing_count"] == 0 and d["position"]["available_balance_minor"] == 10
    assert d["downstream"]["payments"] == [] and d["upstream"]["payments"] == []
    assert d["cycles"]["items"] == [] and d["counterparties"] == []


def test_chain_and_diamond(client):
    # Diamond: A->B, A->C, B->D, C->D, D->E. From A: B, C at hop 1; D at hop 2 (via B: smaller id); E at 3.
    # The trigger is a FAILED payment E->A, so the BFS starts at A.
    s = snap(["A", "B", "C", "D", "E"], [pay("1", "A", "B", 1), pay("2", "A", "C", 1), pay("3", "B", "D", 1),
                                         pay("4", "C", "D", 1), pay("5", "D", "E", 1), pay("9", "E", "A", 1, "FAILED")])
    d = client.post("/v1/affected-payments", json={"snapshot": s, "payment_id": "9"}).json()
    assert ids(d["affected_payments"]) == [("1", 1), ("2", 1), ("3", 2), ("4", 2), ("5", 3)]
    assert {p["payment_id"]: p["via"] for p in d["affected_payments"]}["5"] == ["1", "3", "5"]
    assert [(b["bank_id"], b["hop"]) for b in d["affected_banks"]] == [("B", 1), ("C", 1), ("D", 2), ("E", 3)]


def test_spec_cycle(client):
    # A->B->C->A, all open: one cycle, one group; each bank's exposure sees it.
    s = snap(["A", "B", "C"], [pay("1", "A", "B", 10), pay("2", "B", "C", 20), pay("3", "C", "A", 30)])
    net = client.post("/v1/network", json={"snapshot": s}).json()
    assert [c["bank_ids"] for c in net["cycles"]["items"]] == [["A", "B", "C"]]
    for b in "ABC":
        e = client.post("/v1/bank-exposure", json={"snapshot": s, "bank_id": b}).json()
        assert [c["bank_ids"] for c in e["cycles"]["items"]] == [["A", "B", "C"]]
        assert e["downstream"]["summary"]["payment_count"] == 3  # its own, then around the ring
