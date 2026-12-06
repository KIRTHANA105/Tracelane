-- ClearSet (SIMULATED). Disruption scenarios and per-strategy results.
-- Scenarios run against snapshots and never modify baseline data.
BEGIN;

CREATE TABLE scenarios (
    id                UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    name              TEXT        NOT NULL,
    -- Plain UUID for now; a snapshots table and FK are added in Phase 6.
    base_snapshot_id  UUID        NOT NULL,
    disruption_config JSONB       NOT NULL DEFAULT '{}'::jsonb,
    optimizer_version TEXT        NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT scenarios_name_not_blank        CHECK (length(btrim(name)) BETWEEN 1 AND 200),
    CONSTRAINT scenarios_disruption_config_obj CHECK (jsonb_typeof(disruption_config) = 'object')
);

CREATE INDEX scenarios_base_snapshot_idx ON scenarios (base_snapshot_id);
CREATE INDEX scenarios_created_at_idx    ON scenarios (created_at);

CREATE TABLE scenario_results (
    id           UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    scenario_id  UUID        NOT NULL REFERENCES scenarios (id) ON DELETE RESTRICT,
    strategy     TEXT        NOT NULL,
    metrics_json JSONB       NOT NULL,
    schedule_json JSONB      NOT NULL,
    completed_at TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT scenario_results_strategy_valid CHECK (strategy IN (
        'FIFO', 'PRIORITY', 'FEASIBLE_FIRST', 'CP_SAT')),
    CONSTRAINT scenario_results_metrics_obj    CHECK (jsonb_typeof(metrics_json) = 'object'),
    CONSTRAINT scenario_results_schedule_shape CHECK (jsonb_typeof(schedule_json) IN ('object', 'array'))
);

-- Re-runs are allowed (replay), so no uniqueness on (scenario_id, strategy).
CREATE INDEX scenario_results_scenario_strategy_idx
    ON scenario_results (scenario_id, strategy, completed_at DESC);

COMMIT;
