-- name: CreateProductProfile :one
INSERT INTO product_profiles (org_id, code, name, created_by)
VALUES (@org_id, @code, @name, @created_by)
RETURNING *;

-- name: InsertProfileVersion :one
INSERT INTO product_profile_versions (
    profile_id, version, org_id, min_c_milli, max_c_milli, max_excursion_min, max_cumulative_min,
    mkt_limit_c_milli, activation_energy_j_per_mol, change_note, created_by
) VALUES (
    @profile_id, @version, @org_id, @min_c_milli, @max_c_milli, @max_excursion_min, @max_cumulative_min,
    sqlc.narg('mkt_limit_c_milli'), @activation_energy_j_per_mol, @change_note, @created_by
)
RETURNING *;

-- name: LockProductProfile :one
SELECT *
FROM product_profiles
WHERE org_id = @org_id AND id = @id
FOR UPDATE;

-- name: ShareLockProductProfile :one
-- Taken while creating a shipment so a concurrent new version waits and
-- the pinned version is the latest one at commit.
SELECT *
FROM product_profiles
WHERE org_id = @org_id AND id = @id
FOR SHARE;

-- name: BumpProfileVersion :one
UPDATE product_profiles
SET latest_version = latest_version + 1, updated_at = @now::timestamptz
WHERE org_id = @org_id AND id = @id AND latest_version = @base_version
RETURNING *;

-- name: GetProductProfile :one
SELECT *
FROM product_profiles
WHERE org_id = @org_id AND id = @id;

-- name: ListProductProfiles :many
SELECT sqlc.embed(p), sqlc.embed(v)
FROM product_profiles p
JOIN product_profile_versions v ON v.profile_id = p.id AND v.version = p.latest_version
WHERE p.org_id = @org_id
ORDER BY p.code
LIMIT @max_rows;

-- name: ListProfileVersions :many
SELECT *
FROM product_profile_versions
WHERE org_id = @org_id AND profile_id = @profile_id
ORDER BY version DESC;

-- name: GetProfileVersion :one
SELECT *
FROM product_profile_versions
WHERE org_id = @org_id AND profile_id = @profile_id AND version = @version;

-- name: CreateShipment :one
INSERT INTO shipments (org_id, reference, profile_id, profile_version, planned_start, planned_end, created_by, created_at, updated_at)
VALUES (@org_id, @reference, @profile_id, @profile_version, @planned_start, @planned_end, @created_by, @now::timestamptz, @now::timestamptz)
RETURNING *;

-- name: InsertShipmentLeg :exec
INSERT INTO shipment_legs (shipment_id, seq, org_id, origin, destination, mode, planned_departure, planned_arrival)
VALUES (@shipment_id, @seq, @org_id, @origin, @destination, @mode, @planned_departure, @planned_arrival);

-- name: InsertShipmentEvent :exec
INSERT INTO shipment_events (shipment_id, version, org_id, action, from_status, to_status, reason, at, actor)
VALUES (@shipment_id, @version, @org_id, @action, sqlc.narg('from_status'), @to_status, sqlc.narg('reason'), @at, @actor);

-- name: GetShipment :one
SELECT *
FROM shipments
WHERE org_id = @org_id AND id = @id;

-- name: LockShipment :one
SELECT *
FROM shipments
WHERE org_id = @org_id AND id = @id
FOR UPDATE;

-- name: ListShipments :many
-- Newest first; the keyset cursor is (created_at, id) of the last row.
SELECT shipments.*
FROM shipments
WHERE shipments.org_id = @org_id
  AND (sqlc.narg('status')::text IS NULL OR shipments.status = sqlc.narg('status')::text)
  AND (sqlc.narg('planned_from')::timestamptz IS NULL OR shipments.planned_start >= sqlc.narg('planned_from')::timestamptz)
  AND (sqlc.narg('planned_before')::timestamptz IS NULL OR shipments.planned_start < sqlc.narg('planned_before')::timestamptz)
  -- Leg filters match any leg; sites compare trimmed and case-insensitive.
  AND (sqlc.narg('mode')::text IS NULL OR EXISTS (
        SELECT 1 FROM shipment_legs l
        WHERE l.org_id = shipments.org_id AND l.shipment_id = shipments.id AND l.mode = sqlc.narg('mode')::text))
  AND (sqlc.narg('origin')::text IS NULL OR EXISTS (
        SELECT 1 FROM shipment_legs l
        WHERE l.org_id = shipments.org_id AND l.shipment_id = shipments.id
          AND lower(btrim(l.origin)) = lower(sqlc.narg('origin')::text)))
  AND (sqlc.narg('destination')::text IS NULL OR EXISTS (
        SELECT 1 FROM shipment_legs l
        WHERE l.org_id = shipments.org_id AND l.shipment_id = shipments.id
          AND lower(btrim(l.destination)) = lower(sqlc.narg('destination')::text)))
  -- 'any' matches an alert of any rule; otherwise the rule kind.
  AND (sqlc.narg('alert_rule')::text IS NULL OR EXISTS (
        SELECT 1 FROM alerts a
        WHERE a.org_id = shipments.org_id AND a.shipment_id = shipments.id
          AND (sqlc.narg('alert_rule')::text = 'any' OR a.rule = sqlc.narg('alert_rule')::text)))
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (shipments.created_at, shipments.id) < (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::uuid))
ORDER BY shipments.created_at DESC, shipments.id DESC
LIMIT @max_rows;

-- name: ListShipmentLegs :many
SELECT *
FROM shipment_legs
WHERE org_id = @org_id AND shipment_id = @shipment_id
ORDER BY seq;

-- name: ListShipmentEvents :many
SELECT *
FROM shipment_events
WHERE org_id = @org_id AND shipment_id = @shipment_id
ORDER BY version;

-- name: StartShipment :one
UPDATE shipments
SET status = 'in_transit', actual_start = @at::timestamptz, version = version + 1, updated_at = @at::timestamptz
WHERE org_id = @org_id AND id = @id AND status = 'planned' AND version = @expected_version
RETURNING *;

-- name: DeliverShipment :one
UPDATE shipments
SET status = 'delivered', actual_end = @at::timestamptz, version = version + 1, updated_at = @at::timestamptz
WHERE org_id = @org_id AND id = @id AND status = 'in_transit' AND version = @expected_version
RETURNING *;

-- name: CloseShipment :one
UPDATE shipments
SET status = 'closed', closed_at = @at::timestamptz, version = version + 1, updated_at = @at::timestamptz
WHERE org_id = @org_id AND id = @id AND status = 'delivered' AND version = @expected_version
RETURNING *;

-- name: CancelShipment :one
UPDATE shipments
SET status = 'canceled', canceled_at = @at::timestamptz, cancel_reason = @reason::text,
    version = version + 1, updated_at = @at::timestamptz
WHERE org_id = @org_id AND id = @id AND status = 'planned' AND version = @expected_version
RETURNING *;
