-- +goose Up
-- Rule evaluation, alerts and the outbox.
--
-- The evaluator (cmd/evaluator, internal/evaluator) runs the rule engine
-- over each active device assignment of a moving shipment: from the start
-- of the assignment period up to a watermark that trails the newest reading
-- by the allowed lateness. Readings that arrive late are folded in by
-- re-evaluating the whole period; readings that arrive after the shipment
-- was closed are only counted (post-close data, for QA).
--
-- One row per assignment holds the evaluator's position and the latest
-- evaluation; rule_evaluations keeps an append-only record every time the
-- outcome changes; alerts are opened once per episode; outbox_events
-- carries the resulting events to whoever relays them.

CREATE TABLE evaluation_states (
    assignment_id          uuid        PRIMARY KEY REFERENCES device_assignments (id) ON DELETE RESTRICT,
    org_id                 uuid        NOT NULL,
    shipment_id            uuid        NOT NULL,
    device_id              uuid        NOT NULL,
    -- Never moves backwards.
    watermark              timestamptz,
    -- Window end and newest received_at of the latest evaluation.
    evaluated_through      timestamptz,
    received_through       timestamptz,
    input_sha256           bytea,
    outcome_sha256         bytea,
    last_evaluation_id     bigint,
    current_evaluation     jsonb,
    evaluations            integer     NOT NULL DEFAULT 0,
    late_readings          integer     NOT NULL DEFAULT 0,
    window_readings        integer     NOT NULL DEFAULT 0,
    final_at               timestamptz,
    post_close_readings    integer     NOT NULL DEFAULT 0,
    post_close_first_at    timestamptz,
    checked_at             timestamptz,
    CONSTRAINT evaluation_states_shipment_fk FOREIGN KEY (org_id, shipment_id)
        REFERENCES shipments (org_id, id) ON DELETE RESTRICT,
    CONSTRAINT evaluation_states_device_fk FOREIGN KEY (org_id, device_id)
        REFERENCES devices (org_id, id) ON DELETE RESTRICT,
    CONSTRAINT evaluation_states_counts CHECK (evaluations >= 0 AND late_readings >= 0 AND window_readings >= 0 AND post_close_readings >= 0),
    CONSTRAINT evaluation_states_digests CHECK (
        (input_sha256 IS NULL OR octet_length(input_sha256) = 32)
        AND (outcome_sha256 IS NULL OR octet_length(outcome_sha256) = 32)
    ),
    CONSTRAINT evaluation_states_post_close CHECK ((post_close_readings = 0) = (post_close_first_at IS NULL)),
    CONSTRAINT evaluation_states_post_close_after_final CHECK (post_close_readings = 0 OR final_at IS NOT NULL)
);

CREATE INDEX evaluation_states_shipment_idx ON evaluation_states (org_id, shipment_id);

COMMENT ON TABLE evaluation_states IS 'Evaluator position per device assignment (internal/store/evaluations.go).';
COMMENT ON COLUMN evaluation_states.final_at IS 'Set by the evaluation done after the shipment was closed; later readings only count as post-close data.';

CREATE TABLE rule_evaluations (
    id                bigserial   PRIMARY KEY,
    org_id            uuid        NOT NULL,
    shipment_id       uuid        NOT NULL,
    assignment_id     uuid        NOT NULL REFERENCES device_assignments (id) ON DELETE RESTRICT,
    device_id         uuid        NOT NULL,
    engine_version    text        NOT NULL,
    profile_id        uuid        NOT NULL,
    profile_version   integer     NOT NULL,
    gap_threshold_min integer     NOT NULL,
    window_start      timestamptz NOT NULL,
    window_end        timestamptz NOT NULL,
    watermark         timestamptz NOT NULL,
    trigger           text        NOT NULL,
    readings          integer     NOT NULL,
    late_readings     integer     NOT NULL,
    input_sha256      bytea       NOT NULL,
    outcome_sha256    bytea       NOT NULL,
    evaluation        jsonb       NOT NULL,
    created_at        timestamptz NOT NULL,
    CONSTRAINT rule_evaluations_shipment_fk FOREIGN KEY (org_id, shipment_id)
        REFERENCES shipments (org_id, id) ON DELETE RESTRICT,
    CONSTRAINT rule_evaluations_profile_fk FOREIGN KEY (org_id, profile_id, profile_version)
        REFERENCES product_profile_versions (org_id, profile_id, version) ON DELETE RESTRICT,
    CONSTRAINT rule_evaluations_window CHECK (window_end > window_start),
    CONSTRAINT rule_evaluations_trigger_known CHECK (trigger IN ('watermark', 'late_data', 'final')),
    CONSTRAINT rule_evaluations_counts CHECK (readings >= 0 AND late_readings BETWEEN 0 AND readings),
    CONSTRAINT rule_evaluations_digests CHECK (octet_length(input_sha256) = 32 AND octet_length(outcome_sha256) = 32),
    CONSTRAINT rule_evaluations_engine_version CHECK (engine_version ~ '^rules-[0-9]+\.[0-9]+\.[0-9]+$')
);

CREATE INDEX rule_evaluations_assignment_idx ON rule_evaluations (assignment_id, id);
CREATE INDEX rule_evaluations_shipment_idx ON rule_evaluations (org_id, shipment_id, id);

CREATE TRIGGER rule_evaluations_append_only BEFORE UPDATE OR DELETE ON rule_evaluations
    FOR EACH ROW EXECUTE FUNCTION coldtrace_append_only();

