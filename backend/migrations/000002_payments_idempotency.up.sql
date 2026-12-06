-- ClearSet (SIMULATED). Payments between fictional banks, and idempotency keys.
BEGIN;

CREATE TABLE payments (
    id            UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    external_ref  TEXT        NOT NULL,
    payer_bank_id UUID        NOT NULL REFERENCES banks (id) ON DELETE RESTRICT,
    payee_bank_id UUID        NOT NULL REFERENCES banks (id) ON DELETE RESTRICT,
    amount_minor  BIGINT      NOT NULL,
    currency      CHAR(3)     NOT NULL,
    priority      SMALLINT    NOT NULL DEFAULT 3,
    deadline_at   TIMESTAMPTZ NULL,
    status        TEXT        NOT NULL DEFAULT 'RECEIVED',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),

    -- Duplicate detection: a payer cannot reuse its own external reference.
    CONSTRAINT payments_payer_external_ref_key UNIQUE (payer_bank_id, external_ref),
    CONSTRAINT payments_external_ref_not_blank CHECK (length(btrim(external_ref)) BETWEEN 1 AND 100),
    CONSTRAINT payments_distinct_banks         CHECK (payer_bank_id <> payee_bank_id),
    CONSTRAINT payments_amount_positive        CHECK (amount_minor > 0),
    CONSTRAINT payments_currency_format        CHECK (currency ~ '^[A-Z]{3}$'),
    -- Priority 1 (lowest) .. 5 (most urgent).
    CONSTRAINT payments_priority_range         CHECK (priority BETWEEN 1 AND 5),
    CONSTRAINT payments_status_valid           CHECK (status IN (
        'RECEIVED', 'VALIDATED', 'QUEUED', 'SETTLED',
        'REJECTED', 'HELD', 'FAILED', 'DELAYED')),
    CONSTRAINT payments_updated_after_created  CHECK (updated_at >= created_at)
);

COMMENT ON COLUMN payments.amount_minor IS 'Integer minor units (e.g. paise). Simulated.';
COMMENT ON COLUMN payments.priority     IS '1 = lowest, 5 = most urgent.';

CREATE INDEX payments_status_idx          ON payments (status);
CREATE INDEX payments_payer_status_idx    ON payments (payer_bank_id, status);
CREATE INDEX payments_payee_status_idx    ON payments (payee_bank_id, status);
CREATE INDEX payments_created_at_idx      ON payments (created_at);
CREATE INDEX payments_deadline_at_idx     ON payments (deadline_at) WHERE deadline_at IS NOT NULL;

CREATE TABLE idempotency_keys (
    key                TEXT        PRIMARY KEY,
    request_hash       TEXT        NOT NULL,
    response_reference TEXT        NULL,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT idempotency_keys_key_length   CHECK (length(key) BETWEEN 1 AND 255),
    -- SHA-256 of the canonical request body, lowercase hex.
    CONSTRAINT idempotency_keys_hash_format  CHECK (request_hash ~ '^[0-9a-f]{64}$')
);

CREATE INDEX idempotency_keys_created_at_idx ON idempotency_keys (created_at);

COMMIT;
