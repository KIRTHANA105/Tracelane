-- ClearSet (SIMULATED). Append-only double-entry ledger plus the database-level
-- financial invariants that the application must never be able to bypass:
--   1. Ledger rows are append-only (no UPDATE / DELETE / TRUNCATE).
--   2. Every ledger transaction has >= 2 entries and SUM(debits) = SUM(credits),
--      checked at COMMIT (deferred), so entries can be inserted one by one.
--   3. At most one SETTLEMENT ledger transaction per payment (no double debit).
--   4. A payment can only become SETTLED in the same DB transaction that records
--      its balanced SETTLEMENT ledger transaction for exactly the payment amount.
BEGIN;

-- Generic guard used by every append-only table (also audit_events, migration 7).
CREATE FUNCTION forbid_append_only_modification() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only: % is not allowed (record a compensating entry instead)',
        TG_TABLE_NAME, TG_OP
        USING ERRCODE = 'P0001', HINT = 'append_only_violation';
END;
$$;

-- The database, not the client, stamps ledger time. Because now() is fixed for
-- the whole transaction, created_at = now() identifies rows written in the
-- current transaction (used by invariant 4).
CREATE FUNCTION ledger_stamp_created_at() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.created_at := now();
    RETURN NEW;
END;
$$;

CREATE TABLE ledger_transactions (
    id               UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    payment_id       UUID        NULL REFERENCES payments (id) ON DELETE RESTRICT,
    transaction_type TEXT        NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT ledger_transactions_type_valid CHECK (transaction_type IN (
        'SETTLEMENT', 'COMPENSATION', 'LIQUIDITY_ADJUSTMENT')),
    CONSTRAINT ledger_transactions_payment_link CHECK (
        (transaction_type = 'SETTLEMENT'           AND payment_id IS NOT NULL) OR
        (transaction_type = 'LIQUIDITY_ADJUSTMENT' AND payment_id IS NULL) OR
        (transaction_type = 'COMPENSATION'))
);

-- Invariant 3: one settlement per payment.
CREATE UNIQUE INDEX ledger_transactions_one_settlement_per_payment
    ON ledger_transactions (payment_id) WHERE transaction_type = 'SETTLEMENT';
CREATE INDEX ledger_transactions_payment_idx    ON ledger_transactions (payment_id);
CREATE INDEX ledger_transactions_created_at_idx ON ledger_transactions (created_at);

CREATE TABLE ledger_entries (
    id                    UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    ledger_transaction_id UUID        NOT NULL REFERENCES ledger_transactions (id) ON DELETE RESTRICT,
    account_id            UUID        NOT NULL REFERENCES accounts (id) ON DELETE RESTRICT,
    debit_minor           BIGINT      NOT NULL DEFAULT 0,
    credit_minor          BIGINT      NOT NULL DEFAULT 0,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),

    -- Each entry is exactly one positive debit or one positive credit.
    CONSTRAINT ledger_entries_one_sided CHECK (
        (debit_minor > 0 AND credit_minor = 0) OR
        (debit_minor = 0 AND credit_minor > 0))
);

COMMENT ON COLUMN ledger_entries.debit_minor  IS 'Integer minor units (e.g. paise). Simulated.';
COMMENT ON COLUMN ledger_entries.credit_minor IS 'Integer minor units (e.g. paise). Simulated.';

CREATE INDEX ledger_entries_transaction_idx       ON ledger_entries (ledger_transaction_id);
CREATE INDEX ledger_entries_account_created_idx   ON ledger_entries (account_id, created_at);

-- Invariant 1: append-only.
CREATE TRIGGER ledger_transactions_stamp BEFORE INSERT ON ledger_transactions
    FOR EACH ROW EXECUTE FUNCTION ledger_stamp_created_at();
CREATE TRIGGER ledger_entries_stamp BEFORE INSERT ON ledger_entries
    FOR EACH ROW EXECUTE FUNCTION ledger_stamp_created_at();

CREATE TRIGGER ledger_transactions_append_only BEFORE UPDATE OR DELETE ON ledger_transactions
    FOR EACH ROW EXECUTE FUNCTION forbid_append_only_modification();
