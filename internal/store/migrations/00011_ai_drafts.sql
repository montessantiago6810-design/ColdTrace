-- +goose Up
-- AI-drafted incident summaries for case files (internal/ai).
--
-- A draft is the model's answer to one facts envelope (built from the
-- case's verified snapshot, hashed in envelope_sha256). Drafts that pass
-- the validator are stored as 'draft' with their content and cited fact
-- IDs; drafts that fail are stored as 'rejected' with issue codes only
-- (never the model's text). A quality reviewer moves a 'draft' to
-- 'accepted' or 'dismissed' exactly once; nothing else ever changes and
-- drafts are never deleted.

-- Lets a draft reference a case of the same organization.
ALTER TABLE cases ADD CONSTRAINT cases_org_id_key UNIQUE (org_id, id);

CREATE TABLE ai_drafts (
    id                uuid        PRIMARY KEY,
    org_id            uuid        NOT NULL,
    case_id           uuid        NOT NULL,
    kind              text        NOT NULL,
    status            text        NOT NULL,
    envelope_sha256   text        NOT NULL,
    provider          text        NOT NULL,
    model             text        NOT NULL,
    prompt_version    text        NOT NULL,
    prompt_sha256     text        NOT NULL,
    content           jsonb,
    fact_refs         text[]      NOT NULL DEFAULT '{}',
    issues            jsonb       NOT NULL DEFAULT '[]',
    prompt_tokens     integer     NOT NULL,
    completion_tokens integer     NOT NULL,
    latency_ms        bigint      NOT NULL,
    created_by        uuid        NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
    created_at        timestamptz NOT NULL,
    decided_by        uuid        REFERENCES users (id) ON DELETE RESTRICT,
    decided_at        timestamptz,
    CONSTRAINT ai_drafts_case_fk FOREIGN KEY (org_id, case_id) REFERENCES cases (org_id, id) ON DELETE RESTRICT,
    CONSTRAINT ai_drafts_kind CHECK (kind = 'summary'),
    CONSTRAINT ai_drafts_status CHECK (status IN ('draft', 'rejected', 'accepted', 'dismissed')),
    CONSTRAINT ai_drafts_provider CHECK (provider IN ('mock', 'hosted', 'local')),
    CONSTRAINT ai_drafts_hashes CHECK (envelope_sha256 ~ '^[0-9a-f]{64}$' AND prompt_sha256 ~ '^[0-9a-f]{64}$'),
    CONSTRAINT ai_drafts_names CHECK (char_length(model) BETWEEN 1 AND 200 AND char_length(prompt_version) BETWEEN 1 AND 100),
    CONSTRAINT ai_drafts_usage CHECK (prompt_tokens >= 0 AND completion_tokens >= 0 AND latency_ms >= 0),
    CONSTRAINT ai_drafts_issues_array CHECK (jsonb_typeof(issues) = 'array'),
    -- Rejected drafts keep issues and no content; all others the opposite.
    CONSTRAINT ai_drafts_content CHECK (
        (status = 'rejected' AND content IS NULL AND jsonb_array_length(issues) > 0 AND cardinality(fact_refs) = 0)
        OR (status <> 'rejected' AND content IS NOT NULL AND jsonb_typeof(content) = 'object' AND jsonb_array_length(issues) = 0)),
    -- A decision is recorded with who and when, and only for decided drafts.
    CONSTRAINT ai_drafts_decision CHECK (
        (status IN ('accepted', 'dismissed')) = (decided_by IS NOT NULL)
        AND (decided_by IS NULL) = (decided_at IS NULL)
        AND (decided_at IS NULL OR decided_at >= created_at))
);

CREATE INDEX ai_drafts_case_idx ON ai_drafts (org_id, case_id, created_at DESC);
CREATE INDEX ai_drafts_org_created_idx ON ai_drafts (org_id, created_at);

COMMENT ON TABLE ai_drafts IS 'AI-drafted case summaries checked against the facts envelope (internal/ai); QA decides.';

-- +goose StatementBegin
CREATE FUNCTION ai_drafts_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'AI drafts are never deleted' USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.status <> 'draft' OR NEW.status NOT IN ('accepted', 'dismissed') THEN
        RAISE EXCEPTION 'AI draft % can only be decided once, from draft', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF (to_jsonb(NEW) - 'status' - 'decided_by' - 'decided_at') <> (to_jsonb(OLD) - 'status' - 'decided_by' - 'decided_at') THEN
        RAISE EXCEPTION 'AI draft % content is immutable', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER ai_drafts_guard BEFORE UPDATE OR DELETE ON ai_drafts
    FOR EACH ROW EXECUTE FUNCTION ai_drafts_guard();

-- +goose Down
DROP TABLE ai_drafts;
DROP FUNCTION ai_drafts_guard();
ALTER TABLE cases DROP CONSTRAINT cases_org_id_key;
