"""The settlement rules of the Go executor, replayed over an in-memory copy of a snapshot.

This module must stay in step with backend/internal/settlement/executor.go,
backend/internal/batch/runner.go and backend/internal/planner. It is pure: no
database, clock or random numbers. Each simulated time slot is one batch run:
the slot's events are applied, then passes are made over the waiting payments
until a pass settles nothing.
"""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime

from graph.analyses import AnalysisError

QUEUED, DELAYED, HELD, SETTLED, FAILED, REJECTED = "QUEUED", "DELAYED", "HELD", "SETTLED", "FAILED", "REJECTED"
WAITING = frozenset({QUEUED, DELAYED})  # what a batch can contain

# One analysis simulates two runs; together they may not make more attempts than
# this. Multi-pass runs over long queues grow quadratically, so the bound is on
# the work done, not only on the input size.
#
# 25,000, not 50,000: the response lists every attempt, and the Go client accepts
# at most 16 MiB. Measured worst case (5,000 payments, 1,000 banks, 19-20
# exposure triggers, longest strings): about 192-207 bytes per attempt plus about
# 7.5 MB that does not depend on the attempts. At 44,900 attempts the response was
# 14.9 MiB; at 50,000 it would be about 16.6 MiB, over the cap. test_worst_case_response_fits
# keeps the limit honest.
MAX_ATTEMPTS = 25_000

# FEASIBLE_FIRST re-checks every waiting payment after each settlement, so its cost grows
# faster than the number of attempts. A chosen bound, not yet measured against response time (known issue).
MAX_WORK = 3_000_000

FEASIBLE_FIRST = "FEASIBLE_FIRST"

HOLD_REASON = "SIMULATED_DELAY: payment delayed"
RELEASE_REASON = "SIMULATED_DELAY: delay over"
FAILURE_REASON = "SIMULATED_FAILURE: payment marked failed by the scenario"


class SimulationError(AnalysisError):
    """A scenario the service understood but cannot simulate (422)."""


@dataclass(frozen=True)
class Payment:
    id: str
    external_ref: str
    payer: str
    payee: str
    amount: int
    priority: int
    deadline_at: datetime | None
    # Arrival order: (0, created_at, id) for snapshot payments, (1, slot, n)
    # for generated ones, which are by definition newer than the snapshot.
    order: tuple
    status: str
    arrival_slot: int = 0
    generated: bool = False
    # The last slot that is still on time (None: no deadline). Only FEASIBLE_FIRST and the recovery
    # package read it; FIFO and PRIORITY never do.
    deadline_slot: int | None = None


@dataclass
class State:
    """One payment's changing state during a run."""

    status: str
    reason: str | None = None
    settled_slot: int | None = None
    settled_pass: int | None = None
    attempts: int = 0


@dataclass(frozen=True)
class Events:
    """What the disruptions do, by slot. An empty Events is the baseline."""

    shocks: dict[str, int] = field(default_factory=dict)  # bank -> amount removed at slot 0
    outages: dict[str, int] = field(default_factory=dict)  # bank -> first slot it is ACTIVE again
    failures: tuple[str, ...] = ()  # payments FAILED at slot 0
    delays: dict[str, int] = field(default_factory=dict)  # payment -> slot it is released
    arrivals: tuple[Payment, ...] = ()  # generated payments


@dataclass(frozen=True)
class Attempt:
    seq: int
    slot: int
    pass_no: int
    payment_id: str
    result: str  # SETTLED or QUEUED, as in settlement_attempts
    reason: str | None


@dataclass(frozen=True)
class Run:
    attempts: list[Attempt]
    states: dict[str, State]
    balances: dict[str, int]
    slots_run: list[int]


class Budget:
    def __init__(self, limit: int, max_work: int = MAX_WORK):
        self.limit, self.used = limit, 0
        self.max_work, self.work_done = max_work, 0

    def spend(self) -> None:
        self.used += 1
        if self.used > self.limit:
            raise SimulationError("simulation_too_large",
                                  f"the scenario needs more than {self.limit} settlement attempts",
                                  {"max_attempts": self.limit})

    def work(self, n: int = 1) -> None:
        """CPU bound of FEASIBLE_FIRST, which re-examines the waiting payments after every settlement."""
        self.work_done += n
        if self.work_done > self.max_work:
            raise SimulationError("simulation_too_large",
                                  f"FEASIBLE_FIRST needs more than {self.max_work} candidate checks for this scenario",
                                  {"max_work": self.max_work})


