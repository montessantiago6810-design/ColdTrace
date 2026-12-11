-- +goose Up
-- Live change notices for the dashboard and incident case files.
--
-- Changes to alerts, shipments and cases send a small NOTIFY on the
-- coldtrace_live channel. The API's listener (internal/store/live.go)
-- turns them into Server-Sent Events for subscribers of the same
-- organization. A notice names only the organization, the kind of row and
-- its id; clients refetch the data through the permission-checked REST
-- routes.
--
-- A case freezes the evidence of a shipment at one moment: the exact
-- snapshot bytes are stored with their SHA-256, the database checks that
-- the hash matches, and the row can never change or be deleted.

-- +goose StatementBegin
CREATE FUNCTION coldtrace_live_notify() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND NEW IS NOT DISTINCT FROM OLD THEN
        RETURN NEW;
    END IF;
    PERFORM pg_notify('coldtrace_live', json_build_object(
        'org', NEW.org_id, 'kind', TG_ARGV[0], 'id', NEW.id)::text);
    RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER alerts_live AFTER INSERT OR UPDATE ON alerts
    FOR EACH ROW EXECUTE FUNCTION coldtrace_live_notify('alert');
CREATE TRIGGER shipments_live AFTER INSERT OR UPDATE ON shipments
    FOR EACH ROW EXECUTE FUNCTION coldtrace_live_notify('shipment');

-- Lets a case reference an alert of the same shipment and organization.
ALTER TABLE alerts ADD CONSTRAINT alerts_org_shipment_id_key UNIQUE (org_id, shipment_id, id);

CREATE TABLE cases (
    id              uuid        PRIMARY KEY,
    org_id          uuid        NOT NULL REFERENCES organizations (id) ON DELETE RESTRICT,
    number          integer     NOT NULL,
    shipment_id     uuid        NOT NULL,
    alert_id        uuid,
    title           text        NOT NULL,
    note            text,
    snapshot_format text        NOT NULL,
    snapshot        bytea       NOT NULL,
    snapshot_sha256 text        NOT NULL,
    readings        integer     NOT NULL,
    created_by      uuid        NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
    created_at      timestamptz NOT NULL,
    CONSTRAINT cases_org_number_key UNIQUE (org_id, number),
    CONSTRAINT cases_shipment_fk FOREIGN KEY (org_id, shipment_id)
        REFERENCES shipments (org_id, id) ON DELETE RESTRICT,
    CONSTRAINT cases_alert_fk FOREIGN KEY (org_id, shipment_id, alert_id)
        REFERENCES alerts (org_id, shipment_id, id) ON DELETE RESTRICT,
    CONSTRAINT cases_number_positive CHECK (number >= 1),
    CONSTRAINT cases_title_length CHECK (char_length(btrim(title)) BETWEEN 1 AND 200 AND title = btrim(title)),
    CONSTRAINT cases_note_length CHECK (note IS NULL OR char_length(btrim(note)) BETWEEN 1 AND 2000),
    CONSTRAINT cases_snapshot_format CHECK (snapshot_format = 'coldtrace-case-snapshot/1'),
    -- The stored hash is always the hash of the stored bytes.
    CONSTRAINT cases_snapshot_sha256 CHECK (snapshot_sha256 = encode(sha256(snapshot), 'hex')),
    CONSTRAINT cases_snapshot_size CHECK (octet_length(snapshot) BETWEEN 2 AND 67108864),
    CONSTRAINT cases_readings CHECK (readings >= 0)
);

-- One case per alert; cases without an alert are not limited.
CREATE UNIQUE INDEX cases_alert_key ON cases (alert_id) WHERE alert_id IS NOT NULL;
CREATE INDEX cases_org_created_idx ON cases (org_id, created_at DESC, id);
CREATE INDEX cases_shipment_idx ON cases (org_id, shipment_id, created_at);

COMMENT ON TABLE cases IS 'Incident case files with a frozen, hashed evidence snapshot (internal/cases).';
COMMENT ON COLUMN cases.snapshot IS 'Exact JSON bytes of the evidence snapshot; hashed as stored, never re-encoded.';

CREATE TRIGGER cases_append_only BEFORE UPDATE OR DELETE ON cases
    FOR EACH ROW EXECUTE FUNCTION coldtrace_append_only();
CREATE TRIGGER cases_live AFTER INSERT ON cases
    FOR EACH ROW EXECUTE FUNCTION coldtrace_live_notify('case');

-- +goose Down
DROP TABLE cases;
ALTER TABLE alerts DROP CONSTRAINT alerts_org_shipment_id_key;
DROP TRIGGER shipments_live ON shipments;
DROP TRIGGER alerts_live ON alerts;
DROP FUNCTION coldtrace_live_notify();
