-- +goose Up
-- Postgres-backed job queue and ingest counters for the pipeline health page.
--
-- jobs: work that may fail and must be retried (internal/jobs). Workers
-- claim due rows with SKIP LOCKED and hold them under a lease; a failed
-- attempt is retried later with exponential backoff, and a job that used up
-- its attempts (or failed permanently) becomes dead: the dead-letter set
-- that the pipeline page lists and a site manager can requeue. A worker
-- that dies mid-job leaves an expired lease, which the next claim takes
-- over. Jobs are never deleted, and the kind/payload never change.
--
-- The first kind is "notify": the alerter moves each outbox event into one
-- notify job (dedupe key = the event id) in the same transaction that marks
-- the event published, so one undeliverable event no longer holds up the
-- others and its failures are counted instead of retried forever.
--
-- ingest_counters: per organization and UTC hour of receipt, what the ingest writers did
-- with the readings they received (stored, duplicates, dropped because the
-- device is unknown or revoked). Written in the same transaction as the
-- readings.

CREATE TABLE jobs (
    id           bigserial   PRIMARY KEY,
    org_id       uuid        NOT NULL REFERENCES organizations (id) ON DELETE RESTRICT,
    kind         text        NOT NULL,
    dedupe_key   text        NOT NULL,
    payload      jsonb       NOT NULL,
    status       text        NOT NULL DEFAULT 'queued',
    attempts     integer     NOT NULL DEFAULT 0,
    max_attempts integer     NOT NULL,
    run_after    timestamptz NOT NULL,
    lease_owner  text,
    lease_until  timestamptz,
    last_error   text,
    created_at   timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL,
    finished_at  timestamptz,
    CONSTRAINT jobs_dedupe_key UNIQUE (kind, dedupe_key),
    CONSTRAINT jobs_kind_format CHECK (kind ~ '^[a-z][a-z_]{0,39}$'),
    CONSTRAINT jobs_dedupe_key_length CHECK (char_length(dedupe_key) BETWEEN 1 AND 200),
    CONSTRAINT jobs_payload_object CHECK (jsonb_typeof(payload) = 'object'),
    CONSTRAINT jobs_status_known CHECK (status IN ('queued', 'running', 'succeeded', 'dead')),
    CONSTRAINT jobs_attempts CHECK (attempts >= 0 AND max_attempts BETWEEN 1 AND 100 AND attempts <= max_attempts),
    -- A running job has a lease; nothing else does.
    CONSTRAINT jobs_lease CHECK (
        (status = 'running') = (lease_owner IS NOT NULL) AND (lease_owner IS NULL) = (lease_until IS NULL)
        AND (lease_owner IS NULL OR char_length(lease_owner) BETWEEN 1 AND 200)
    ),
    -- Finished jobs (succeeded or dead) have a finish time; a dead job was
    -- tried at least once and says why it died.
    CONSTRAINT jobs_finished CHECK ((status IN ('succeeded', 'dead')) = (finished_at IS NOT NULL)),
    CONSTRAINT jobs_dead_reason CHECK (status <> 'dead' OR (attempts >= 1 AND last_error IS NOT NULL)),
    CONSTRAINT jobs_error_length CHECK (last_error IS NULL OR char_length(last_error) BETWEEN 1 AND 500)
);

-- Claim order: due queued jobs and expired leases, oldest first.
CREATE INDEX jobs_due_idx ON jobs (run_after, id) WHERE status IN ('queued', 'running');
CREATE INDEX jobs_org_status_idx ON jobs (org_id, status, id);

COMMENT ON TABLE jobs IS 'Postgres-backed job queue with retries and dead-lettering (internal/jobs, internal/store/jobs.go).';
COMMENT ON COLUMN jobs.attempts IS 'Attempts started so far; incremented when a worker claims the job.';

-- A job keeps what it is; attempts only grow; a succeeded job is final; a
-- dead job may only go back to queued (a manual retry, which may raise
-- max_attempts). Jobs are never deleted.
-- +goose StatementBegin
CREATE FUNCTION jobs_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'jobs are never deleted' USING ERRCODE = 'check_violation';
    END IF;
    IF ROW(NEW.id, NEW.org_id, NEW.kind, NEW.dedupe_key, NEW.payload, NEW.created_at)
        IS DISTINCT FROM ROW(OLD.id, OLD.org_id, OLD.kind, OLD.dedupe_key, OLD.payload, OLD.created_at) THEN
        RAISE EXCEPTION 'job % identity is immutable', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.attempts < OLD.attempts OR NEW.max_attempts < OLD.max_attempts THEN
        RAISE EXCEPTION 'job % attempts only grow', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.status = 'succeeded' AND NEW IS DISTINCT FROM OLD THEN
        RAISE EXCEPTION 'job % already succeeded', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.status = 'dead' AND NEW.status NOT IN ('dead', 'queued') THEN
        RAISE EXCEPTION 'dead job % can only be requeued', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER jobs_guard BEFORE UPDATE OR DELETE ON jobs
    FOR EACH ROW EXECUTE FUNCTION jobs_guard();

CREATE TABLE ingest_counters (
    org_id     uuid        NOT NULL REFERENCES organizations (id) ON DELETE RESTRICT,
    hour       timestamptz NOT NULL,
    received   bigint      NOT NULL DEFAULT 0,
    inserted   bigint      NOT NULL DEFAULT 0,
    duplicates bigint      NOT NULL DEFAULT 0,
    dropped    bigint      NOT NULL DEFAULT 0,
    PRIMARY KEY (org_id, hour),
    CONSTRAINT ingest_counters_hour CHECK (hour = date_trunc('hour', hour, 'UTC')),
    CONSTRAINT ingest_counters_sum CHECK (
        inserted >= 0 AND duplicates >= 0 AND dropped >= 0 AND received = inserted + duplicates + dropped
    )
);

COMMENT ON TABLE ingest_counters IS 'Readings received per organization and UTC hour, split by what the writer did with them.';
COMMENT ON COLUMN ingest_counters.dropped IS 'Readings for a device that is unknown in the organization or revoked.';

-- +goose Down
DROP TABLE ingest_counters;
DROP TABLE jobs;
DROP FUNCTION jobs_guard();
