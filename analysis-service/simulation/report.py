"""Run the baseline and the disrupted timeline and describe the difference.

"Affected" here is SIMULATION_CONFIRMED: it comes only from comparing the two
runs. The Phase 5 graph analysis (POTENTIAL_EXPOSURE) is reported next to it,
separately, and never feeds into it.
"""

from __future__ import annotations

from datetime import timedelta

from app.schemas import SimulateRequest, ValidateRequest
from graph import analyses
from simulation import engine, scenario
from simulation.engine import FAILED, REJECTED, SETTLED, WAITING, Events, Payment, Run

ENGINE_VERSION = "sim-1"
LABEL = "SIMULATION_CONFIRMED"
DISCLAIMER = ("Simulated result, confirmed only for this snapshot, strategy, seed and set of disruptions. "
              "It is not a prediction about any real payment system.")


def _ts(t) -> str | None:
    return None if t is None else t.isoformat()


def _outcome(p: Payment, st: engine.State, req: SimulateRequest) -> dict:
    settled = st.status == SETTLED
    # A slot is slot_minutes of simulated time after the snapshot.
    until = req.snapshot.as_of + timedelta(
        minutes=req.slot_minutes * (st.settled_slot if settled else req.horizon_slots))
    return {
        "payment_id": p.id, "status": st.status, "reason": st.reason,
        "generated": p.generated, "arrival_slot": p.arrival_slot,
        "settled_slot": st.settled_slot, "settled_pass": st.settled_pass,
        # Unsettled payments have no delay; they are counted, never averaged as 0.
        "delay_slots": st.settled_slot - p.arrival_slot if settled else None,
        "attempts": st.attempts,
        "deadline_missed": p.deadline_at is not None and until > p.deadline_at,
    }


def _run_block(run: Run, payments: dict[str, Payment], req: SimulateRequest) -> dict:
    ordered = sorted(run.states, key=lambda pid: payments[pid].order)
    outcomes = [_outcome(payments[pid], run.states[pid], req) for pid in ordered]
    settled = [o for o in outcomes if o["status"] == SETTLED]
    unsettled = [o for o in outcomes if o["status"] in WAITING]
    delays = [o["delay_slots"] for o in settled]
    metrics = {
        "payments_total": len(outcomes),
        "settled_count": len(settled),
        "settled_amount_minor": sum(payments[o["payment_id"]].amount for o in settled),
        "unsettled_count": len(unsettled),
        "unsettled_amount_minor": sum(payments[o["payment_id"]].amount for o in unsettled),
        "failed_count": sum(o["status"] == FAILED for o in outcomes),
        "rejected_count": sum(o["status"] == REJECTED for o in outcomes),
        "completion_basis_points": len(settled) * 10_000 // len(outcomes) if outcomes else None,
        "total_delay_slots": sum(delays),
        "max_delay_slots": max(delays) if delays else None,
        "deadlines_missed_count": sum(o["deadline_missed"] for o in outcomes),
        "attempts_count": len(run.attempts),
    }
    return {
        "metrics": metrics,
        "slots_run": run.slots_run,
        "outcomes": outcomes,
        "attempts": [{"seq": a.seq, "slot": a.slot, "pass_no": a.pass_no, "payment_id": a.payment_id,
                      "result": a.result, "reason": a.reason} for a in run.attempts],
        "final_balances": [{"bank_id": b, "available_minor": v} for b, v in sorted(run.balances.items())],
    }


