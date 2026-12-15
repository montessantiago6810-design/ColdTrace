-- +goose Up
-- QA dispositions of case files (internal/cases).
--
-- A quality reviewer decides once per case what happens to the product:
-- release, quarantine or reject. The decision names the evidence snapshot
-- the reviewer saw (it must be the case's own), records when the reviewer
-- re-entered their password (step-up, at most five minutes before the
-- decision) and carries the SHA-256 of its canonical record text. Rows are
-- never changed or deleted.

-- Lets a disposition reference a case together with its snapshot hash.
ALTER TABLE cases ADD CONSTRAINT cases_org_id_snapshot_key UNIQUE (org_id, id, snapshot_sha256);

CREATE TABLE case_dispositions (
    id                 uuid        PRIMARY KEY,
    org_id             uuid        NOT NULL,
    case_id            uuid        NOT NULL,
    decision           text        NOT NULL,
    rationale          text        NOT NULL,
    snapshot_sha256    text        NOT NULL,
    reauthenticated_at timestamptz NOT NULL,
    decided_by         uuid        NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
    decided_at         timestamptz NOT NULL,
    record_sha256      text        NOT NULL,
    CONSTRAINT case_dispositions_case_key UNIQUE (case_id),
    CONSTRAINT case_dispositions_case_fk FOREIGN KEY (org_id, case_id, snapshot_sha256)
        REFERENCES cases (org_id, id, snapshot_sha256) ON DELETE RESTRICT,
    CONSTRAINT case_dispositions_decision CHECK (decision IN ('release', 'quarantine', 'reject')),
    CONSTRAINT case_dispositions_rationale CHECK (char_length(rationale) BETWEEN 1 AND 2000 AND rationale = btrim(rationale)),
    CONSTRAINT case_dispositions_record_sha256 CHECK (record_sha256 ~ '^[0-9a-f]{64}$'),
    CONSTRAINT case_dispositions_step_up CHECK (
        reauthenticated_at <= decided_at AND decided_at - reauthenticated_at <= interval '5 minutes')
);

CREATE INDEX case_dispositions_org_decided_idx ON case_dispositions (org_id, decided_at DESC);

COMMENT ON TABLE case_dispositions IS 'One QA disposition per case, with step-up time and record hash (internal/cases).';

CREATE TRIGGER case_dispositions_append_only BEFORE UPDATE OR DELETE ON case_dispositions
    FOR EACH ROW EXECUTE FUNCTION coldtrace_append_only();

-- +goose Down
DROP TABLE case_dispositions;
ALTER TABLE cases DROP CONSTRAINT cases_org_id_snapshot_key;
