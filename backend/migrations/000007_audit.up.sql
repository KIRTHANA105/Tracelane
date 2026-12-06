-- ClearSet (SIMULATED). Append-only audit trail of important actions.
-- actor is plain text until users/auth are added in a later phase.
BEGIN;

CREATE TABLE audit_events (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    actor       TEXT        NOT NULL,
    action      TEXT        NOT NULL,
    entity_type TEXT        NOT NULL,
    entity_id   TEXT        NOT NULL,
    before_json JSONB       NULL,
    after_json  JSONB       NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT audit_events_actor_not_blank       CHECK (length(btrim(actor)) BETWEEN 1 AND 200),
    CONSTRAINT audit_events_action_not_blank      CHECK (length(btrim(action)) BETWEEN 1 AND 100),
    CONSTRAINT audit_events_entity_type_not_blank CHECK (length(btrim(entity_type)) BETWEEN 1 AND 100),
    CONSTRAINT audit_events_entity_id_not_blank   CHECK (length(btrim(entity_id)) BETWEEN 1 AND 255),
    CONSTRAINT audit_events_has_state             CHECK (before_json IS NOT NULL OR after_json IS NOT NULL)
);

CREATE INDEX audit_events_entity_idx     ON audit_events (entity_type, entity_id, created_at);
CREATE INDEX audit_events_actor_idx      ON audit_events (actor, created_at);
CREATE INDEX audit_events_created_at_idx ON audit_events (created_at);

-- Function defined in migration 000003.
CREATE TRIGGER audit_events_append_only BEFORE UPDATE OR DELETE ON audit_events
    FOR EACH ROW EXECUTE FUNCTION forbid_append_only_modification();
CREATE TRIGGER audit_events_no_truncate BEFORE TRUNCATE ON audit_events
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_append_only_modification();

COMMIT;