def _affected(base: Run, dis: Run, originals: list[Payment], ev: Events) -> dict:
    last_reason = {a.payment_id: a.reason for a in dis.attempts if a.reason}  # one pass over the log
    items = []
    for p in sorted(originals, key=lambda p: p.order):
        b, d = base.states[p.id], dis.states[p.id]
        if b.status == SETTLED and d.status != SETTLED:
            change = "NO_LONGER_SETTLES"
        elif b.status != SETTLED and d.status == SETTLED:
            change = "NOW_SETTLES"
        elif b.status == SETTLED and d.settled_slot > b.settled_slot:
            change = "SETTLES_LATER"  # a later pass in the same slot is not later
        else:
            continue
        targeted = (p.id in ev.delays or p.id in ev.failures or p.payer in ev.outages
                    or p.payee in ev.outages or p.payer in ev.shocks)
        items.append({
            "payment_id": p.id, "external_ref": p.external_ref, "amount_minor": p.amount,
            "change": change, "cause": "TARGETED" if targeted else "KNOCK_ON",
            "baseline_status": b.status, "baseline_slot": b.settled_slot,
            "disrupted_status": d.status, "disrupted_slot": d.settled_slot,
            "blocking_reason": last_reason.get(p.id, d.reason), "label": LABEL,
        })
    changes = ("NO_LONGER_SETTLES", "SETTLES_LATER", "NOW_SETTLES")
    return {"label": LABEL, "payments": items,
            "summary": {"count": len(items), **{c.lower(): sum(i["change"] == c for i in items) for c in changes}}}


def _exposure(req: SimulateRequest, ev: Events, affected: dict) -> dict | None:
    """Phase 5 graph exposure of the delayed and failed payments, kept apart from the result above."""
    triggers = sorted({*ev.delays, *ev.failures})
    if not triggers:
        return None
    by_trigger, exposed = [], set()
    for pid in triggers:
        found = analyses.affected_payments(req.snapshot, pid)["affected_payments"]
        ids = sorted(f["payment_id"] for f in found)
        exposed.update(ids)
        by_trigger.append({"payment_id": pid, "exposed_payment_ids": ids})
    exposed -= set(triggers)
    confirmed = {i["payment_id"] for i in affected["payments"]} - set(triggers)
    return {
        "label": analyses.LABEL, "disclaimer": analyses.DISCLAIMER, "by_trigger": by_trigger,
        "overlap_with_confirmed": {
            "both": sorted(exposed & confirmed),
            "exposed_not_confirmed": sorted(exposed - confirmed),
            "confirmed_not_exposed": sorted(confirmed - exposed),
        },
    }


def analyze(req: SimulateRequest) -> dict:
    s = req.snapshot
    digest = scenario.snapshot_hash(s)
    originals, balances, banks = scenario.inputs(s, req.slot_minutes)
    ev = scenario.events(req, originals, balances, banks, digest)

    budget = engine.Budget(engine.MAX_ATTEMPTS)
    base = engine.simulate(originals, balances, banks, Events(), req.strategy, req.horizon_slots, budget)
    dis = engine.simulate(originals, balances, banks, ev, req.strategy, req.horizon_slots, budget)

    payments = {p.id: p for p in (*originals, *ev.arrivals)}
    affected = _affected(base, dis, originals, ev)
    return {
        "engine_version": ENGINE_VERSION,
        "label": LABEL,
        "disclaimer": DISCLAIMER,
        "strategy": req.strategy,
        "seed": req.seed,
        "horizon_slots": req.horizon_slots,
        "slot_minutes": req.slot_minutes,
        "snapshot": {"sha256": digest, "as_of": _ts(s.as_of), "currency": s.currency,
                     "bank_count": len(s.banks), "payment_count": len(s.payments)},
        "disruptions": scenario.canonical(req.disruptions),
        "generated_payments": [
            {"payment_id": p.id, "external_ref": p.external_ref, "payer_bank_id": p.payer, "payee_bank_id": p.payee,
             "amount_minor": p.amount, "priority": p.priority, "arrival_slot": p.arrival_slot}
            for p in ev.arrivals],
        "baseline": _run_block(base, payments, req),
        "disrupted": _run_block(dis, payments, req),
        "affected": affected,
        "potential_exposure": _exposure(req, ev, affected),
    }


def validate(req: ValidateRequest) -> dict:
    """Check every disruption against the snapshot (the same rules as analyze) without simulating.

    Raises SimulationError with the reason, exactly as analyze would. The Go API calls this when a
    disruption is added, so a scenario that can never be analyzed is refused early.
    """
    digest = scenario.snapshot_hash(req.snapshot)
    originals, balances, banks = scenario.inputs(req.snapshot)
    scenario.events(req, originals, balances, banks, digest)
    return {"valid": True, "engine_version": ENGINE_VERSION, "disclaimer": DISCLAIMER,
            "disruptions": scenario.canonical(req.disruptions)}