@dataclass(frozen=True)
class Gate:
    """Phase 7 rules that the real executor does not have; None everywhere in Phase 6.

    deps: payment -> the payments it waits for (a declared, modeled dependency). A payment is
    attempted only after every one of them is SETTLED (earlier in the same slot counts).
    capacity: at most this many settlements per slot.
    """

    deps: dict[str, tuple[str, ...]] = field(default_factory=dict)
    capacity: int | None = None


def strategy_key(strategy: str):
    """The planners of backend/internal/planner, as sort keys."""
    if strategy == "FIFO":
        return lambda p: p.order
    if strategy == "PRIORITY":
        # priority 5 first, earliest deadline first, no deadline last, then arrival
        return lambda p: (-p.priority, p.deadline_at is None, p.deadline_at or 0, p.order)
    if strategy == FEASIBLE_FIRST:
        return lambda p: p.order  # only orders the end-of-slot record; picks use feasible_first_key
    raise ValueError(f"unknown strategy {strategy}")


def feasible_first_key(p: Payment, slot: int, unblocks: int | None) -> tuple:
    """FEASIBLE_FIRST's choice among the payments that can settle right now (docs/phase7-plan.md).

    1. deadline slot reached (settling any later adds lateness)  2. higher priority
    3. earlier deadline slot, no deadline last  4. unblocks more waiting payments of its payee
    5. smaller amount  6. arrival order (which ends with the unique id).
    unblocks is None while only the first three criteria are compared.
    """
    due = p.deadline_slot is not None and p.deadline_slot <= slot
    deadline = (0, p.deadline_slot) if p.deadline_slot is not None else (1, 0)
    head = (0 if due else 1, -p.priority, deadline)
    return head if unblocks is None else (*head, -unblocks, p.amount, p.order)


