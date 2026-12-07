-- ClearSet (SIMULATED). Phase 3 step 5a: clearing / settlement batches.
--   * a batch stores its clearing calculation and its frozen schedule
--     (calculated once; the run uses the stored schedule -> deterministic)
--   * batch status graph enforced in the database (L14)
--   * batch membership fixed once the batch leaves CREATED; rows append-only
--   * settlement attempts get a strict execution order (seq) and are append-only
BEGIN;

ALTER TABLE settlement_batches ADD COLUMN calculated_at   TIMESTAMPTZ NULL;
ALTER TABLE settlement_batches ADD COLUMN clearing_result JSONB       NULL;
ALTER TABLE settlement_batches ADD COLUMN schedule        JSONB       NULL;
ALTER TABLE settlement_batches ADD COLUMN failure_reason  TEXT        NULL;

ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_calculation_consistent CHECK (
    (status = 'CREATED') = (calculated_at IS NULL)
    AND (calculated_at IS NULL) = (clearing_result IS NULL)
    AND (calculated_at IS NULL) = (schedule IS NULL));
ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_schedule_array CHECK (
    schedule IS NULL OR jsonb_typeof(schedule) = 'array');
ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_started_consistent CHECK (
    (status IN ('RUNNING', 'COMPLETED', 'FAILED')) = (started_at IS NOT NULL));
ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_failure_consistent CHECK (
    (status = 'FAILED') = (failure_reason IS NOT NULL));
ALTER TABLE settlement_batches ADD CONSTRAINT settlement_batches_failure_length CHECK (
    failure_reason IS NULL OR length(btrim(failure_reason)) BETWEEN 1 AND 1000);

CREATE FUNCTION settlement_batch_transition_allowed(from_status TEXT, to_status TEXT) RETURNS BOOLEAN
LANGUAGE sql IMMUTABLE AS $$
    SELECT (from_status, to_status) IN (
        ('CREATED', 'CALCULATED'), ('CALCULATED', 'RUNNING'),
        ('RUNNING', 'COMPLETED'),  ('RUNNING', 'FAILED'));
$$;

CREATE FUNCTION settlement_batches_guard_update() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.batch_ref IS DISTINCT FROM OLD.batch_ref OR NEW.strategy IS DISTINCT FROM OLD.strategy
       OR NEW.created_at IS DISTINCT FROM OLD.created_at
       OR (OLD.clearing_result IS NOT NULL AND NEW.clearing_result IS DISTINCT FROM OLD.clearing_result)
       OR (OLD.schedule IS NOT NULL AND NEW.schedule IS DISTINCT FROM OLD.schedule) THEN
        RAISE EXCEPTION 'batch %: batch_ref, strategy, created_at, and the stored calculation are immutable', OLD.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'settlement_batches_immutable_fields';
    END IF;
    -- Every update must be a step in the graph; a same-status update is not one.
    IF NOT settlement_batch_transition_allowed(OLD.status, NEW.status) THEN
        RAISE EXCEPTION 'batch %: status % -> % is not allowed', OLD.id, OLD.status, NEW.status
            USING ERRCODE = 'check_violation', CONSTRAINT = 'settlement_batches_status_transition';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER settlement_batches_guard_update BEFORE UPDATE ON settlement_batches
    FOR EACH ROW EXECUTE FUNCTION settlement_batches_guard_update();

-- Members can be added only while the batch is CREATED; rows are never changed.
CREATE FUNCTION batch_payments_guard_insert() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    st TEXT;
BEGIN
    SELECT status INTO st FROM settlement_batches WHERE id = NEW.batch_id;
    IF st IS DISTINCT FROM 'CREATED' THEN
        RAISE EXCEPTION 'batch %: members can be added only while CREATED (status is %)', NEW.batch_id, st
            USING ERRCODE = 'check_violation', CONSTRAINT = 'batch_payments_batch_open_for_members';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER batch_payments_guard_insert BEFORE INSERT ON batch_payments
    FOR EACH ROW EXECUTE FUNCTION batch_payments_guard_insert();
CREATE TRIGGER batch_payments_append_only BEFORE UPDATE OR DELETE ON batch_payments
    FOR EACH ROW EXECUTE FUNCTION forbid_append_only_modification();
CREATE TRIGGER batch_payments_no_truncate BEFORE TRUNCATE ON batch_payments
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_append_only_modification();

-- Attempts: strict order of execution (created_at is per transaction and can tie).
ALTER TABLE settlement_attempts ADD COLUMN seq BIGINT GENERATED ALWAYS AS IDENTITY;
ALTER TABLE settlement_attempts ADD CONSTRAINT settlement_attempts_seq_key UNIQUE (seq);
CREATE INDEX settlement_attempts_batch_seq_idx ON settlement_attempts (batch_id, seq);
CREATE TRIGGER settlement_attempts_append_only BEFORE UPDATE OR DELETE ON settlement_attempts
    FOR EACH ROW EXECUTE FUNCTION forbid_append_only_modification();
CREATE TRIGGER settlement_attempts_no_truncate BEFORE TRUNCATE ON settlement_attempts
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_append_only_modification();

COMMIT;
