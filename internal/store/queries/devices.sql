-- name: CreateDevice :one
INSERT INTO devices (org_id, serial, kind, display_name, calibration_due_on, credential_hash, created_by)
VALUES (@org_id, @serial, @kind, @display_name, @calibration_due_on, @credential_hash, @created_by)
RETURNING *;

-- name: ListDevices :many
SELECT *
FROM devices
WHERE org_id = @org_id
ORDER BY serial
LIMIT @max_rows;

-- name: GetDevice :one
SELECT *
FROM devices
WHERE org_id = @org_id AND id = @id;

-- name: LockDevice :one
SELECT *
FROM devices
WHERE org_id = @org_id AND id = @id
FOR UPDATE;

-- name: RevokeDevice :one
UPDATE devices
SET status = 'revoked', revoked_at = @now::timestamptz, revoked_by = @revoked_by::uuid
WHERE org_id = @org_id AND id = @id AND status = 'active'
RETURNING *;

-- name: GetDeviceCredential :one
-- Backfill signature check: the device in any organization. The caller
-- answers every failure the same way, so the org is not part of the key.
SELECT id, org_id, kind, status, credential_hash
FROM devices
WHERE id = @id;

-- name: ActiveDeviceIDs :many
SELECT id
FROM devices
WHERE org_id = @org_id AND id = ANY(@ids::uuid[]) AND status = 'active';
