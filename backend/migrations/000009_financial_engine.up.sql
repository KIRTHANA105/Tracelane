-- ClearSet (SIMULATED). Phase 3: financial engine. See docs/phase3-summary.md.
--   * system bank SIMFUND + one FUNDING_SOURCE account per currency: liquidity
--     top-ups are balanced double entries; all balances sum to 0
--   * balances change ONLY through ledger entries (trigger), accounts open at 0
--   * one deferred validity check per ledger transaction: balanced, plus the
--     shape of SETTLEMENT, LIQUIDITY_ADJUSTMENT and COMPENSATION transactions
--   * compensations exactly mirror their original, at most once
--   * a DELAYED payment's reason may change without a status change; no other status
--   * batch_payments; settlement_attempts.pass_no and result SKIPPED
BEGIN;

-- ---- system bank and account kinds -------------------------------------------
ALTER TABLE banks ADD COLUMN is_system BOOLEAN NOT NULL DEFAULT false;

ALTER TABLE accounts ADD COLUMN kind TEXT NOT NULL DEFAULT 'PARTICIPANT';
ALTER TABLE accounts ADD CONSTRAINT accounts_kind_valid CHECK (kind IN ('PARTICIPANT', 'FUNDING_SOURCE'));
-- The funding source issues simulated money, so its balance is minus everything
-- issued and may be negative. Participant balances can never be negative.
ALTER TABLE accounts DROP CONSTRAINT accounts_available_non_negative;
CREATE UNIQUE INDEX accounts_one_funding_source_per_currency ON accounts (currency) WHERE kind = 'FUNDING_SOURCE';

-- Seed the system bank (idempotent, so up -> down -> up keeps the same rows).
DO $$
DECLARE
    existing UUID;
BEGIN
    SELECT id INTO existing FROM banks WHERE bank_code = 'SIMFUND';
    IF existing IS NULL THEN
        INSERT INTO banks (bank_code, name, is_system)
        VALUES ('SIMFUND', 'Simulated Funding Source (system)', true);
    ELSIF EXISTS (SELECT 1 FROM payments WHERE existing IN (payer_bank_id, payee_bank_id)) THEN
        RAISE EXCEPTION 'bank code SIMFUND is reserved for the simulated funding source, but a participant bank uses it';
    ELSE
        UPDATE banks SET is_system = true WHERE id = existing;
    END IF;
END;
$$;
INSERT INTO accounts (bank_id, currency)
SELECT id, 'INR' FROM banks WHERE bank_code = 'SIMFUND'
ON CONFLICT ON CONSTRAINT accounts_bank_currency_key DO NOTHING;
UPDATE accounts SET kind = 'FUNDING_SOURCE'
 WHERE bank_id = (SELECT id FROM banks WHERE bank_code = 'SIMFUND');
-- Added after the seed: after a down/up cycle the funding account already
-- holds a negative balance and only now has kind FUNDING_SOURCE again.
ALTER TABLE accounts ADD CONSTRAINT accounts_available_non_negative
    CHECK (kind = 'FUNDING_SOURCE' OR available_balance >= 0);

-- ---- ledger columns ----------------------------------------------------------
ALTER TABLE ledger_transactions ADD COLUMN compensates_id UUID NULL REFERENCES ledger_transactions (id) ON DELETE RESTRICT;
ALTER TABLE ledger_transactions ADD COLUMN description TEXT NULL;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_compensates_key UNIQUE (compensates_id);
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_compensates_iff_compensation
    CHECK ((transaction_type = 'COMPENSATION') = (compensates_id IS NOT NULL)) NOT VALID;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_description_length
    CHECK (description IS NULL OR length(btrim(description)) BETWEEN 1 AND 500);
-- Corrections and liquidity changes must say why. Both checks are NOT VALID:
-- they apply to every new row, but rows written before this migration cannot
-- be backfilled because the ledger is append-only.
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_description_required
    CHECK (transaction_type = 'SETTLEMENT' OR description IS NOT NULL) NOT VALID;

-- ---- carry over balances that have no ledger behind them ---------------------
-- Before this migration balances could be written directly (Phase 1 fixtures).
-- Record one opening LIQUIDITY_ADJUSTMENT per such account so that afterwards
-- every balance equals its ledger history. Balances themselves do not change.
DO $$
DECLARE
    r       RECORD;
    fund    UUID;
    tx      UUID;
    diff    BIGINT;
