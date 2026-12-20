-- Reverts 000013. Recovery rows cannot keep their meaning without the run columns, so they are removed first.
BEGIN;
DROP TRIGGER scenario_results_run_complete ON scenario_results;
DROP FUNCTION scenario_results_run_complete();
-- scenario_results is append-only; the guard is lifted only for this one statement.
ALTER TABLE scenario_results DISABLE TRIGGER scenario_results_append_only;
DELETE FROM scenario_results WHERE run_id IS NOT NULL;
ALTER TABLE scenario_results ENABLE TRIGGER scenario_results_append_only;
DROP INDEX scenario_results_run_idx;
ALTER TABLE scenario_results DROP CONSTRAINT scenario_results_recovery_all_or_none;
ALTER TABLE scenario_results DROP COLUMN runtime_ms;
ALTER TABLE scenario_results DROP COLUMN outcome;
ALTER TABLE scenario_results DROP COLUMN recovery_config_sha256;
ALTER TABLE scenario_results DROP COLUMN recovery_config;
ALTER TABLE scenario_results DROP COLUMN problem_sha256;
ALTER TABLE scenario_results DROP COLUMN run_id;
COMMIT;
