-- +goose Up
-- People, their roles per organization, browser sessions and the device
-- registry. Secrets are never stored in clear: passwords as argon2id PHC
-- strings, session and CSRF tokens and device secrets as SHA-256 digests.

CREATE TABLE users (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    email         text        NOT NULL,
    display_name  text        NOT NULL,
    password_hash text        NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    disabled_at   timestamptz,
    CONSTRAINT users_email_key UNIQUE (email),
    -- Emails are stored normalized (trimmed, lower case) by the application.
    CONSTRAINT users_email_format CHECK (email = lower(btrim(email)) AND email ~ '^[^@[:space:]]+@[^@[:space:]]+$' AND char_length(email) <= 254),
    CONSTRAINT users_display_name_length CHECK (char_length(btrim(display_name)) BETWEEN 1 AND 120),
    CONSTRAINT users_password_hash_format CHECK (password_hash LIKE '$argon2id$%')
);

CREATE TABLE memberships (
    org_id     uuid        NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
    user_id    uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    roles      text[]      NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, user_id),
    CONSTRAINT memberships_roles_known CHECK (
        cardinality(roles) BETWEEN 1 AND 5
        AND roles <@ ARRAY['dispatcher', 'quality_reviewer', 'site_manager', 'auditor', 'device_admin']::text[]
    )
);

CREATE INDEX memberships_user_idx ON memberships (user_id);

COMMENT ON COLUMN memberships.roles IS 'Charter roles. Checked server-side on every request (internal/auth).';

CREATE TABLE sessions (
    token_hash   bytea       PRIMARY KEY,
    user_id      uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    csrf_hash    bytea       NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    revoked_at   timestamptz,
    CONSTRAINT sessions_token_hash_len CHECK (octet_length(token_hash) = 32),
    CONSTRAINT sessions_csrf_hash_len CHECK (octet_length(csrf_hash) = 32),
    CONSTRAINT sessions_expiry_after_start CHECK (expires_at > created_at)
);

CREATE INDEX sessions_user_idx ON sessions (user_id);

CREATE TABLE devices (
    id                 uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id             uuid        NOT NULL REFERENCES organizations (id) ON DELETE RESTRICT,
    serial             text        NOT NULL,
    kind               text        NOT NULL,
    display_name       text        NOT NULL,
    calibration_due_on date        NOT NULL,
    status             text        NOT NULL DEFAULT 'active',
    credential_hash    bytea       NOT NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    created_by         uuid        NOT NULL REFERENCES users (id),
    revoked_at         timestamptz,
    revoked_by         uuid        REFERENCES users (id),
    CONSTRAINT devices_org_serial_key UNIQUE (org_id, serial),
    CONSTRAINT devices_serial_format CHECK (serial ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$'),
    CONSTRAINT devices_kind_known CHECK (kind IN ('sensor', 'gateway')),
    CONSTRAINT devices_display_name_length CHECK (char_length(btrim(display_name)) BETWEEN 1 AND 120),
    CONSTRAINT devices_status_known CHECK (status IN ('active', 'revoked')),
    CONSTRAINT devices_credential_hash_len CHECK (octet_length(credential_hash) = 32),
    -- Revocation details exist exactly when the device is revoked.
    CONSTRAINT devices_revocation_consistent CHECK (
        (status = 'active' AND revoked_at IS NULL AND revoked_by IS NULL)
        OR (status = 'revoked' AND revoked_at IS NOT NULL AND revoked_by IS NOT NULL)
    )
);

CREATE INDEX devices_org_calibration_idx ON devices (org_id, calibration_due_on);

COMMENT ON COLUMN devices.credential_hash IS 'SHA-256 of the device secret; the secret is shown once at registration.';

-- Revocation is final, and a device never moves to another organization or
-- changes its serial: readings and evidence refer to it by id.
-- +goose StatementBegin
CREATE FUNCTION devices_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.org_id <> OLD.org_id OR NEW.serial <> OLD.serial OR NEW.created_by <> OLD.created_by THEN
        RAISE EXCEPTION 'device % identity is immutable', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.status = 'revoked' AND ROW(NEW.*) IS DISTINCT FROM ROW(OLD.*) THEN
        RAISE EXCEPTION 'device % is revoked', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER devices_guard BEFORE UPDATE ON devices
    FOR EACH ROW EXECUTE FUNCTION devices_guard();

-- +goose Down
DROP TRIGGER devices_guard ON devices;
DROP FUNCTION devices_guard();
DROP TABLE devices;
DROP TABLE sessions;
DROP TABLE memberships;
DROP TABLE users;
