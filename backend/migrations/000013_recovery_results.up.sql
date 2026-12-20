-- ClearSet (SIMULATED). Phase 7: recovery comparisons stored with scenario results. See docs/phase7-plan.md.
--   * one optimize run = four scenario_results rows (FIFO, PRIORITY, FEASIBLE_FIRST, CP_SAT) sharing run_id
--   * each row holds the whole recovery result (result_bytes, result_hash), its strategy's outcome and runtime
--   * the run's four columns are all set or all NULL (simulation rows), and a run has exactly four rows:
--     checked at commit by a deferred constraint trigger, so a partial run cannot be stored (R14)
BEGIN;

ALTER TABLE scenario_results ADD COLUMN run_id                 UUID;
ALTER TABLE scenario_results ADD COLUMN problem_sha256         TEXT;
ALTER TABLE scenario_results ADD COLUMN recovery_config        BYTEA;
ALTER TABLE scenario_results ADD COLUMN recovery_config_sha256 TEXT;
ALTER TABLE scenario_results ADD COLUMN outcome                TEXT;
ALTER TABLE scenario_results ADD COLUMN runtime_ms             INTEGER;

ALTER TABLE scenario_results ADD CONSTRAINT scenario_results_recovery_all_or_none CHECK (
    (run_id IS NULL AND problem_sha256 IS NULL AND recovery_config IS NULL AND recovery_config_sha256 IS NULL
        AND outcome IS NULL AND runtime_ms IS NULL)
    OR (run_id IS NOT NULL AND problem_sha256 ~ '^[0-9a-f]{64}$' AND recovery_config IS NOT NULL
        AND recovery_config_sha256 = encode(sha256(recovery_config), 'hex')
        AND outcome IN ('COMPLETED', 'OPTIMAL', 'FEASIBLE', 'INFEASIBLE', 'NO_SOLUTION_FOUND')
        AND runtime_ms >= 0));

CREATE INDEX scenario_results_run_idx ON scenario_results (scenario_id, recovery_config_sha256, completed_at DESC)
    WHERE run_id IS NOT NULL;

-- At commit: every run touched has exactly the four strategies, one row each, with one problem and one result.
CREATE FUNCTION scenario_results_run_complete() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    n INTEGER; strategies INTEGER; problems INTEGER; results INTEGER;
BEGIN
    SELECT count(*), count(DISTINCT strategy), count(DISTINCT problem_sha256), count(DISTINCT result_hash)
      INTO n, strategies, problems, results
      FROM scenario_results WHERE run_id = NEW.run_id;
    IF n <> 4 OR strategies <> 4 OR problems <> 1 OR results <> 1 THEN
        RAISE EXCEPTION 'recovery run % is incomplete: % rows, % strategies, % problems, % results',
            NEW.run_id, n, strategies, problems, results
            USING ERRCODE = '23514', CONSTRAINT = 'scenario_results_run_complete';
    END IF;
    RETURN NULL;
END;
$$;
CREATE CONSTRAINT TRIGGER scenario_results_run_complete AFTER INSERT ON scenario_results
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.run_id IS NOT NULL)
    EXECUTE FUNCTION scenario_results_run_complete();

COMMIT;