BEGIN
    FOR r IN
        SELECT a.id, a.currency, a.available_balance,
               COALESCE((SELECT sum(e.credit_minor - e.debit_minor) FROM ledger_entries e WHERE e.account_id = a.id), 0) AS ledger_sum
          FROM accounts a
         WHERE a.kind = 'PARTICIPANT'
         ORDER BY a.id
    LOOP
        diff := r.available_balance - r.ledger_sum;
        CONTINUE WHEN diff = 0;
        SELECT id INTO fund FROM accounts WHERE kind = 'FUNDING_SOURCE' AND currency = r.currency;
        IF fund IS NULL THEN
            RAISE EXCEPTION 'no funding source account for currency %', r.currency;
        END IF;
        INSERT INTO ledger_transactions (transaction_type, description)
        VALUES ('LIQUIDITY_ADJUSTMENT', 'Opening balance carried over by migration 000009 (simulated)')
        RETURNING id INTO tx;
        IF diff > 0 THEN
            INSERT INTO ledger_entries (ledger_transaction_id, account_id, debit_minor)  VALUES (tx, fund, diff);
            INSERT INTO ledger_entries (ledger_transaction_id, account_id, credit_minor) VALUES (tx, r.id, diff);
        ELSE
            INSERT INTO ledger_entries (ledger_transaction_id, account_id, debit_minor)  VALUES (tx, r.id, -diff);
            INSERT INTO ledger_entries (ledger_transaction_id, account_id, credit_minor) VALUES (tx, fund, -diff);
        END IF;
    END LOOP;
    -- Funding accounts: balance := their ledger history (minus all money issued).
    UPDATE accounts a
       SET available_balance = COALESCE((SELECT sum(e.credit_minor - e.debit_minor) FROM ledger_entries e WHERE e.account_id = a.id), 0)
     WHERE a.kind = 'FUNDING_SOURCE';
END;
$$;

-- ---- balances change only through the ledger (L2) -----------------------------
CREATE FUNCTION ledger_entries_apply_balance() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE accounts
       SET available_balance = available_balance + NEW.credit_minor - NEW.debit_minor
     WHERE id = NEW.account_id;
    RETURN NULL;
END;
$$;

CREATE TRIGGER ledger_entries_apply_balance AFTER INSERT ON ledger_entries
    FOR EACH ROW EXECUTE FUNCTION ledger_entries_apply_balance();

CREATE FUNCTION accounts_guard_insert() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    sys BOOLEAN;
BEGIN
    IF NEW.available_balance <> 0 OR NEW.reserved_balance <> 0 THEN
        RAISE EXCEPTION 'accounts open with a zero balance; money enters only through ledger entries'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'accounts_opening_balance_zero';
    END IF;
    SELECT is_system INTO sys FROM banks WHERE id = NEW.bank_id;
    IF sys IS NOT NULL AND (sys <> (NEW.kind = 'FUNDING_SOURCE')) THEN
        RAISE EXCEPTION 'only the system bank holds FUNDING_SOURCE accounts, and it holds no others'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'accounts_kind_matches_bank';
    END IF;
    RETURN NEW;
END;
$$;

-- pg_trigger_depth() is 1 for a direct UPDATE and 2 when the UPDATE comes from
-- ledger_entries_apply_balance, the only path allowed to move a balance.
CREATE FUNCTION accounts_guard_update() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.available_balance IS DISTINCT FROM OLD.available_balance
        OR NEW.reserved_balance IS DISTINCT FROM OLD.reserved_balance)
       AND pg_trigger_depth() < 2 THEN
        RAISE EXCEPTION 'account %: balances change only through ledger entries', OLD.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'accounts_balance_via_ledger';
    END IF;
    IF NEW.reserved_balance IS DISTINCT FROM OLD.reserved_balance THEN
        RAISE EXCEPTION 'account %: reserved_balance is not used yet and stays 0', OLD.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'accounts_balance_via_ledger';
    END IF;
    IF NEW.bank_id IS DISTINCT FROM OLD.bank_id OR NEW.currency IS DISTINCT FROM OLD.currency
       OR NEW.kind IS DISTINCT FROM OLD.kind OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
        RAISE EXCEPTION 'account %: bank_id, currency, kind and created_at are immutable', OLD.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'accounts_immutable_fields';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER accounts_guard_insert BEFORE INSERT ON accounts
    FOR EACH ROW EXECUTE FUNCTION accounts_guard_insert();
