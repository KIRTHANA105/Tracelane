-- ClearSet (SIMULATED). Results of matching simulated external records against
-- internal payments.
BEGIN;

CREATE TABLE reconciliation_records (
    id               UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    -- NULL when the external record has no matching internal payment.
    payment_id       UUID        NULL REFERENCES payments (id) ON DELETE RESTRICT,
    source_system    TEXT        NOT NULL,
    external_status  TEXT        NULL,
    matched_status   TEXT        NOT NULL,
    discrepancy_code TEXT        NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT reconciliation_records_source_not_blank CHECK (length(btrim(source_system)) BETWEEN 1 AND 100),
    CONSTRAINT reconciliation_records_matched_status_valid CHECK (matched_status IN (
        'MATCHED', 'MISMATCHED', 'MISSING_INTERNAL', 'MISSING_EXTERNAL', 'DUPLICATE')),
    -- A discrepancy code is present exactly when the record did not match.
    CONSTRAINT reconciliation_records_discrepancy_consistent CHECK (
        (matched_status = 'MATCHED') = (discrepancy_code IS NULL)),
    -- An externally reported record that is missing internally cannot point at a payment.
    CONSTRAINT reconciliation_records_missing_internal_unlinked CHECK (
        matched_status <> 'MISSING_INTERNAL' OR payment_id IS NULL)
);

CREATE INDEX reconciliation_records_payment_idx ON reconciliation_records (payment_id);
CREATE INDEX reconciliation_records_discrepancy_idx
    ON reconciliation_records (matched_status, created_at) WHERE matched_status <> 'MATCHED';

COMMIT;
