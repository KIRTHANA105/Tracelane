-- ClearSet (SIMULATED). Phase 2: payment core.
--   * audit_events.seq   strict ordering for history (now() is equal for every
--                         row written in one transaction, so it cannot order them)
--   * payments.status_reason  why a payment is REJECTED / HELD / DELAYED / FAILED
--   * payment status transition graph enforced in the database (the Go state
--     machine is the primary check; this is defence in depth)
--   * payments start at RECEIVED; identity fields are immutable
--   * amount cap; updated_at maintained by the database
--   * banks.updated_at; bank_code immutable
BEGIN;

-- ---- audit ordering ---------------------------------------------------------
ALTER TABLE audit_events ADD COLUMN seq BIGINT GENERATED ALWAYS AS IDENTITY;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_seq_key UNIQUE (seq);
CREATE INDEX audit_events_entity_seq_idx ON audit_events (entity_type, entity_id, seq);

-- ---- shared: updated_at ------------------------------------------------------
CREATE FUNCTION set_updated_at() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated_at := now();
    RETURN NEW;
END;
$$;

-- ---- banks -------------------------------------------------------------------
ALTER TABLE banks ADD COLUMN updated_at TIMESTAMPTZ NOT NULL DEFAULT now();
ALTER TABLE banks ADD CONSTRAINT banks_updated_after_created CHECK (updated_at >= created_at);

CREATE FUNCTION banks_guard_update() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.bank_code IS DISTINCT FROM OLD.bank_code OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
        RAISE EXCEPTION 'bank % : bank_code and created_at are immutable', OLD.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'banks_immutable_fields';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER banks_guard_update BEFORE UPDATE ON banks
    FOR EACH ROW EXECUTE FUNCTION banks_guard_update();
CREATE TRIGGER banks_set_updated_at BEFORE UPDATE ON banks
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- ---- payments: columns and checks -------------------------------------------
ALTER TABLE payments ADD COLUMN status_reason TEXT NULL;
ALTER TABLE payments ADD CONSTRAINT payments_status_reason_length
    CHECK (status_reason IS NULL OR length(btrim(status_reason)) BETWEEN 1 AND 500);
-- Clear failure reasons: these states must say why.
ALTER TABLE payments ADD CONSTRAINT payments_status_reason_required
    CHECK (status NOT IN ('REJECTED', 'HELD', 'DELAYED', 'FAILED') OR status_reason IS NOT NULL);
-- 10^15 minor units: far below int64 overflow when summed, and below 2^53 so
-- JavaScript clients never lose precision.
ALTER TABLE payments ADD CONSTRAINT payments_amount_max CHECK (amount_minor <= 1000000000000000);

-- ---- payments: transition graph ---------------------------------------------
-- Single SQL definition of the allowed graph. The Go state machine must match
-- it exactly; a test compares the two for all 64 (from, to) pairs.
CREATE FUNCTION payment_transition_allowed(from_status TEXT, to_status TEXT) RETURNS BOOLEAN
LANGUAGE sql IMMUTABLE AS $$
    SELECT (from_status, to_status) IN (
        ('RECEIVED',  'VALIDATED'), ('RECEIVED',  'REJECTED'),
        ('VALIDATED', 'QUEUED'),    ('VALIDATED', 'REJECTED'),
        ('QUEUED',    'SETTLED'),   ('QUEUED',    'HELD'),     ('QUEUED',  'DELAYED'),
        ('QUEUED',    'FAILED'),    ('QUEUED',    'REJECTED'),
        ('HELD',      'QUEUED'),    ('HELD',      'FAILED'),   ('HELD',    'REJECTED'),
        ('DELAYED',   'QUEUED'),    ('DELAYED',   'HELD'),     ('DELAYED', 'SETTLED'),
        ('DELAYED',   'FAILED')
    );
$$;

CREATE FUNCTION payments_guard_insert() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status <> 'RECEIVED' THEN
        RAISE EXCEPTION 'a new payment must start in status RECEIVED, not %', NEW.status
            USING ERRCODE = 'check_violation', CONSTRAINT = 'payments_initial_status';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION payments_guard_update() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.external_ref  IS DISTINCT FROM OLD.external_ref
    OR NEW.payer_bank_id IS DISTINCT FROM OLD.payer_bank_id
    OR NEW.payee_bank_id IS DISTINCT FROM OLD.payee_bank_id
    OR NEW.amount_minor  IS DISTINCT FROM OLD.amount_minor
    OR NEW.currency      IS DISTINCT FROM OLD.currency
    OR NEW.created_at    IS DISTINCT FROM OLD.created_at THEN
        RAISE EXCEPTION 'payment %: external_ref, banks, amount, currency and created_at are immutable', OLD.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'payments_immutable_fields';
    END IF;
    IF NEW.status IS DISTINCT FROM OLD.status
       AND NOT payment_transition_allowed(OLD.status, NEW.status) THEN
        RAISE EXCEPTION 'payment %: transition % -> % is not allowed', OLD.id, OLD.status, NEW.status
            USING ERRCODE = 'check_violation', CONSTRAINT = 'payments_status_transition';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER payments_guard_insert BEFORE INSERT ON payments
    FOR EACH ROW EXECUTE FUNCTION payments_guard_insert();
CREATE TRIGGER payments_guard_update BEFORE UPDATE ON payments
    FOR EACH ROW EXECUTE FUNCTION payments_guard_update();
CREATE TRIGGER payments_set_updated_at BEFORE UPDATE ON payments
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

COMMIT;
