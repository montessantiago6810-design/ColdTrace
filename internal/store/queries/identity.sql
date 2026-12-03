-- name: CreateUser :one
INSERT INTO users (email, display_name, password_hash)
VALUES (@email, @display_name, @password_hash)
RETURNING id, email, display_name, password_hash, created_at, disabled_at;

-- name: GetUserByEmail :one
SELECT id, email, display_name, password_hash, created_at, disabled_at
FROM users
WHERE email = @email;

-- name: SetUserPassword :exec
UPDATE users SET password_hash = @password_hash WHERE id = @id;

-- name: UpsertMembership :one
INSERT INTO memberships (org_id, user_id, roles)
VALUES (@org_id, @user_id, @roles)
ON CONFLICT (org_id, user_id) DO UPDATE SET roles = EXCLUDED.roles
RETURNING org_id, user_id, roles, created_at;

-- name: ListMembershipsForUser :many
SELECT o.id AS org_id, o.slug AS org_slug, o.name AS org_name, m.roles
FROM memberships m
JOIN organizations o ON o.id = m.org_id
WHERE m.user_id = @user_id
ORDER BY o.slug;

-- name: GetMembershipBySlug :one
SELECT o.id AS org_id, o.slug AS org_slug, o.name AS org_name, m.roles
FROM memberships m
JOIN organizations o ON o.id = m.org_id
WHERE m.user_id = @user_id AND o.slug = @org_slug;

-- name: ListOrgMembers :many
SELECT u.id, u.email, u.display_name, m.roles, m.created_at
FROM memberships m
JOIN users u ON u.id = m.user_id
WHERE m.org_id = @org_id
ORDER BY u.email;

-- name: CreateSession :exec
INSERT INTO sessions (token_hash, user_id, csrf_hash, created_at, last_seen_at, expires_at)
VALUES (@token_hash, @user_id, @csrf_hash, @created_at, @created_at, @expires_at);

-- name: GetLiveSession :one
-- A session is live when it is not revoked, not past its absolute expiry,
-- used within the idle window, and its user is not disabled.
SELECT s.user_id, s.csrf_hash, s.created_at, s.last_seen_at, s.expires_at,
       u.email, u.display_name
FROM sessions s
JOIN users u ON u.id = s.user_id
WHERE s.token_hash = @token_hash
  AND s.revoked_at IS NULL
  AND s.expires_at > @now::timestamptz
  AND s.last_seen_at > @idle_cutoff::timestamptz
  AND u.disabled_at IS NULL;

-- name: TouchSession :exec
UPDATE sessions SET last_seen_at = @now::timestamptz
WHERE token_hash = @token_hash AND revoked_at IS NULL AND last_seen_at < @now::timestamptz;

-- name: RevokeSession :exec
UPDATE sessions SET revoked_at = @now::timestamptz
WHERE token_hash = @token_hash AND revoked_at IS NULL;

-- name: RevokeUserSessions :execrows
UPDATE sessions SET revoked_at = @now::timestamptz
WHERE user_id = @user_id AND revoked_at IS NULL;
