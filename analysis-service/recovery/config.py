"""Request schema of POST /v1/recover. Strict like the rest of the service: unknown fields are
rejected, numbers must be JSON integers, and every model is frozen."""

from __future__ import annotations

from typing import Annotated

from pydantic import Field, StrictBool, StrictInt

from app.schemas import (INT64_MAX, MAX_DISRUPTIONS, MAX_HORIZON_SLOTS, Disruption, Frozen, Id, SlotCount,
                         Snapshot)

MAX_DEPENDENCIES = 200
MAX_REQUIREMENTS = 100
MAX_WEIGHT = 100_000

# Deterministic-time budget of the solver, in thousandths of a CP-SAT "deterministic time" unit
# (not seconds: on the development laptop one unit took about 3.5-7 s of wall time). Chosen by
# measurement: see docs/phase7-plan.md, "Measured solve times".
DEFAULT_DETERMINISTIC_BUDGET_MILLI = 800
MIN_DETERMINISTIC_BUDGET_MILLI = 10
MAX_DETERMINISTIC_BUDGET_MILLI = 2_000
# Safety ceiling only, shared by every solve of one request. Normal solves end on the budget.
DEFAULT_WALL_SECONDS = 15
MAX_WALL_SECONDS = 15

Weight = Annotated[StrictInt, Field(ge=0, le=MAX_WEIGHT)]


class Dependency(Frozen):
    """payment_id may settle only after depends_on_payment_id has settled (earlier in the order)."""

    payment_id: Id
    depends_on_payment_id: Id


class Requirement(Frozen):
    """payment_id must settle, by slot by_slot if given (otherwise anywhere in the horizon)."""

    payment_id: Id
    by_slot: Annotated[StrictInt, Field(ge=0, le=MAX_HORIZON_SLOTS - 1)] | None = None


class RecoveryConfig(Frozen):
    dependencies: Annotated[list[Dependency], Field(max_length=MAX_DEPENDENCIES)] = []
    required: Annotated[list[Requirement], Field(max_length=MAX_REQUIREMENTS)] = []
    # Every payment whose deadline slot falls inside the horizon must settle by it.
    hard_deadlines: StrictBool = False
    slot_capacity: Annotated[StrictInt, Field(ge=1, le=1_000)] | None = None


class Weights(Frozen):
    delay: Weight = 1
    lateness: Weight = 10
    liquidity: Weight = 1
    unsettled: Weight = 1_000


class Settings(Frozen):
    weights: Weights = Weights()
    deterministic_budget_milli: Annotated[StrictInt, Field(ge=MIN_DETERMINISTIC_BUDGET_MILLI,
                                                           le=MAX_DETERMINISTIC_BUDGET_MILLI)] = \
        DEFAULT_DETERMINISTIC_BUDGET_MILLI
    max_wall_seconds: Annotated[StrictInt, Field(ge=1, le=MAX_WALL_SECONDS)] = DEFAULT_WALL_SECONDS


class RecoverRequest(Frozen):
    snapshot: Snapshot
    seed: Annotated[StrictInt, Field(ge=0, le=INT64_MAX)]
    horizon_slots: SlotCount = 10
    slot_minutes: Annotated[StrictInt, Field(ge=1, le=1440)] = 60
    disruptions: Annotated[list[Disruption], Field(max_length=MAX_DISRUPTIONS)] = []
    recovery: RecoveryConfig = RecoveryConfig()
    settings: Settings = Settings()
