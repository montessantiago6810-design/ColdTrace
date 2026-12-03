-- name: ListDeviceReadings :many
-- Readings of one device in [from, to), oldest first. Org-scoped.
SELECT *
FROM readings
WHERE org_id = @org_id
  AND device_id = @device_id
  AND measured_at >= @from_time::timestamptz
  AND measured_at < @to_time::timestamptz
ORDER BY measured_at, seq
LIMIT @max_rows;

-- name: CountDeviceReadings :one
SELECT count(*)
FROM readings
WHERE org_id = @org_id AND device_id = @device_id;