CREATE TRIGGER accounts_guard_update BEFORE UPDATE ON accounts
    FOR EACH ROW EXECUTE FUNCTION accounts_guard_update();

-- System banks are fixed: no renames or status changes.
CREATE FUNCTION banks_guard_system() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.is_system OR NEW.is_system THEN
        RAISE EXCEPTION 'bank %: the system bank cannot be created or changed', NEW.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'banks_system_immutable';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER banks_guard_system BEFORE UPDATE ON banks
    FOR EACH ROW EXECUTE FUNCTION banks_guard_system();
CREATE TRIGGER banks_guard_system_insert BEFORE INSERT ON banks
    FOR EACH ROW WHEN (NEW.is_system) EXECUTE FUNCTION banks_guard_system();

-- ---- one deferred validity check per ledger transaction ----------------------
CREATE FUNCTION ledger_assert_valid(tx_id UUID) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE
    t        RECORD;
    p        RECORD;
    o        RECORD;
    n        INT;
    ok       BOOLEAN;
BEGIN
    -- 1. Balanced, at least two entries (Phase 1 rule).
    PERFORM ledger_assert_balanced(tx_id);

    SELECT id, transaction_type, payment_id, compensates_id INTO t FROM ledger_transactions WHERE id = tx_id;
    SELECT count(*) INTO n FROM ledger_entries WHERE ledger_transaction_id = tx_id;

    IF t.transaction_type = 'SETTLEMENT' THEN
        -- 2. L7: exactly a payer debit and a payee credit of the payment amount,
        --    and the payment is SETTLED when the transaction commits.
        SELECT status, amount_minor, payer_bank_id, payee_bank_id, currency INTO p FROM payments WHERE id = t.payment_id;
        IF p.status IS DISTINCT FROM 'SETTLED' THEN
            RAISE EXCEPTION 'SETTLEMENT ledger transaction % requires its payment % to be SETTLED in the same database transaction', tx_id, t.payment_id
                USING ERRCODE = 'check_violation', CONSTRAINT = 'ledger_settlement_requires_settled';
        END IF;
        SELECT n = 2
           AND bool_or(a.bank_id = p.payer_bank_id AND e.debit_minor  = p.amount_minor)
           AND bool_or(a.bank_id = p.payee_bank_id AND e.credit_minor = p.amount_minor)
           AND bool_and(a.currency = p.currency AND a.kind = 'PARTICIPANT')
          INTO ok
          FROM ledger_entries e JOIN accounts a ON a.id = e.account_id
         WHERE e.ledger_transaction_id = tx_id;
        IF NOT ok THEN
            RAISE EXCEPTION 'SETTLEMENT ledger transaction % must be exactly one payer debit and one payee credit of the payment amount', tx_id
                USING ERRCODE = 'check_violation', CONSTRAINT = 'ledger_settlement_legs';
        END IF;

    ELSIF t.transaction_type = 'LIQUIDITY_ADJUSTMENT' THEN
        -- 3. L11: one participant account against the funding source, same currency.
        SELECT n = 2
           AND count(*) FILTER (WHERE a.kind = 'FUNDING_SOURCE') = 1
           AND count(*) FILTER (WHERE a.kind = 'PARTICIPANT') = 1
           AND count(DISTINCT a.currency) = 1
          INTO ok
          FROM ledger_entries e JOIN accounts a ON a.id = e.account_id
         WHERE e.ledger_transaction_id = tx_id;
        IF NOT ok THEN
            RAISE EXCEPTION 'LIQUIDITY_ADJUSTMENT % must move money between one participant account and the funding source', tx_id
                USING ERRCODE = 'check_violation', CONSTRAINT = 'ledger_liquidity_shape';
        END IF;

    ELSIF t.transaction_type = 'COMPENSATION' THEN
        -- 4. L10: the exact mirror of a non-compensation original, same payment.
        SELECT transaction_type, payment_id INTO o FROM ledger_transactions WHERE id = t.compensates_id;
        IF o.transaction_type = 'COMPENSATION' THEN
            RAISE EXCEPTION 'COMPENSATION % cannot compensate another compensation', tx_id
                USING ERRCODE = 'check_violation', CONSTRAINT = 'ledger_compensation_target';
        END IF;
        SELECT o.payment_id IS NOT DISTINCT FROM t.payment_id
           AND (SELECT array_agg(account_id::text || ':' || credit_minor || ':' || debit_minor
                                 ORDER BY account_id::text || ':' || credit_minor || ':' || debit_minor)
                  FROM ledger_entries WHERE ledger_transaction_id = t.compensates_id)
             = (SELECT array_agg(account_id::text || ':' || debit_minor || ':' || credit_minor
                                 ORDER BY account_id::text || ':' || debit_minor || ':' || credit_minor)
                  FROM ledger_entries WHERE ledger_transaction_id = tx_id)
          INTO ok;
        IF NOT ok THEN
            RAISE EXCEPTION 'COMPENSATION % must exactly mirror ledger transaction % (same accounts and amounts, debits and credits swapped, same payment)', tx_id, t.compensates_id
                USING ERRCODE = 'check_violation', CONSTRAINT = 'ledger_compensation_mirror';
        END IF;
    END IF;
