-- ClearSet (SIMULATED). Phase 6: scenario snapshots and saved simulation results. See docs/phase6-summary.md.
--   * snapshots: the exact bytes of a network snapshot and their SHA-256 (checked here); append-only
--   * scenarios.base_snapshot_id becomes a foreign key; seed, horizon and slot length are added
--   * the config of a scenario (its disruptions) can change only until its first result is saved (S11)
--   * scenario_results: append-only, with the exact result bytes, their hash, and the hash of the config
--     they were computed from; the database refuses a result whose config is no longer the scenario's
-- Nothing deletes a snapshot, a scenario or a result: the API has no delete or purge endpoint.
BEGIN;

-- Phase 1 created these tables but nothing wrote to them. Rows would have no snapshot to point at.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM scenarios) OR EXISTS (SELECT 1 FROM scenario_results) THEN
        RAISE EXCEPTION 'scenarios or scenario_results already hold rows; they have no snapshot, so migration 000012 cannot apply';
    END IF;
END;
$$;

-- ---- snapshots ---------------------------------------------------------------
-- BYTEA, not JSONB: JSONB reorders keys and drops whitespace, so it could not keep the exact bytes that the
-- hash and a byte-identical replay depend on.
CREATE TABLE snapshots (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    as_of          TIMESTAMPTZ NOT NULL,
    bank_count     INTEGER     NOT NULL,
    payment_count  INTEGER     NOT NULL,
    content        BYTEA       NOT NULL,
    content_sha256 TEXT        NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT snapshots_counts_non_negative CHECK (bank_count >= 0 AND payment_count >= 0),
    CONSTRAINT snapshots_size                CHECK (octet_length(content) BETWEEN 2 AND 4194304),
    CONSTRAINT snapshots_hash_matches        CHECK (content_sha256 = encode(sha256(content), 'hex'))
);

-- The stored bytes must be a snapshot v1 whose counts match the columns.
CREATE FUNCTION snapshots_validate() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    doc JSONB;
BEGIN
    doc := convert_from(NEW.content, 'UTF8')::jsonb;
    IF jsonb_typeof(doc) <> 'object' OR doc ->> 'snapshot_version' IS DISTINCT FROM '1'
       OR jsonb_typeof(doc -> 'banks') <> 'array' OR jsonb_typeof(doc -> 'payments') <> 'array'
       OR jsonb_array_length(doc -> 'banks') <> NEW.bank_count
       OR jsonb_array_length(doc -> 'payments') <> NEW.payment_count THEN
        RAISE EXCEPTION 'snapshot content is not a snapshot v1 with the stated counts'
            USING ERRCODE = '23514', CONSTRAINT = 'snapshots_content_shape';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER snapshots_validate BEFORE INSERT ON snapshots
    FOR EACH ROW EXECUTE FUNCTION snapshots_validate();

-- Function defined in migration 000003.
CREATE TRIGGER snapshots_append_only BEFORE UPDATE OR DELETE ON snapshots
    FOR EACH ROW EXECUTE FUNCTION forbid_append_only_modification();
CREATE TRIGGER snapshots_no_truncate BEFORE TRUNCATE ON snapshots
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_append_only_modification();

-- ---- scenarios ---------------------------------------------------------------
ALTER TABLE scenarios ADD COLUMN seed          BIGINT  NOT NULL;
ALTER TABLE scenarios ADD COLUMN horizon_slots INTEGER NOT NULL DEFAULT 10;
ALTER TABLE scenarios ADD COLUMN slot_minutes  INTEGER NOT NULL DEFAULT 60;
ALTER TABLE scenarios ADD CONSTRAINT scenarios_seed_range    CHECK (seed >= 0);
ALTER TABLE scenarios ADD CONSTRAINT scenarios_horizon_range CHECK (horizon_slots BETWEEN 1 AND 50);
ALTER TABLE scenarios ADD CONSTRAINT scenarios_slot_range    CHECK (slot_minutes BETWEEN 1 AND 1440);
ALTER TABLE scenarios ADD CONSTRAINT scenarios_base_snapshot_fk
    FOREIGN KEY (base_snapshot_id) REFERENCES snapshots (id) ON DELETE RESTRICT;
ALTER TABLE scenarios ALTER COLUMN disruption_config SET DEFAULT '{"disruptions": []}'::jsonb;
ALTER TABLE scenarios ADD CONSTRAINT scenarios_disruption_config_list CHECK (
    jsonb_typeof(disruption_config -> 'disruptions') = 'array'
    AND jsonb_array_length(disruption_config -> 'disruptions') <= 20);

