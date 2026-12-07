BEGIN;

DROP TRIGGER settlement_attempts_no_truncate ON settlement_attempts;
DROP TRIGGER settlement_attempts_append_only ON settlement_attempts;
DROP INDEX settlement_attempts_batch_seq_idx;
ALTER TABLE settlement_attempts DROP CONSTRAINT settlement_attempts_seq_key;
ALTER TABLE settlement_attempts DROP COLUMN seq;

DROP TRIGGER batch_payments_no_truncate ON batch_payments;
DROP TRIGGER batch_payments_append_only ON batch_payments;
DROP TRIGGER batch_payments_guard_insert ON batch_payments;
DROP FUNCTION batch_payments_guard_insert();

DROP TRIGGER settlement_batches_guard_update ON settlement_batches;
DROP FUNCTION settlement_batches_guard_update();
DROP FUNCTION settlement_batch_transition_allowed(TEXT, TEXT);

ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_failure_length;
ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_failure_consistent;
ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_started_consistent;
ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_schedule_array;
ALTER TABLE settlement_batches DROP CONSTRAINT settlement_batches_calculation_consistent;
ALTER TABLE settlement_batches DROP COLUMN failure_reason;
ALTER TABLE settlement_batches DROP COLUMN schedule;
ALTER TABLE settlement_batches DROP COLUMN clearing_result;
ALTER TABLE settlement_batches DROP COLUMN calculated_at;

COMMIT;