END;
$$;

CREATE OR REPLACE FUNCTION ledger_entries_check_balanced() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM ledger_assert_valid(NEW.ledger_transaction_id);
    RETURN NULL;
END;
$$;

CREATE OR REPLACE FUNCTION ledger_transactions_check_balanced() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM ledger_assert_valid(NEW.id);
    RETURN NULL;
END;
$$;

-- ---- payments: system bank, reason changes -----------------------------------
CREATE OR REPLACE FUNCTION payments_guard_insert() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status <> 'RECEIVED' THEN
        RAISE EXCEPTION 'a new payment must start in status RECEIVED, not %', NEW.status
            USING ERRCODE = 'check_violation', CONSTRAINT = 'payments_initial_status';
    END IF;
    IF EXISTS (SELECT 1 FROM banks WHERE id IN (NEW.payer_bank_id, NEW.payee_bank_id) AND is_system) THEN
        RAISE EXCEPTION 'the system bank cannot be the payer or payee of a payment'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'payments_no_system_bank';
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
    -- A reason may change without a status change only while DELAYED
    -- (the settlement engine reporting a new cause). docs/phase3-summary.md.
    IF NEW.status IS NOT DISTINCT FROM OLD.status
       AND NEW.status_reason IS DISTINCT FROM OLD.status_reason
       AND NEW.status <> 'DELAYED' THEN
        RAISE EXCEPTION 'payment %: status_reason can change without a status change only while DELAYED (status is %)', OLD.id, OLD.status
            USING ERRCODE = 'check_violation', CONSTRAINT = 'payments_reason_change';
    END IF;
    RETURN NEW;
END;
$$;

-- ---- batches and attempts ----------------------------------------------------
CREATE TABLE batch_payments (
    batch_id   UUID        NOT NULL REFERENCES settlement_batches (id) ON DELETE RESTRICT,
    payment_id UUID        NOT NULL REFERENCES payments (id) ON DELETE RESTRICT,
    added_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (batch_id, payment_id)
);
CREATE INDEX batch_payments_payment_idx ON batch_payments (payment_id);

ALTER TABLE settlement_attempts ADD COLUMN pass_no INT NOT NULL DEFAULT 1;
ALTER TABLE settlement_attempts ADD CONSTRAINT settlement_attempts_pass_no_positive CHECK (pass_no >= 1);
ALTER TABLE settlement_attempts DROP CONSTRAINT settlement_attempts_result_valid;
ALTER TABLE settlement_attempts ADD CONSTRAINT settlement_attempts_result_valid CHECK (result IN (
    'SETTLED', 'QUEUED', 'FAILED', 'REJECTED', 'SKIPPED'));
CREATE INDEX settlement_attempts_payment_idx ON settlement_attempts (payment_id, attempt_no);

COMMIT;
