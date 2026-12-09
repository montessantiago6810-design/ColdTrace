-- +goose Up
-- Alert lifecycle: acknowledgment, resolution and escalation.
--
-- The evaluator opens alerts (00007). People acknowledge them ("someone is
-- on it") and resolve them with a note; alerts nobody acknowledged move up
-- escalation levels on a timer (cmd/alerter). Every lifecycle change is
-- also an append-only alert_events row and an outbox event, written in the
-- same transaction (internal/store/alerts.go).

ALTER TABLE alerts DROP CONSTRAINT alerts_status_known;

ALTER TABLE alerts
    ADD COLUMN version          integer     NOT NULL DEFAULT 1,
    ADD COLUMN escalation_level smallint    NOT NULL DEFAULT 0,
    ADD COLUMN escalated_at     timestamptz,
    ADD COLUMN acknowledged_by  uuid        REFERENCES users (id) ON DELETE RESTRICT,
    ADD COLUMN acknowledged_at  timestamptz,
    ADD COLUMN ack_note         text,
    ADD COLUMN resolved_by      uuid        REFERENCES users (id) ON DELETE RESTRICT,
    ADD COLUMN resolved_at      timestamptz,
    ADD COLUMN resolution_note  text,
    ADD CONSTRAINT alerts_status_known CHECK (status IN ('open', 'acknowledged', 'resolved')),
    ADD CONSTRAINT alerts_version_positive CHECK (version >= 1),
    -- Levels match alerts.LevelRoles: 0 opened, 1 site managers, 2 quality reviewers.
    ADD CONSTRAINT alerts_escalation_level CHECK (escalation_level BETWEEN 0 AND 2),
    ADD CONSTRAINT alerts_escalated_at CHECK ((escalation_level = 0) = (escalated_at IS NULL)),
    ADD CONSTRAINT alerts_ack_fields CHECK (
        (acknowledged_at IS NULL) = (acknowledged_by IS NULL)
        AND (ack_note IS NULL OR (acknowledged_at IS NOT NULL AND char_length(ack_note) BETWEEN 1 AND 500))
    ),
    ADD CONSTRAINT alerts_resolution_fields CHECK (
        (resolved_at IS NULL) = (resolved_by IS NULL)
        AND (resolved_at IS NULL) = (resolution_note IS NULL)
        AND (resolution_note IS NULL OR char_length(btrim(resolution_note)) BETWEEN 1 AND 1000)
    ),
    -- The status says which of the timestamps exist.
    ADD CONSTRAINT alerts_status_fields CHECK (
        CASE status
            WHEN 'open' THEN acknowledged_at IS NULL AND resolved_at IS NULL
            WHEN 'acknowledged' THEN acknowledged_at IS NOT NULL AND resolved_at IS NULL
            ELSE resolved_at IS NOT NULL
        END
    );

-- The escalation pass looks only at open alerts, oldest first.
CREATE INDEX alerts_open_idx ON alerts (opened_at, id) WHERE status = 'open';
CREATE INDEX alerts_org_status_idx ON alerts (org_id, status, opened_at DESC, id);

COMMENT ON COLUMN alerts.version IS 'Optimistic concurrency for staff actions: +1 on every status change, nothing else changes it.';
COMMENT ON COLUMN alerts.escalation_level IS 'Raised by cmd/alerter while nobody acknowledged the alert; never lowered.';

-- Replaces the 00007 guard: identity and widening rules as before, plus
-- the lifecycle (open → acknowledged → resolved, open → resolved), version
-- +1 exactly when the status changes, acknowledgment written once,
-- resolution final, escalation only upwards and only while open.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION alerts_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'alerts are never deleted' USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.org_id <> OLD.org_id OR NEW.shipment_id <> OLD.shipment_id OR NEW.assignment_id <> OLD.assignment_id
        OR NEW.device_id <> OLD.device_id OR NEW.rule_id <> OLD.rule_id OR NEW.rule <> OLD.rule
        OR NEW.direction IS DISTINCT FROM OLD.direction OR NEW.episode_key <> OLD.episode_key
        OR NEW.engine_version <> OLD.engine_version OR NEW.first_evaluation_id <> OLD.first_evaluation_id
        OR NEW.opened_at <> OLD.opened_at THEN
        RAISE EXCEPTION 'alert % identity is immutable', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.episode_start > OLD.episode_start OR NEW.episode_end < OLD.episode_end
        OR NEW.last_evaluation_id < OLD.last_evaluation_id THEN
        RAISE EXCEPTION 'alert % episode bounds only widen', OLD.id USING ERRCODE = 'check_violation';
    END IF;

    IF NEW.status <> OLD.status THEN
        IF NOT ((OLD.status = 'open' AND NEW.status IN ('acknowledged', 'resolved'))
                OR (OLD.status = 'acknowledged' AND NEW.status = 'resolved')) THEN
            RAISE EXCEPTION 'alert % cannot move from % to %', OLD.id, OLD.status, NEW.status USING ERRCODE = 'check_violation';
        END IF;
        IF NEW.version <> OLD.version + 1 THEN
            RAISE EXCEPTION 'alert % version must grow by one with a status change', OLD.id USING ERRCODE = 'check_violation';
        END IF;
    ELSIF NEW.version <> OLD.version THEN
        RAISE EXCEPTION 'alert % version only changes with its status', OLD.id USING ERRCODE = 'check_violation';
    END IF;

    IF OLD.acknowledged_at IS NOT NULL AND (NEW.acknowledged_at IS DISTINCT FROM OLD.acknowledged_at
        OR NEW.acknowledged_by IS DISTINCT FROM OLD.acknowledged_by OR NEW.ack_note IS DISTINCT FROM OLD.ack_note) THEN
        RAISE EXCEPTION 'alert % acknowledgment is written once', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.resolved_at IS NOT NULL AND (NEW.resolved_at IS DISTINCT FROM OLD.resolved_at
        OR NEW.resolved_by IS DISTINCT FROM OLD.resolved_by OR NEW.resolution_note IS DISTINCT FROM OLD.resolution_note) THEN
        RAISE EXCEPTION 'alert % resolution is final', OLD.id USING ERRCODE = 'check_violation';
    END IF;

    IF NEW.escalation_level < OLD.escalation_level THEN
        RAISE EXCEPTION 'alert % escalation level never goes down', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.escalation_level > OLD.escalation_level AND (OLD.status <> 'open' OR NEW.status <> 'open') THEN
        RAISE EXCEPTION 'alert % escalates only while open', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.escalation_level = OLD.escalation_level AND NEW.escalated_at IS DISTINCT FROM OLD.escalated_at THEN
        RAISE EXCEPTION 'alert % escalated_at changes only with the level', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- History of every lifecycle change. Escalations have no actor; a level
-- is reached at most once per alert, which makes repeated or racing
-- escalation passes harmless.
CREATE TABLE alert_events (
    id       bigserial   PRIMARY KEY,
    org_id   uuid        NOT NULL,
    alert_id uuid        NOT NULL REFERENCES alerts (id) ON DELETE RESTRICT,
    type     text        NOT NULL,
    version  integer     NOT NULL,
    level    smallint,
    actor    uuid        REFERENCES users (id) ON DELETE RESTRICT,
    note     text,
    at       timestamptz NOT NULL,
    CONSTRAINT alert_events_type_known CHECK (type IN ('acknowledged', 'resolved', 'escalated')),
    CONSTRAINT alert_events_shape CHECK (
        CASE type
            WHEN 'escalated' THEN actor IS NULL AND note IS NULL AND level BETWEEN 1 AND 2
            ELSE actor IS NOT NULL AND level IS NULL
        END
    ),
    CONSTRAINT alert_events_resolution_note CHECK (type <> 'resolved' OR note IS NOT NULL),
    CONSTRAINT alert_events_version_positive CHECK (version >= 1)
);

CREATE UNIQUE INDEX alert_events_level_once ON alert_events (alert_id, level) WHERE type = 'escalated';
CREATE UNIQUE INDEX alert_events_status_once ON alert_events (alert_id, type) WHERE type <> 'escalated';
CREATE INDEX alert_events_alert_idx ON alert_events (alert_id, id);

CREATE TRIGGER alert_events_append_only BEFORE UPDATE OR DELETE ON alert_events
    FOR EACH ROW EXECUTE FUNCTION coldtrace_append_only();

-- +goose Down
DROP TABLE alert_events;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION alerts_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'alerts are never deleted' USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.org_id <> OLD.org_id OR NEW.shipment_id <> OLD.shipment_id OR NEW.assignment_id <> OLD.assignment_id
        OR NEW.device_id <> OLD.device_id OR NEW.rule_id <> OLD.rule_id OR NEW.rule <> OLD.rule
        OR NEW.direction IS DISTINCT FROM OLD.direction OR NEW.episode_key <> OLD.episode_key
        OR NEW.engine_version <> OLD.engine_version OR NEW.first_evaluation_id <> OLD.first_evaluation_id
        OR NEW.opened_at <> OLD.opened_at THEN
        RAISE EXCEPTION 'alert % identity is immutable', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.episode_start > OLD.episode_start OR NEW.episode_end < OLD.episode_end
        OR NEW.last_evaluation_id < OLD.last_evaluation_id THEN
        RAISE EXCEPTION 'alert % episode bounds only widen', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- The 00007 schema only knows open alerts: acknowledged and resolved ones
-- go back to open, and their lifecycle columns are dropped with the rest.
DROP INDEX alerts_org_status_idx;
DROP INDEX alerts_open_idx;
ALTER TABLE alerts
    DROP CONSTRAINT alerts_status_fields,
    DROP CONSTRAINT alerts_resolution_fields,
    DROP CONSTRAINT alerts_ack_fields,
    DROP CONSTRAINT alerts_escalated_at,
    DROP CONSTRAINT alerts_escalation_level,
    DROP CONSTRAINT alerts_version_positive,
    DROP CONSTRAINT alerts_status_known;
UPDATE alerts SET status = 'open' WHERE status <> 'open';
ALTER TABLE alerts
    DROP COLUMN resolution_note,
    DROP COLUMN resolved_at,
    DROP COLUMN resolved_by,
    DROP COLUMN ack_note,
    DROP COLUMN acknowledged_at,
    DROP COLUMN acknowledged_by,
    DROP COLUMN escalated_at,
    DROP COLUMN escalation_level,
    DROP COLUMN version,
    ADD CONSTRAINT alerts_status_known CHECK (status IN ('open'));
