-- Reverts 000012. Snapshots, and the new columns of scenarios and scenario_results, are dropped with their data.
BEGIN;

DROP TRIGGER scenario_results_no_truncate ON scenario_results;
DROP TRIGGER scenario_results_append_only ON scenario_results;
DROP TRIGGER scenario_results_guard ON scenario_results;
DROP FUNCTION scenario_results_guard();
-- Dropping the columns drops their constraints with them.
ALTER TABLE scenario_results DROP COLUMN config_sha256;
ALTER TABLE scenario_results DROP COLUMN result_hash;
ALTER TABLE scenario_results DROP COLUMN result_bytes;
ALTER TABLE scenario_results DROP COLUMN engine_version;
-- Simulation results have no schedule_json; the old NOT NULL cannot hold for them, so they go with the new columns.
DELETE FROM scenario_results;
ALTER TABLE scenario_results ALTER COLUMN schedule_json SET NOT NULL;

DROP TRIGGER scenarios_no_truncate ON scenarios;
DROP TRIGGER scenarios_guard ON scenarios;
DROP FUNCTION scenarios_guard();
DROP FUNCTION scenario_config_sha256(JSONB);
ALTER TABLE scenarios DROP CONSTRAINT scenarios_disruption_config_list;
ALTER TABLE scenarios ALTER COLUMN disruption_config SET DEFAULT '{}'::jsonb;
ALTER TABLE scenarios DROP CONSTRAINT scenarios_base_snapshot_fk;
ALTER TABLE scenarios DROP COLUMN slot_minutes;
ALTER TABLE scenarios DROP COLUMN horizon_slots;
ALTER TABLE scenarios DROP COLUMN seed;

DROP TABLE snapshots;
DROP FUNCTION snapshots_validate();

COMMIT;
