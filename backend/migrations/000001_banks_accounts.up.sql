-- ClearSet (SIMULATED). Fictional banks and their settlement accounts.
-- Money is stored as BIGINT minor units (paise for INR). Never floats.
BEGIN;

CREATE TABLE banks (
    id         UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    bank_code  TEXT        NOT NULL,
    name       TEXT        NOT NULL,
    status     TEXT        NOT NULL DEFAULT 'ACTIVE',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT banks_bank_code_key    UNIQUE (bank_code),
    CONSTRAINT banks_bank_code_format CHECK (bank_code ~ '^[A-Z0-9]{4,11}$'),
    CONSTRAINT banks_name_not_blank   CHECK (length(btrim(name)) BETWEEN 1 AND 200),
    CONSTRAINT banks_status_valid     CHECK (status IN ('ACTIVE', 'PAUSED', 'OFFLINE'))
);

CREATE INDEX banks_status_idx ON banks (status);

CREATE TABLE accounts (
    id                UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    bank_id           UUID        NOT NULL REFERENCES banks (id) ON DELETE RESTRICT,
    currency          CHAR(3)     NOT NULL,
    available_balance BIGINT      NOT NULL DEFAULT 0,
    reserved_balance  BIGINT      NOT NULL DEFAULT 0,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),

    -- One settlement account per bank per currency.
    CONSTRAINT accounts_bank_currency_key       UNIQUE (bank_id, currency),
    CONSTRAINT accounts_currency_format         CHECK (currency ~ '^[A-Z]{3}$'),
    -- Hard rule: balances can never go negative.
    CONSTRAINT accounts_available_non_negative  CHECK (available_balance >= 0),
    CONSTRAINT accounts_reserved_non_negative   CHECK (reserved_balance >= 0)
);

COMMENT ON COLUMN accounts.available_balance IS 'Integer minor units (e.g. paise). Simulated.';
COMMENT ON COLUMN accounts.reserved_balance  IS 'Integer minor units (e.g. paise). Simulated.';

COMMIT;
