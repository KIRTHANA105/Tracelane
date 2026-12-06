-- ClearSet (SIMULATED). Clearing/settlement batches and every settlement attempt.
-- Batch membership (batch_payments) is added in Phase 3.
BEGIN;

CREATE TABLE settlement_batches (
    id           UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    batch_ref    TEXT        NOT NULL,
    strategy     TEXT        NOT NULL,
    status       TEXT        NOT NULL DEFAULT 'CREATED',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at   TIMESTAMPTZ NULL,
    completed_at TIMESTAMPTZ NULL,

    CONSTRAINT settlement_batches_batch_ref_key     UNIQUE (batch_ref),
    CONSTRAINT settlement_batches_batch_ref_not_blank CHECK (length(btrim(batch_ref)) BETWEEN 1 AND 100),
    CONSTRAINT settlement_batches_strategy_valid    CHECK (strategy IN (
        'FIFO', 'PRIORITY', 'FEASIBLE_FIRST', 'CP_SAT')),
    CONSTRAINT settlement_batches_status_valid      CHECK (status IN (
        'CREATED', 'CALCULATED', 'RUNNING', 'COMPLETED', 'FAILED')),
    CONSTRAINT settlement_batches_completed_after_start CHECK (
        completed_at IS NULL OR (started_at IS NOT NULL AND completed_at >= started_at)),
    -- A finished batch must have finish time; an unfinished one must not.
    CONSTRAINT settlement_batches_completion_consistent CHECK (
        (status IN ('COMPLETED', 'FAILED')) = (completed_at IS NOT NULL))
);

CREATE INDEX settlement_batches_status_idx     ON settlement_batches (status);
CREATE INDEX settlement_batches_created_at_idx ON settlement_batches (created_at);

CREATE TABLE settlement_attempts (
    id         UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    batch_id   UUID        NOT NULL REFERENCES settlement_batches (id) ON DELETE RESTRICT,
    payment_id UUID        NOT NULL REFERENCES payments (id) ON DELETE RESTRICT,
    attempt_no INT         NOT NULL,
    result     TEXT        NOT NULL,
    reason     TEXT        NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT settlement_attempts_payment_attempt_key UNIQUE (payment_id, attempt_no),
    CONSTRAINT settlement_attempts_attempt_no_positive CHECK (attempt_no >= 1),
    CONSTRAINT settlement_attempts_result_valid        CHECK (result IN (
        'SETTLED', 'QUEUED', 'FAILED', 'REJECTED')),
    -- Every non-successful attempt must say why (clear failure reasons).
    CONSTRAINT settlement_attempts_reason_required     CHECK (
        result = 'SETTLED' OR (reason IS NOT NULL AND length(btrim(reason)) > 0))
);

CREATE INDEX settlement_attempts_batch_idx   ON settlement_attempts (batch_id);
CREATE INDEX settlement_attempts_created_idx ON settlement_attempts (created_at);

COMMIT;