-- The hash of a config, as the database writes it down. The API reads it from here and gives it back with a
-- result, so Go never has to reproduce PostgreSQL's JSONB text form.
CREATE FUNCTION scenario_config_sha256(config JSONB) RETURNS TEXT
LANGUAGE sql IMMUTABLE AS $$
    SELECT encode(sha256(convert_to(config::text, 'UTF8')), 'hex');
$$;

-- S11: only disruption_config can change, and only while no result exists. The check runs after PostgreSQL
-- has locked the row, so an UPDATE that races with a result insert (which holds the row FOR SHARE) waits for
-- it and then sees the saved result.
CREATE FUNCTION scenarios_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'scenarios is append-only: DELETE is not allowed'
            USING ERRCODE = 'P0001', HINT = 'append_only_violation';
    END IF;
    IF (NEW.id, NEW.name, NEW.base_snapshot_id, NEW.seed, NEW.horizon_slots, NEW.slot_minutes, NEW.created_at,
        NEW.optimizer_version) IS DISTINCT FROM
       (OLD.id, OLD.name, OLD.base_snapshot_id, OLD.seed, OLD.horizon_slots, OLD.slot_minutes, OLD.created_at,
        OLD.optimizer_version) THEN
        RAISE EXCEPTION 'scenarios is append-only: only disruption_config can change'
            USING ERRCODE = 'P0001', HINT = 'append_only_violation';
    END IF;
    IF NEW.disruption_config IS DISTINCT FROM OLD.disruption_config
       AND EXISTS (SELECT 1 FROM scenario_results WHERE scenario_id = OLD.id) THEN
        RAISE EXCEPTION 'the disruptions of this scenario are locked: a result has been saved'
            USING ERRCODE = '55000', CONSTRAINT = 'scenario_config_locked';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER scenarios_guard BEFORE UPDATE OR DELETE ON scenarios
    FOR EACH ROW EXECUTE FUNCTION scenarios_guard();
CREATE TRIGGER scenarios_no_truncate BEFORE TRUNCATE ON scenarios
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_append_only_modification();

-- ---- scenario_results --------------------------------------------------------
-- metrics_json is a small summary for listing; result_bytes is the whole simulator answer, byte for byte.
-- schedule_json stays for Phase 7 (strategy schedules) and is empty for simulations.
ALTER TABLE scenario_results ALTER COLUMN schedule_json DROP NOT NULL;
ALTER TABLE scenario_results ADD COLUMN engine_version TEXT  NOT NULL;
ALTER TABLE scenario_results ADD COLUMN result_bytes   BYTEA NOT NULL;
ALTER TABLE scenario_results ADD COLUMN result_hash    TEXT  NOT NULL;
ALTER TABLE scenario_results ADD COLUMN config_sha256  TEXT  NOT NULL;
ALTER TABLE scenario_results ADD CONSTRAINT scenario_results_engine_version CHECK (length(btrim(engine_version)) BETWEEN 1 AND 50);
ALTER TABLE scenario_results ADD CONSTRAINT scenario_results_size           CHECK (octet_length(result_bytes) BETWEEN 2 AND 33554432);
ALTER TABLE scenario_results ADD CONSTRAINT scenario_results_hash_matches   CHECK (result_hash = encode(sha256(result_bytes), 'hex'));
ALTER TABLE scenario_results ADD CONSTRAINT scenario_results_config_format  CHECK (config_sha256 ~ '^[0-9a-f]{64}$');

-- S11: the result must have been computed from the scenario's config as it is now. FOR SHARE keeps a
-- concurrent disruption from changing the config until this transaction ends.
CREATE FUNCTION scenario_results_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    current_hash TEXT;
BEGIN
    SELECT scenario_config_sha256(disruption_config) INTO current_hash
      FROM scenarios WHERE id = NEW.scenario_id FOR SHARE;
    IF current_hash IS NOT NULL AND current_hash <> NEW.config_sha256 THEN
        RAISE EXCEPTION 'the scenario''s disruptions changed after this result was computed'
            USING ERRCODE = '55000', CONSTRAINT = 'scenario_result_config_changed';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER scenario_results_guard BEFORE INSERT ON scenario_results
    FOR EACH ROW EXECUTE FUNCTION scenario_results_guard();
CREATE TRIGGER scenario_results_append_only BEFORE UPDATE OR DELETE ON scenario_results
    FOR EACH ROW EXECUTE FUNCTION forbid_append_only_modification();
CREATE TRIGGER scenario_results_no_truncate BEFORE TRUNCATE ON scenario_results
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_append_only_modification();

COMMIT;
