-- Reverts 000009. Ledger rows are append-only, so rows written while 000009 was
-- applied (the SIMFUND bank, its account, liquidity and compensation
-- transactions) stay behind as plain rows. Checks restored here are NOT VALID
-- where such rows could violate them; they still apply to every new row.
BEGIN;

DROP INDEX settlement_attempts_payment_idx;
ALTER TABLE settlement_attempts DROP CONSTRAINT settlement_attempts_result_valid;
ALTER TABLE settlement_attempts ADD CONSTRAINT settlement_attempts_result_valid CHECK (result IN (
    'SETTLED', 'QUEUED', 'FAILED', 'REJECTED')) NOT VALID;
ALTER TABLE settlement_attempts DROP CONSTRAINT settlement_attempts_pass_no_positive;
ALTER TABLE settlement_attempts DROP COLUMN pass_no;
DROP TABLE batch_payments;

-- payments guards: back to the 000008 definitions.
CREATE OR REPLACE FUNCTION payments_guard_insert() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status <> 'RECEIVED' THEN
        RAISE EXCEPTION 'a new payment must start in status RECEIVED, not %', NEW.status
            USING ERRCODE = 'check_violation', CONSTRAINT = 'payments_initial_status';
    END IF;
    RETURN NEW;
END;
$$;

CREATE OR REPLACE FUNCTION payments_guard_update() RETURNS trigger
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

-- ledger validity: back to "balanced" only (000003).
CREATE OR REPLACE FUNCTION ledger_entries_check_balanced() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM ledger_assert_balanced(NEW.ledger_transaction_id);
    RETURN NULL;
END;
$$;

CREATE OR REPLACE FUNCTION ledger_transactions_check_balanced() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM ledger_assert_balanced(NEW.id);
    RETURN NULL;
END;
$$;
DROP FUNCTION ledger_assert_valid(UUID);

DROP TRIGGER banks_guard_system_insert ON banks;
DROP TRIGGER banks_guard_system ON banks;
DROP FUNCTION banks_guard_system();
DROP TRIGGER accounts_guard_update ON accounts;
DROP TRIGGER accounts_guard_insert ON accounts;
DROP FUNCTION accounts_guard_update();
DROP FUNCTION accounts_guard_insert();
DROP TRIGGER ledger_entries_apply_balance ON ledger_entries;
DROP FUNCTION ledger_entries_apply_balance();

ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_description_required;
ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_description_length;
ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_compensates_iff_compensation;
ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_compensates_key;
ALTER TABLE ledger_transactions DROP COLUMN description;
ALTER TABLE ledger_transactions DROP COLUMN compensates_id;

DROP INDEX accounts_one_funding_source_per_currency;
ALTER TABLE accounts DROP CONSTRAINT accounts_available_non_negative;
-- NOT VALID: the former funding account may hold a negative balance.
ALTER TABLE accounts ADD CONSTRAINT accounts_available_non_negative CHECK (available_balance >= 0) NOT VALID;
ALTER TABLE accounts DROP CONSTRAINT accounts_kind_valid;
ALTER TABLE accounts DROP COLUMN kind;
ALTER TABLE banks DROP COLUMN is_system;

COMMIT;
