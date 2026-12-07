-- +goose Up
-- Per-device rollups of readings in 1-minute and 15-minute buckets, read by
-- the shipment readings chart (internal/store/assignments.go) instead of
-- grouping raw readings on every request.
--
-- Both have the same columns: org_id, device_id, bucket (start of the
-- bucket, aligned to whole minutes / quarter hours in UTC), min_milli,
-- max_milli, sum_milli, n (readings in the bucket) and door_open_n. The
-- average is sum_milli / n, so rollups can be combined exactly.
--
-- With TimescaleDB both are continuous aggregates: readings_1m over the
-- readings hypertable, readings_15m stacked on readings_1m. Real-time
-- aggregation is on, so buckets newer than the last refresh are computed
-- from the source on read. Refresh policies re-materialize the last 92 days
-- (backfills are limited to 90): a backfilled reading older than the last
-- refresh shows up in the rollups after the next refresh (at most 1 minute
-- for readings_1m, 5 minutes more for readings_15m).
--
-- Without TimescaleDB (tests, small local databases) they are plain views
-- with the same columns and the same bucket boundaries, computed on read.

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'timescaledb') THEN
        EXECUTE $q$
            CREATE MATERIALIZED VIEW readings_1m
            WITH (timescaledb.continuous, timescaledb.materialized_only = false) AS
            SELECT org_id, device_id,
                   time_bucket(INTERVAL '1 minute', measured_at) AS bucket,
                   min(temp_c_milli) AS min_milli,
                   max(temp_c_milli) AS max_milli,
                   sum(temp_c_milli) AS sum_milli,
                   count(*) AS n,
                   sum(CASE WHEN door_open THEN 1 ELSE 0 END)::bigint AS door_open_n
            FROM readings
            GROUP BY org_id, device_id, time_bucket(INTERVAL '1 minute', measured_at)
            WITH NO DATA
        $q$;
        EXECUTE $q$
            CREATE MATERIALIZED VIEW readings_15m
            WITH (timescaledb.continuous, timescaledb.materialized_only = false) AS
            SELECT org_id, device_id,
                   time_bucket(INTERVAL '15 minutes', bucket) AS bucket,
                   min(min_milli) AS min_milli,
                   max(max_milli) AS max_milli,
                   sum(sum_milli)::bigint AS sum_milli,
                   sum(n)::bigint AS n,
                   sum(door_open_n)::bigint AS door_open_n
            FROM readings_1m
            GROUP BY org_id, device_id, time_bucket(INTERVAL '15 minutes', bucket)
            WITH NO DATA
        $q$;
        PERFORM add_continuous_aggregate_policy('readings_1m',
            start_offset => INTERVAL '92 days',
            end_offset => INTERVAL '1 minute',
            schedule_interval => INTERVAL '1 minute');
        PERFORM add_continuous_aggregate_policy('readings_15m',
            start_offset => INTERVAL '92 days',
            end_offset => INTERVAL '15 minutes',
            schedule_interval => INTERVAL '5 minutes');
    ELSE
        -- date_bin from 2000-01-01 UTC gives the same boundaries as
        -- time_bucket for widths that divide a day.
        CREATE VIEW readings_1m AS
            SELECT org_id, device_id,
                   date_bin(INTERVAL '1 minute', measured_at, TIMESTAMPTZ '2000-01-01 00:00:00+00') AS bucket,
                   min(temp_c_milli) AS min_milli,
                   max(temp_c_milli) AS max_milli,
                   sum(temp_c_milli) AS sum_milli,
                   count(*) AS n,
                   sum(CASE WHEN door_open THEN 1 ELSE 0 END)::bigint AS door_open_n
            FROM readings
            GROUP BY org_id, device_id, 3;
        CREATE VIEW readings_15m AS
            SELECT org_id, device_id,
                   date_bin(INTERVAL '15 minutes', measured_at, TIMESTAMPTZ '2000-01-01 00:00:00+00') AS bucket,
                   min(temp_c_milli) AS min_milli,
                   max(temp_c_milli) AS max_milli,
                   sum(temp_c_milli) AS sum_milli,
                   count(*) AS n,
                   sum(CASE WHEN door_open THEN 1 ELSE 0 END)::bigint AS door_open_n
            FROM readings
            GROUP BY org_id, device_id, 3;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'timescaledb') THEN
        DROP MATERIALIZED VIEW readings_15m;
        DROP MATERIALIZED VIEW readings_1m;
    ELSE
        DROP VIEW readings_15m;
        DROP VIEW readings_1m;
    END IF;
END
$$;
-- +goose StatementEnd
