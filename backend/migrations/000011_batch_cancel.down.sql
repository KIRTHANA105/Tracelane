-- Reverts 000011. CANCELLED batches written meanwhile stay as rows; the
-- restored checks are NOT VALID so they still apply to every new row.
BEGIN;

CREATE OR REPLACE FUNCTION settlement_batch_transition_allowed(from_status TEXT, to_status TEXT) RETURNS BOOLEAN
LANGUAGE sql IMMUTABLE AS $$
    SELECT (from_status, to_status) IN (
        ('CREATED', 'CALCULATED'), ('CALCULATED', 'RUNNING'),
        ('RUNNING', 'COMPLETED'),  ('RUNNING', 'FAILED'));
$$;

ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_cancel_reason_length;
ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_cancel_consistent;

ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_calculation_consistent;
ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_calculation_consistent CHECK (
    (status = 'CREATED') = (calculated_at IS NULL)
    AND (calculated_at IS NULL) = (clearing_result IS NULL)
    AND (calculated_at IS NULL) = (schedule IS NULL)) NOT VALID;

ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_completed_after_start;
ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_completed_after_start CHECK (
    completed_at IS NULL OR (started_at IS NOT NULL AND completed_at >= started_at)) NOT VALID;

ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_completion_consistent;
ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_completion_consistent CHECK (
    (status IN ('COMPLETED', 'FAILED')) = (completed_at IS NOT NULL)) NOT VALID;

ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_status_valid;
ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_status_valid CHECK (status IN (
    'CREATED', 'CALCULATED', 'RUNNING', 'COMPLETED', 'FAILED')) NOT VALID;

ALTER TABLE settlement_batches DROP COLUMN cancel_reason;

COMMIT;