ALTER TABLE evaluation_states ADD CONSTRAINT evaluation_states_last_evaluation_fk
    FOREIGN KEY (last_evaluation_id) REFERENCES rule_evaluations (id) ON DELETE RESTRICT;

CREATE TABLE alerts (
    id                  uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id              uuid        NOT NULL,
    shipment_id         uuid        NOT NULL,
    assignment_id       uuid        NOT NULL REFERENCES device_assignments (id) ON DELETE RESTRICT,
    device_id           uuid        NOT NULL,
    rule_id             text        NOT NULL,
    rule                text        NOT NULL,
    direction           text,
    episode_key         text        NOT NULL,
    episode_start       timestamptz NOT NULL,
    episode_end         timestamptz NOT NULL,
    limit_ms            bigint,
    observed_ms         bigint,
    mkt_c_milli         integer,
    status              text        NOT NULL DEFAULT 'open',
    engine_version      text        NOT NULL,
    first_evaluation_id bigint      NOT NULL REFERENCES rule_evaluations (id) ON DELETE RESTRICT,
    last_evaluation_id  bigint      NOT NULL REFERENCES rule_evaluations (id) ON DELETE RESTRICT,
    opened_at           timestamptz NOT NULL,
    updated_at          timestamptz NOT NULL,
    -- One alert per episode: replays and evaluator restarts find the
    -- existing row instead of opening another.
    CONSTRAINT alerts_episode_key UNIQUE (assignment_id, rule_id, episode_key),
    CONSTRAINT alerts_shipment_fk FOREIGN KEY (org_id, shipment_id)
        REFERENCES shipments (org_id, id) ON DELETE RESTRICT,
    CONSTRAINT alerts_device_fk FOREIGN KEY (org_id, device_id)
        REFERENCES devices (org_id, id) ON DELETE RESTRICT,
    CONSTRAINT alerts_rule_known CHECK (rule IN ('excursion_duration', 'cumulative_duration', 'data_gap', 'mean_kinetic_temperature')),
    CONSTRAINT alerts_direction_known CHECK (
        (rule = 'excursion_duration') = (direction IS NOT NULL) AND (direction IS NULL OR direction IN ('high', 'low'))
    ),
    CONSTRAINT alerts_episode_order CHECK (episode_end >= episode_start),
    CONSTRAINT alerts_status_known CHECK (status IN ('open')),
    CONSTRAINT alerts_key_length CHECK (char_length(episode_key) BETWEEN 1 AND 100)
);

CREATE INDEX alerts_org_opened_idx ON alerts (org_id, opened_at DESC, id);
CREATE INDEX alerts_shipment_idx ON alerts (org_id, shipment_id, opened_at);

COMMENT ON COLUMN alerts.episode_key IS 'Direction and start of the episode (or gap) when the alert opened; "window" for whole-period rules.';
COMMENT ON COLUMN alerts.episode_start IS 'Grows to cover every later sighting of the same episode (late data can move its bounds).';

-- An alert keeps what it is about; the episode bounds only widen and the
-- last evaluation only moves forward. Alerts are never deleted.
-- +goose StatementBegin
CREATE FUNCTION alerts_guard() RETURNS trigger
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

CREATE TRIGGER alerts_guard BEFORE UPDATE OR DELETE ON alerts
    FOR EACH ROW EXECUTE FUNCTION alerts_guard();

-- Transactional outbox: events are written in the same transaction as the
-- change they describe and published later by a relay (SKIP LOCKED). Only
-- published_at may be set, once.
CREATE TABLE outbox_events (
    id             bigserial   PRIMARY KEY,
    org_id         uuid        NOT NULL REFERENCES organizations (id) ON DELETE RESTRICT,
    type           text        NOT NULL,
    aggregate_type text        NOT NULL,
    aggregate_id   uuid        NOT NULL,
    payload        jsonb       NOT NULL,
    created_at     timestamptz NOT NULL,
    published_at   timestamptz,
    CONSTRAINT outbox_events_type_format CHECK (type ~ '^[a-z_]+\.[a-z_]+$'),
    CONSTRAINT outbox_events_payload_object CHECK (jsonb_typeof(payload) = 'object')
);

CREATE INDEX outbox_events_unpublished_idx ON outbox_events (id) WHERE published_at IS NULL;
CREATE INDEX outbox_events_aggregate_idx ON outbox_events (aggregate_type, aggregate_id, id);

-- +goose StatementBegin
CREATE FUNCTION outbox_events_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'outbox events are never deleted' USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.published_at IS NOT NULL OR NEW.published_at IS NULL
        OR ROW(NEW.id, NEW.org_id, NEW.type, NEW.aggregate_type, NEW.aggregate_id, NEW.payload, NEW.created_at)
           IS DISTINCT FROM ROW(OLD.id, OLD.org_id, OLD.type, OLD.aggregate_type, OLD.aggregate_id, OLD.payload, OLD.created_at) THEN
        RAISE EXCEPTION 'outbox event % can only be marked published, once', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER outbox_events_guard BEFORE UPDATE OR DELETE ON outbox_events
    FOR EACH ROW EXECUTE FUNCTION outbox_events_guard();

-- +goose Down
DROP TABLE outbox_events;
DROP FUNCTION outbox_events_guard();
DROP TABLE alerts;
DROP FUNCTION alerts_guard();
ALTER TABLE evaluation_states DROP CONSTRAINT evaluation_states_last_evaluation_fk;
DROP TABLE rule_evaluations;
DROP TABLE evaluation_states;
