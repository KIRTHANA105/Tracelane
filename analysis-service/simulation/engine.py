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
    def __init__(self, limit: int):
        self.limit, self.used = limit, 0

    def spend(self) -> None:
        self.used += 1
        if self.used > self.limit:
            raise SimulationError("simulation_too_large",
                                  f"the scenario needs more than {self.limit} settlement attempts",
                                  {"max_attempts": self.limit})


def strategy_key(strategy: str):
    """The planners of backend/internal/planner, as sort keys."""
    if strategy == "FIFO":
        return lambda p: p.order
    if strategy == "PRIORITY":
        # priority 5 first, earliest deadline first, no deadline last, then arrival
        return lambda p: (-p.priority, p.deadline_at is None, p.deadline_at or 0, p.order)
    raise ValueError(f"unknown strategy {strategy}")


def simulate(payments: list[Payment], balances: dict[str, int], banks: dict[str, tuple[str, str]],
             events: Events, strategy: str, horizon: int, budget: Budget, skip_quiet: bool = True) -> Run:
    """Run one timeline. banks maps id -> (bank_code, status). Inputs are not modified.

    skip_quiet leaves out slots without an event: the previous run ended with a
    pass that settled nothing and nothing has changed since, so nothing new can
    settle. (skip_quiet=False exists so that a test can prove it.)
    """
    key = strategy_key(strategy)
    codes = {b: c for b, (c, _) in banks.items()}
    bank_status = {b: s for b, (_, s) in banks.items()}
    money = dict(balances)
    by_id = {p.id: p for p in payments}
    states = {p.id: State(p.status) for p in payments}
    attempts: list[Attempt] = []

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
        pass_no = 0
        while remaining:
            pass_no += 1
            settled, waiting = 0, []
            for p in remaining:
                budget.spend()
                st = states[p.id]
                st.attempts += 1
                reason = detail = None
                for side, bank in (("PAYER", p.payer), ("PAYEE", p.payee)):
                    if bank_status[bank] != "ACTIVE":
                        reason = detail = (f"{side}_BANK_NOT_ACTIVE: {side.lower()} bank "
                                           f"{codes[bank]} is {bank_status[bank]}")
                        break
                if reason is None and money[p.payer] < p.amount:
                    reason = f"INSUFFICIENT_LIQUIDITY: payer {codes[p.payer]} needs {p.amount}"
                    detail = f"{reason}, available {money[p.payer]}"
                if reason is None:
                    money[p.payer] -= p.amount
                    money[p.payee] += p.amount
                    st.status, st.reason, st.settled_slot, st.settled_pass = SETTLED, None, slot, pass_no
                    settled += 1
                    attempts.append(Attempt(len(attempts) + 1, slot, pass_no, p.id, SETTLED, None))
                else:
                    st.status, st.reason = DELAYED, reason
                    waiting.append(p)
                    attempts.append(Attempt(len(attempts) + 1, slot, pass_no, p.id, QUEUED, detail))
            if not settled:
                break
            remaining = waiting

    return Run(attempts, states, money, slots)
