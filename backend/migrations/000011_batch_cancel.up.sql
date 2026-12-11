-- ClearSet (SIMULATED). Phase 3 step 5b: cancelling batches.
--   CREATED | CALCULATED -> CANCELLED (with a reason). A cancelled batch is
--   closed, so its payments can join another batch. completed_at records when
--   a batch closed (COMPLETED, FAILED or CANCELLED).
-- Marking a stale RUNNING batch FAILED needs no schema change (RUNNING -> FAILED
-- already exists); the API checks that no runner holds the batch's run lock.
BEGIN;

ALTER TABLE settlement_batches ADD COLUMN cancel_reason TEXT NULL;

ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_status_valid;
ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_status_valid CHECK (status IN (
    'CREATED', 'CALCULATED', 'RUNNING', 'COMPLETED', 'FAILED', 'CANCELLED'));

ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_completion_consistent;
ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_completion_consistent CHECK (
    (status IN ('COMPLETED', 'FAILED', 'CANCELLED')) = (completed_at IS NOT NULL));

-- A batch cancelled before it was calculated has no calculation and never started.
ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_completed_after_start;
ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_completed_after_start CHECK (
    completed_at IS NULL OR status = 'CANCELLED' OR (started_at IS NOT NULL AND completed_at >= started_at));

ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_calculation_consistent;
ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_calculation_consistent CHECK (
    (status <> 'CREATED' OR calculated_at IS NULL)
    AND (status NOT IN ('CALCULATED', 'RUNNING', 'COMPLETED', 'FAILED') OR calculated_at IS NOT NULL)
    AND (calculated_at IS NULL) = (clearing_result IS NULL)
    AND (calculated_at IS NULL) = (schedule IS NULL));

ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_cancel_consistent CHECK (
    (status = 'CANCELLED') = (cancel_reason IS NOT NULL));
ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_cancel_reason_length CHECK (
    cancel_reason IS NULL OR length(btrim(cancel_reason)) BETWEEN 1 AND 500);

CREATE OR REPLACE FUNCTION settlement_batch_transition_allowed(from_status TEXT, to_status TEXT) RETURNS BOOLEAN
LANGUAGE sql IMMUTABLE AS $$
    SELECT (from_status, to_status) IN (
        ('CREATED', 'CALCULATED'), ('CALCULATED', 'RUNNING'),
        ('RUNNING', 'COMPLETED'),  ('RUNNING', 'FAILED'),
        ('CREATED', 'CANCELLED'),  ('CALCULATED', 'CANCELLED'));
$$;

COMMIT;
