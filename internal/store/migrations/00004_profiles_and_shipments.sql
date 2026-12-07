-- +goose Up
-- Product profiles and shipments.
--
-- A product profile holds the temperature limits the rule engine applies.
-- Limits are versioned and never edited in place: a change adds a new
-- version, and every shipment pins the version that was current when it
-- was created, so later edits never rewrite the rules of a shipment that
-- is already moving (or already judged).
--
-- Temperatures are integers in milli-degrees Celsius, durations in whole
-- minutes, matching readings.temp_c_milli.

CREATE TABLE product_profiles (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id         uuid        NOT NULL REFERENCES organizations (id) ON DELETE RESTRICT,
    code           text        NOT NULL,
    name           text        NOT NULL,
    latest_version integer     NOT NULL DEFAULT 1,
    created_at     timestamptz NOT NULL DEFAULT now(),
    created_by     uuid        NOT NULL REFERENCES users (id),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT product_profiles_org_code_key UNIQUE (org_id, code),
    CONSTRAINT product_profiles_org_id_id_key UNIQUE (org_id, id),
    CONSTRAINT product_profiles_code_format CHECK (code ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$'),
    CONSTRAINT product_profiles_name_length CHECK (char_length(btrim(name)) BETWEEN 1 AND 120),
    CONSTRAINT product_profiles_latest_version_positive CHECK (latest_version >= 1)
);

CREATE TABLE product_profile_versions (
    profile_id                   uuid        NOT NULL,
    version                      integer     NOT NULL,
    org_id                       uuid        NOT NULL,
    min_c_milli                  integer     NOT NULL,
    max_c_milli                  integer     NOT NULL,
    max_excursion_min            integer     NOT NULL,
    max_cumulative_min           integer     NOT NULL,
    mkt_limit_c_milli            integer,
    activation_energy_j_per_mol  integer     NOT NULL DEFAULT 83144,
    change_note                  text        NOT NULL DEFAULT '',
    created_at                   timestamptz NOT NULL DEFAULT now(),
    created_by                   uuid        NOT NULL REFERENCES users (id),
    PRIMARY KEY (profile_id, version),
    CONSTRAINT product_profile_versions_org_key UNIQUE (org_id, profile_id, version),
    CONSTRAINT product_profile_versions_profile_fk FOREIGN KEY (org_id, profile_id)
        REFERENCES product_profiles (org_id, id) ON DELETE RESTRICT,
    CONSTRAINT product_profile_versions_version_positive CHECK (version >= 1),
    CONSTRAINT product_profile_versions_range CHECK (
        min_c_milli BETWEEN -100000 AND 100000
        AND max_c_milli BETWEEN -100000 AND 100000
        AND min_c_milli < max_c_milli
    ),
    -- Up to 30 days; a single excursion can never be longer than the
    -- cumulative allowance.
    CONSTRAINT product_profile_versions_durations CHECK (
        max_excursion_min BETWEEN 0 AND 43200
        AND max_cumulative_min BETWEEN 0 AND 43200
        AND max_excursion_min <= max_cumulative_min
    ),
    CONSTRAINT product_profile_versions_mkt_limit CHECK (
        mkt_limit_c_milli IS NULL OR mkt_limit_c_milli BETWEEN min_c_milli AND max_c_milli
    ),
    CONSTRAINT product_profile_versions_activation_energy CHECK (activation_energy_j_per_mol BETWEEN 20000 AND 300000),
    CONSTRAINT product_profile_versions_note_length CHECK (char_length(change_note) <= 500)
);

COMMENT ON TABLE product_profile_versions IS 'Append-only profile limits. Shipments pin (profile_id, version).';
COMMENT ON COLUMN product_profile_versions.mkt_limit_c_milli IS 'Mean kinetic temperature limit; NULL disables the MKT rule.';
COMMENT ON COLUMN product_profile_versions.activation_energy_j_per_mol IS 'ΔH for MKT; 83,144 J/mol gives ΔH/R ≈ 10,000 K.';

CREATE TABLE shipments (
    id              uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id          uuid        NOT NULL REFERENCES organizations (id) ON DELETE RESTRICT,
    reference       text        NOT NULL,
    profile_id      uuid        NOT NULL,
    profile_version integer     NOT NULL,
    status          text        NOT NULL DEFAULT 'planned',
    planned_start   timestamptz NOT NULL,
    planned_end     timestamptz NOT NULL,
    actual_start    timestamptz,
    actual_end      timestamptz,
    closed_at       timestamptz,
    canceled_at    timestamptz,
    cancel_reason   text,
    version         integer     NOT NULL DEFAULT 1,
    created_at      timestamptz NOT NULL DEFAULT now(),
    created_by      uuid        NOT NULL REFERENCES users (id),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT shipments_org_reference_key UNIQUE (org_id, reference),
    CONSTRAINT shipments_org_id_id_key UNIQUE (org_id, id),
    CONSTRAINT shipments_profile_version_fk FOREIGN KEY (org_id, profile_id, profile_version)
        REFERENCES product_profile_versions (org_id, profile_id, version) ON DELETE RESTRICT,
    CONSTRAINT shipments_reference_format CHECK (reference ~ '^[A-Za-z0-9][A-Za-z0-9._/-]{0,63}$'),
    CONSTRAINT shipments_status_known CHECK (status IN ('planned', 'in_transit', 'delivered', 'closed', 'canceled')),
    CONSTRAINT shipments_planned_window CHECK (planned_end > planned_start),
    CONSTRAINT shipments_version_positive CHECK (version >= 1),
    -- Each status has exactly the timestamps it implies.
    CONSTRAINT shipments_status_timestamps CHECK (
        CASE status
            WHEN 'planned' THEN actual_start IS NULL AND actual_end IS NULL AND closed_at IS NULL AND canceled_at IS NULL
            WHEN 'in_transit' THEN actual_start IS NOT NULL AND actual_end IS NULL AND closed_at IS NULL AND canceled_at IS NULL
            WHEN 'delivered' THEN actual_start IS NOT NULL AND actual_end IS NOT NULL AND actual_end >= actual_start AND closed_at IS NULL AND canceled_at IS NULL
            WHEN 'closed' THEN actual_start IS NOT NULL AND actual_end IS NOT NULL AND closed_at IS NOT NULL
                AND actual_end >= actual_start AND closed_at >= actual_end AND canceled_at IS NULL
            WHEN 'canceled' THEN actual_start IS NULL AND actual_end IS NULL AND closed_at IS NULL AND canceled_at IS NOT NULL
            ELSE false
        END
    ),
    CONSTRAINT shipments_cancel_reason CHECK (
        (status = 'canceled') = (cancel_reason IS NOT NULL)
        AND (cancel_reason IS NULL OR char_length(btrim(cancel_reason)) BETWEEN 1 AND 500)
    )
);

CREATE INDEX shipments_org_created_idx ON shipments (org_id, created_at DESC, id DESC);
CREATE INDEX shipments_org_status_created_idx ON shipments (org_id, status, created_at DESC, id DESC);

COMMENT ON COLUMN shipments.profile_version IS 'Profile snapshot pinned at creation; fixed once the shipment leaves planned.';
COMMENT ON COLUMN shipments.version IS 'Optimistic concurrency: +1 on every change.';

-- The planned route: sites only, no GPS. Written with the shipment and
-- never changed afterwards.
CREATE TABLE shipment_legs (
    shipment_id       uuid        NOT NULL,
    seq               smallint    NOT NULL,
    org_id            uuid        NOT NULL,
    origin            text        NOT NULL,
    destination       text        NOT NULL,
    mode              text        NOT NULL,
    planned_departure timestamptz NOT NULL,
    planned_arrival   timestamptz NOT NULL,
    PRIMARY KEY (shipment_id, seq),
    CONSTRAINT shipment_legs_shipment_fk FOREIGN KEY (org_id, shipment_id)
        REFERENCES shipments (org_id, id) ON DELETE RESTRICT,
    CONSTRAINT shipment_legs_seq_range CHECK (seq BETWEEN 1 AND 10),
    CONSTRAINT shipment_legs_sites CHECK (
        char_length(btrim(origin)) BETWEEN 1 AND 120
        AND char_length(btrim(destination)) BETWEEN 1 AND 120
        AND origin <> destination
    ),
    CONSTRAINT shipment_legs_mode_known CHECK (mode IN ('road', 'air', 'sea', 'rail')),
    CONSTRAINT shipment_legs_window CHECK (planned_arrival > planned_departure)
);

-- Append-only lifecycle log: one row per shipment version.
CREATE TABLE shipment_events (
    shipment_id uuid        NOT NULL,
    version     integer     NOT NULL,
    org_id      uuid        NOT NULL,
    action      text        NOT NULL,
    from_status text,
    to_status   text        NOT NULL,
    reason      text,
    at          timestamptz NOT NULL,
    actor       uuid        NOT NULL REFERENCES users (id),
    PRIMARY KEY (shipment_id, version),
    CONSTRAINT shipment_events_shipment_fk FOREIGN KEY (org_id, shipment_id)
        REFERENCES shipments (org_id, id) ON DELETE RESTRICT,
    CONSTRAINT shipment_events_action_known CHECK (action IN ('create', 'start', 'deliver', 'close', 'cancel')),
    CONSTRAINT shipment_events_created_first CHECK ((action = 'create') = (version = 1) AND (action = 'create') = (from_status IS NULL))
);

-- +goose StatementBegin
CREATE FUNCTION coldtrace_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME USING ERRCODE = 'check_violation';
END
$$;
-- +goose StatementEnd

CREATE TRIGGER product_profile_versions_append_only BEFORE UPDATE OR DELETE ON product_profile_versions
    FOR EACH ROW EXECUTE FUNCTION coldtrace_append_only();
CREATE TRIGGER shipment_legs_append_only BEFORE UPDATE OR DELETE ON shipment_legs
    FOR EACH ROW EXECUTE FUNCTION coldtrace_append_only();
CREATE TRIGGER shipment_events_append_only BEFORE UPDATE OR DELETE ON shipment_events
    FOR EACH ROW EXECUTE FUNCTION coldtrace_append_only();

-- A profile keeps its organization and code; latest_version only moves
-- forward one step at a time (the new version row is inserted alongside).
-- +goose StatementBegin
CREATE FUNCTION product_profiles_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'product profiles are never deleted' USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.org_id <> OLD.org_id OR NEW.code <> OLD.code OR NEW.created_by <> OLD.created_by OR NEW.created_at <> OLD.created_at THEN
        RAISE EXCEPTION 'product profile % identity is immutable', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.latest_version NOT IN (OLD.latest_version, OLD.latest_version + 1) THEN
        RAISE EXCEPTION 'product profile % version must move forward by one', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER product_profiles_guard BEFORE UPDATE OR DELETE ON product_profiles
    FOR EACH ROW EXECUTE FUNCTION product_profiles_guard();

-- The lifecycle lives here as well as in internal/shipments, so no client
-- (or bug) can skip a step: planned → in_transit → delivered → closed, or
-- planned → canceled. Every change bumps version by exactly one.
-- +goose StatementBegin
CREATE FUNCTION shipments_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'shipments are never deleted' USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.org_id <> OLD.org_id OR NEW.reference <> OLD.reference OR NEW.created_by <> OLD.created_by
        OR NEW.created_at <> OLD.created_at OR NEW.planned_start <> OLD.planned_start OR NEW.planned_end <> OLD.planned_end THEN
        RAISE EXCEPTION 'shipment % identity is immutable', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF (NEW.profile_id, NEW.profile_version) IS DISTINCT FROM (OLD.profile_id, OLD.profile_version) AND OLD.status <> 'planned' THEN
        RAISE EXCEPTION 'shipment % profile is fixed once it left planned', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.status IN ('closed', 'canceled') THEN
        RAISE EXCEPTION 'shipment % is %', OLD.id, OLD.status USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.status <> OLD.status AND (OLD.status, NEW.status) NOT IN (
        ('planned', 'in_transit'), ('planned', 'canceled'), ('in_transit', 'delivered'), ('delivered', 'closed')
    ) THEN
        RAISE EXCEPTION 'shipment % cannot move from % to %', OLD.id, OLD.status, NEW.status USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.version <> OLD.version + 1 THEN
        RAISE EXCEPTION 'shipment % version must increase by one', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER shipments_guard BEFORE UPDATE OR DELETE ON shipments
    FOR EACH ROW EXECUTE FUNCTION shipments_guard();

-- +goose Down
DROP TABLE shipment_events;
DROP TABLE shipment_legs;
DROP TABLE shipments;
DROP FUNCTION shipments_guard();
DROP TABLE product_profile_versions;
DROP TABLE product_profiles;
DROP FUNCTION product_profiles_guard();
DROP FUNCTION coldtrace_append_only();
