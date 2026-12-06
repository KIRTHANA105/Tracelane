BEGIN;

DROP TRIGGER IF EXISTS payments_set_updated_at ON payments;
DROP TRIGGER IF EXISTS payments_guard_update ON payments;
DROP TRIGGER IF EXISTS payments_guard_insert ON payments;
DROP FUNCTION IF EXISTS payments_guard_update();
DROP FUNCTION IF EXISTS payments_guard_insert();
DROP FUNCTION IF EXISTS payment_transition_allowed(TEXT, TEXT);

ALTER TABLE payments DROP CONSTRAINT IF EXISTS payments_amount_max;
ALTER TABLE payments DROP CONSTRAINT IF EXISTS payments_status_reason_required;
ALTER TABLE payments DROP CONSTRAINT IF EXISTS payments_status_reason_length;
ALTER TABLE payments DROP COLUMN IF EXISTS status_reason;

DROP TRIGGER IF EXISTS banks_set_updated_at ON banks;
DROP TRIGGER IF EXISTS banks_guard_update ON banks;
DROP FUNCTION IF EXISTS banks_guard_update();
ALTER TABLE banks DROP CONSTRAINT IF EXISTS banks_updated_after_created;
ALTER TABLE banks DROP COLUMN IF EXISTS updated_at;

DROP FUNCTION IF EXISTS set_updated_at();

DROP INDEX IF EXISTS audit_events_entity_seq_idx;
ALTER TABLE audit_events DROP CONSTRAINT IF EXISTS audit_events_seq_key;
ALTER TABLE audit_events DROP COLUMN IF EXISTS seq;

COMMIT;
