-- +goose Up
-- Device assignments: which sensor measures which shipment, and when.
--
-- A reading belongs to a shipment when its device was assigned to that
-- shipment at measured_at (measured_at <@ valid_during). One sensor can
-- only be in one place at a time, so the database refuses two active
-- assignments of the same device whose periods overlap, whatever the
-- application does (exclusion constraint over a GiST index).
--
-- Periods are half-open [from, to). An open end (upper bound infinite)
-- means "until the shipment is delivered or the assignment is ended";
-- delivering or canceling the shipment closes every open period in the
-- same transaction (internal/store/shipments.go).

CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE TABLE device_assignments (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id       uuid        NOT NULL,
    shipment_id  uuid        NOT NULL,
    device_id    uuid        NOT NULL,
    valid_during tstzrange   NOT NULL,
    status       text        NOT NULL DEFAULT 'active',
    created_at   timestamptz NOT NULL,
    created_by   uuid        NOT NULL REFERENCES users (id),
    ended_at     timestamptz,
    ended_by     uuid        REFERENCES users (id),
    CONSTRAINT device_assignments_shipment_fk FOREIGN KEY (org_id, shipment_id)
        REFERENCES shipments (org_id, id) ON DELETE RESTRICT,
    CONSTRAINT device_assignments_device_fk FOREIGN KEY (org_id, device_id)
        REFERENCES devices (org_id, id) ON DELETE RESTRICT,
    CONSTRAINT device_assignments_status_known CHECK (status IN ('active', 'withdrawn')),
    CONSTRAINT device_assignments_period_shape CHECK (
        NOT isempty(valid_during)
        AND NOT lower_inf(valid_during)
        AND lower_inc(valid_during)
        AND NOT upper_inc(valid_during)
    ),
    CONSTRAINT device_assignments_ended_consistent CHECK (
        (ended_at IS NULL) = (ended_by IS NULL)
        AND (status = 'active' OR ended_at IS NOT NULL)
    ),
    -- Withdrawn assignments never started; they keep their period for the
    -- record but do not block the device.
    CONSTRAINT device_assignments_no_overlap EXCLUDE USING gist (
        device_id WITH =,
        valid_during WITH &&
    ) WHERE (status = 'active')
);

CREATE INDEX device_assignments_shipment_idx ON device_assignments (org_id, shipment_id, lower(valid_during));

COMMENT ON TABLE device_assignments IS 'Time-bounded sensor-to-shipment links; readings attach by measured_at <@ valid_during.';
COMMENT ON COLUMN device_assignments.status IS 'withdrawn = ended before it started; ignored by readings and the overlap rule.';

-- An assignment's device, shipment and start never change. The end may
-- only move earlier (or be set once on an open period), and a withdrawn
-- assignment is final. Nothing is deleted: readings already attached stay
-- explainable.
-- +goose StatementBegin
CREATE FUNCTION device_assignments_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'device assignments are never deleted' USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.org_id <> OLD.org_id OR NEW.shipment_id <> OLD.shipment_id OR NEW.device_id <> OLD.device_id
        OR NEW.created_at <> OLD.created_at OR NEW.created_by <> OLD.created_by
        OR lower(NEW.valid_during) <> lower(OLD.valid_during) THEN
        RAISE EXCEPTION 'device assignment % identity is immutable', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.status = 'withdrawn' THEN
        RAISE EXCEPTION 'device assignment % is withdrawn', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.status = 'withdrawn' AND NEW.valid_during <> OLD.valid_during THEN
        RAISE EXCEPTION 'device assignment % keeps its period when withdrawn', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.valid_during <> OLD.valid_during AND (
        upper_inf(NEW.valid_during)
        OR (NOT upper_inf(OLD.valid_during) AND upper(NEW.valid_during) > upper(OLD.valid_during))
    ) THEN
        RAISE EXCEPTION 'device assignment % can only end earlier', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER device_assignments_guard BEFORE UPDATE OR DELETE ON device_assignments
    FOR EACH ROW EXECUTE FUNCTION device_assignments_guard();

-- +goose Down
DROP TABLE device_assignments;
DROP FUNCTION device_assignments_guard();