CREATE TRIGGER ledger_transactions_no_truncate BEFORE TRUNCATE ON ledger_transactions
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_append_only_modification();
CREATE TRIGGER ledger_entries_append_only BEFORE UPDATE OR DELETE ON ledger_entries
    FOR EACH ROW EXECUTE FUNCTION forbid_append_only_modification();
CREATE TRIGGER ledger_entries_no_truncate BEFORE TRUNCATE ON ledger_entries
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_append_only_modification();

-- Invariant 2: balanced, checked at COMMIT.
CREATE FUNCTION ledger_assert_balanced(tx_id UUID) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE
    n_entries INT;
    debits    NUMERIC;
    credits   NUMERIC;
BEGIN
    SELECT count(*), COALESCE(sum(debit_minor), 0), COALESCE(sum(credit_minor), 0)
      INTO n_entries, debits, credits
      FROM ledger_entries
     WHERE ledger_transaction_id = tx_id;

    IF n_entries < 2 THEN
        RAISE EXCEPTION 'ledger transaction % has % entries; at least 2 are required', tx_id, n_entries
            USING ERRCODE = 'check_violation', CONSTRAINT = 'ledger_transaction_balanced';
    END IF;
    IF debits <> credits THEN
        RAISE EXCEPTION 'ledger transaction % is unbalanced: debits % <> credits %', tx_id, debits, credits
            USING ERRCODE = 'check_violation', CONSTRAINT = 'ledger_transaction_balanced';
    END IF;
END;
$$;

CREATE FUNCTION ledger_entries_check_balanced() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM ledger_assert_balanced(NEW.ledger_transaction_id);
    RETURN NULL;
END;
$$;

CREATE FUNCTION ledger_transactions_check_balanced() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM ledger_assert_balanced(NEW.id);
    RETURN NULL;
END;
$$;

CREATE CONSTRAINT TRIGGER ledger_entries_balanced
    AFTER INSERT ON ledger_entries
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION ledger_entries_check_balanced();

-- Catches a ledger transaction committed with no entries at all.
CREATE CONSTRAINT TRIGGER ledger_transactions_balanced
    AFTER INSERT ON ledger_transactions
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION ledger_transactions_check_balanced();

-- Invariant 4: SETTLED requires a same-transaction SETTLEMENT ledger record.
CREATE FUNCTION payments_assert_settled_has_ledger() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    cur_status TEXT;
    amount     BIGINT;
    found_tx   BOOLEAN;
    debits     NUMERIC;
BEGIN
    -- Re-read: the row may have changed again later in this transaction.
    SELECT status, amount_minor INTO cur_status, amount FROM payments WHERE id = NEW.id;
    IF NOT FOUND OR cur_status <> 'SETTLED' THEN
        RETURN NULL;
    END IF;

    SELECT count(t.id) > 0, COALESCE(sum(e.debit_minor), 0)
      INTO found_tx, debits
      FROM ledger_transactions t
      LEFT JOIN ledger_entries e ON e.ledger_transaction_id = t.id
     WHERE t.payment_id = NEW.id
       AND t.transaction_type = 'SETTLEMENT'
       AND t.created_at = now();

    IF NOT found_tx THEN
        RAISE EXCEPTION 'payment % marked SETTLED without a SETTLEMENT ledger transaction in the same database transaction', NEW.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'payment_settled_requires_ledger';
    END IF;
    IF debits <> amount THEN
        RAISE EXCEPTION 'payment % SETTLEMENT ledger debits % do not equal payment amount %', NEW.id, debits, amount
            USING ERRCODE = 'check_violation', CONSTRAINT = 'payment_settled_requires_ledger';
    END IF;
    RETURN NULL;
END;
$$;

CREATE CONSTRAINT TRIGGER payments_settled_requires_ledger_ins
    AFTER INSERT ON payments
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW WHEN (NEW.status = 'SETTLED')
    EXECUTE FUNCTION payments_assert_settled_has_ledger();

CREATE CONSTRAINT TRIGGER payments_settled_requires_ledger_upd
    AFTER UPDATE OF status ON payments
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW WHEN (NEW.status = 'SETTLED' AND OLD.status IS DISTINCT FROM 'SETTLED')
    EXECUTE FUNCTION payments_assert_settled_has_ledger();

COMMIT;
