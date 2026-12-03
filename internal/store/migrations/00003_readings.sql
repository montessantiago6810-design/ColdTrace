-- +goose Up
-- Sensor readings. MQTT delivers at least once (QoS 1) and gateways resend
-- after reconnecting, so the same reading can arrive many times: the
-- unique key makes every insert idempotent (the ingestor uses
-- ON CONFLICT DO NOTHING). TimescaleDB requires the time column in every
-- unique key of a hypertable, hence (device_id, seq, measured_at).
--
-- With TimescaleDB (the Compose image) the table becomes a hypertable with
-- one-day chunks, compressed per device after seven days. Without it the
-- table stays a plain table: fine for tests and small local databases, the
-- partitioning fallback from the design notes is decided later.

-- Lets readings reference (org_id, device_id), so a reading can never point
-- at a device of another organization.
ALTER TABLE devices ADD CONSTRAINT devices_org_id_id_key UNIQUE (org_id, id);

CREATE TABLE readings (
    org_id       uuid        NOT NULL,
    device_id    uuid        NOT NULL,
    seq          bigint      NOT NULL,
    measured_at  timestamptz NOT NULL,
    received_at  timestamptz NOT NULL,
    temp_c_milli integer     NOT NULL,
    door_open    boolean,
    battery_pct  smallint,
    source       text        NOT NULL,
    CONSTRAINT readings_device_seq_time_key UNIQUE (device_id, seq, measured_at),
    CONSTRAINT readings_device_fk FOREIGN KEY (org_id, device_id) REFERENCES devices (org_id, id) ON DELETE RESTRICT,
    CONSTRAINT readings_seq_non_negative CHECK (seq >= 0),
    -- -100 °C to +100 °C, in milli-degrees Celsius.
    CONSTRAINT readings_temp_range CHECK (temp_c_milli BETWEEN -100000 AND 100000),
    CONSTRAINT readings_battery_range CHECK (battery_pct BETWEEN 0 AND 100),
    CONSTRAINT readings_source_known CHECK (source IN ('mqtt', 'backfill'))
);

CREATE INDEX readings_device_time_idx ON readings (device_id, measured_at DESC);

COMMENT ON TABLE readings IS 'Append-only sensor readings; duplicates are dropped on insert (internal/store/readings.go).';
COMMENT ON COLUMN readings.measured_at IS 'Device clock. Clock skew = measured_at - received_at, kept for the evaluator.';
COMMENT ON COLUMN readings.received_at IS 'When the ingestor received the message (server clock).';

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'timescaledb') THEN
        PERFORM create_hypertable('readings', by_range('measured_at', INTERVAL '1 day'));
        ALTER TABLE readings SET (
            timescaledb.compress,
            timescaledb.compress_segmentby = 'device_id',
            timescaledb.compress_orderby = 'measured_at, seq'
        );
        PERFORM add_compression_policy('readings', compress_after => INTERVAL '7 days');
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE readings;
ALTER TABLE devices DROP CONSTRAINT devices_org_id_id_key;