def simulate(payments: list[Payment], balances: dict[str, int], banks: dict[str, tuple[str, str]],
             events: Events, strategy: str, horizon: int, budget: Budget, skip_quiet: bool = True,
             gate: Gate | None = None) -> Run:
    """Run one timeline. banks maps id -> (bank_code, status). Inputs are not modified.

    skip_quiet leaves out slots without an event: the previous run ended with a
    pass that settled nothing and nothing has changed since, so nothing new can
    settle. (skip_quiet=False exists so that a test can prove it.) A slot capacity
    breaks that argument (a new slot has new capacity), so with one every slot runs.

    FIFO and PRIORITY make passes in a fixed order until a pass settles nothing, like
    the batch runner. FEASIBLE_FIRST instead picks, again and again, the best payment
    that can settle right now, and records one not-settled attempt for each payment
    still waiting when nothing more can settle in the slot.
    """
    key = strategy_key(strategy)
    codes = {b: c for b, (c, _) in banks.items()}
    bank_status = {b: s for b, (_, s) in banks.items()}
    money = dict(balances)
    by_id = {p.id: p for p in payments}
    states = {p.id: State(p.status) for p in payments}
    attempts: list[Attempt] = []
    if gate is not None and gate.capacity is not None:
        skip_quiet = False

    # Slot 0: the disruptions strike before anything settles.
    for bank, amount in events.shocks.items():
        money[bank] -= amount
    for bank in events.outages:
        bank_status[bank] = "OFFLINE"
    for pid in events.failures:
        states[pid].status, states[pid].reason = FAILED, FAILURE_REASON
    for pid in events.delays:
        states[pid].status, states[pid].reason = HELD, HOLD_REASON

    event_slots = {0, *events.outages.values(), *events.delays.values(), *(p.arrival_slot for p in events.arrivals)}
    slots = sorted(s for s in event_slots if s < horizon) if skip_quiet else list(range(horizon))

    def blocked(p: Payment, settled_in_slot: int) -> tuple[str, str] | None:
        """(reason, detail) if p cannot settle now, as the executor would say it; None if it can."""
        for side, bank in (("PAYER", p.payer), ("PAYEE", p.payee)):
            if bank_status[bank] != "ACTIVE":
                r = f"{side}_BANK_NOT_ACTIVE: {side.lower()} bank {codes[bank]} is {bank_status[bank]}"
                return r, r
        if gate is not None:
            for dep in gate.deps.get(p.id, ()):
                dst = states.get(dep)
                if dst is None or dst.status != SETTLED:
                    ref = by_id[dep].external_ref if dep in by_id else dep
                    r = f"DEPENDENCY_NOT_SETTLED: waits for payment {ref}"
                    return r, r
            if gate.capacity is not None and settled_in_slot >= gate.capacity:
                r = f"SLOT_CAPACITY_REACHED: {gate.capacity} settlements in this slot"
                return r, r
        if money[p.payer] < p.amount:
            r = f"INSUFFICIENT_LIQUIDITY: payer {codes[p.payer]} needs {p.amount}"
            return r, f"{r}, available {money[p.payer]}"
        return None

    def settle(p: Payment, slot: int, pass_no: int) -> None:
        st = states[p.id]
        money[p.payer] -= p.amount
        money[p.payee] += p.amount
        st.status, st.reason, st.settled_slot, st.settled_pass = SETTLED, None, slot, pass_no
        attempts.append(Attempt(len(attempts) + 1, slot, pass_no, p.id, SETTLED, None))

    def not_settled(p: Payment, slot: int, pass_no: int, why: tuple[str, str]) -> None:
        st = states[p.id]
        st.status, st.reason = DELAYED, why[0]
        attempts.append(Attempt(len(attempts) + 1, slot, pass_no, p.id, QUEUED, why[1]))

    for slot in slots:
        for bank, back in events.outages.items():
            if back == slot:
                bank_status[bank] = banks[bank][1]
        for pid, release in events.delays.items():
            if release == slot:
                states[pid].status, states[pid].reason = QUEUED, RELEASE_REASON
        for p in events.arrivals:
            if p.arrival_slot != slot:
                continue
            by_id[p.id] = p
            states[p.id] = State(QUEUED)
            # The creation rule of POST /payments: payer is checked first.
            for side, bank in (("PAYER", p.payer), ("PAYEE", p.payee)):
                if bank_status[bank] != "ACTIVE":
                    states[p.id] = State(REJECTED, f"{side}_BANK_NOT_ACTIVE: {side.lower()} bank "
                                                   f"{codes[bank]} is {bank_status[bank]}")
                    break

        remaining = sorted((by_id[pid] for pid, st in states.items() if st.status in WAITING), key=key)
        if strategy == FEASIBLE_FIRST:
            _feasible_first_slot(remaining, slot, budget, money, blocked, settle, not_settled, states)
            continue
        pass_no = 0
        settled_in_slot = 0
        while remaining:
            pass_no += 1
            settled, waiting = 0, []
            for p in remaining:
                budget.spend()
                states[p.id].attempts += 1
                why = blocked(p, settled_in_slot)
                if why is None:
                    settle(p, slot, pass_no)
                    settled += 1
                    settled_in_slot += 1
                else:
                    not_settled(p, slot, pass_no, why)
                    waiting.append(p)
            if not settled:
                break
            remaining = waiting

    return Run(attempts, states, money, slots)


def _feasible_first_slot(remaining: list[Payment], slot: int, budget: Budget, money: dict[str, int],
                         blocked, settle, not_settled, states: dict[str, State]) -> None:
    waiting = list(remaining)  # arrival order
    by_payer: dict[str, list[Payment]] = {}
    for p in waiting:
        by_payer.setdefault(p.payer, []).append(p)
    pick_no = 0
    while waiting:
        budget.work(len(waiting))
        candidates = [p for p in waiting if blocked(p, pick_no) is None]
        if not candidates:
            break
        best_head = min(feasible_first_key(p, slot, None) for p in candidates)
        tied = [p for p in candidates if feasible_first_key(p, slot, None) == best_head]

        def unblocks(c: Payment) -> int:
            # Waiting payments of c's payee that are short of liquidity now and could pay after c settles.
            have = money[c.payee]
            out = by_payer.get(c.payee, ())
            budget.work(len(out) + 1)
            return sum(1 for q in out if q.id != c.id and have < q.amount <= have + c.amount)

        pick = min(tied, key=lambda p: feasible_first_key(p, slot, unblocks(p)) if len(tied) > 1
                   else feasible_first_key(p, slot, 0))
        budget.spend()
        states[pick.id].attempts += 1
        pick_no += 1
        settle(pick, slot, pick_no)
        waiting.remove(pick)
        by_payer[pick.payer].remove(pick)
    for p in waiting:  # still waiting: one not-settled attempt each, with the executor's reason
        budget.spend()
        states[p.id].attempts += 1
        not_settled(p, slot, pick_no + 1, blocked(p, pick_no))
