package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/ai"
)

// DraftStore implements ai.DraftStore on PostgreSQL (migration 00011).
type DraftStore struct {
	pool *pgxpool.Pool
}

// NewDraftStore returns a store backed by pool.
func NewDraftStore(pool *pgxpool.Pool) *DraftStore {
	return &DraftStore{pool: pool}
}

var _ ai.DraftStore = (*DraftStore)(nil)

const draftColumns = `d.id, d.org_id, d.case_id, d.kind, d.status, d.envelope_sha256, d.provider, d.model, d.prompt_version,
	d.prompt_sha256, d.content, d.fact_refs, d.issues, d.prompt_tokens, d.completion_tokens, d.latency_ms,
	d.created_by, cu.display_name, d.created_at, d.decided_by, coalesce(du.display_name, ''), d.decided_at`

const draftFrom = ` FROM ai_drafts d
	JOIN users cu ON cu.id = d.created_by
	LEFT JOIN users du ON du.id = d.decided_by`

func scanDraft(row pgx.Row) (ai.Draft, error) {
	var d ai.Draft
	var content, issues []byte
	err := row.Scan(&d.ID, &d.OrgID, &d.CaseID, &d.Kind, &d.Status, &d.EnvelopeSHA256, &d.Provider, &d.Model, &d.PromptVersion,
		&d.PromptSHA256, &content, &d.FactRefs, &issues, &d.PromptTokens, &d.CompletionTokens, &d.LatencyMs,
		&d.CreatedBy, &d.CreatedByName, &d.CreatedAt, &d.DecidedBy, &d.DecidedByName, &d.DecidedAt)
	if err != nil {
		return ai.Draft{}, err
	}
	if content != nil {
		var c ai.Content
		if err := json.Unmarshal(content, &c); err != nil {
			return ai.Draft{}, fmt.Errorf("draft %s content: %w", d.ID, err)
		}
		d.Content = &c
	}
	if err := json.Unmarshal(issues, &d.Issues); err != nil {
		return ai.Draft{}, fmt.Errorf("draft %s issues: %w", d.ID, err)
	}
	if len(d.Issues) == 0 {
		d.Issues = nil
	}
	if len(d.FactRefs) == 0 {
		d.FactRefs = nil
	}
	d.CreatedAt = d.CreatedAt.UTC()
	if d.DecidedAt != nil {
		t := d.DecidedAt.UTC()
		d.DecidedAt = &t
	}
	return d, nil
}

// Insert implements ai.DraftStore.
func (s *DraftStore) Insert(ctx context.Context, d ai.Draft) (ai.Draft, error) {
	var content []byte
	if d.Content != nil {
		b, err := json.Marshal(d.Content)
		if err != nil {
			return ai.Draft{}, err
		}
		content = b
	}
	issues := d.Issues
	if issues == nil {
		issues = []ai.Issue{}
	}
	ib, err := json.Marshal(issues)
	if err != nil {
		return ai.Draft{}, err
	}
	refs := d.FactRefs
	if refs == nil {
		refs = []string{}
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO ai_drafts (id, org_id, case_id, kind, status, envelope_sha256, provider, model,
		prompt_version, prompt_sha256, content, fact_refs, issues, prompt_tokens, completion_tokens, latency_ms, created_by, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)`,
		d.ID, d.OrgID, d.CaseID, d.Kind, d.Status, d.EnvelopeSHA256, d.Provider, d.Model, d.PromptVersion, d.PromptSHA256,
		content, refs, ib, d.PromptTokens, d.CompletionTokens, d.LatencyMs, d.CreatedBy, d.CreatedAt)
	if err != nil {
		return ai.Draft{}, fmt.Errorf("insert draft: %w", err)
	}
	return s.Get(ctx, d.OrgID, d.CaseID, d.ID)
}

// List implements ai.DraftStore.
func (s *DraftStore) List(ctx context.Context, orgID, caseID uuid.UUID) ([]ai.Draft, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+draftColumns+draftFrom+`
		WHERE d.org_id = $1 AND d.case_id = $2 ORDER BY d.created_at DESC, d.id DESC LIMIT 100`, orgID, caseID)
	if err != nil {
		return nil, fmt.Errorf("list drafts: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ai.Draft, error) { return scanDraft(row) })
	if err != nil {
		return nil, fmt.Errorf("list drafts: %w", err)
	}
	return out, nil
}

// Get implements ai.DraftStore.
func (s *DraftStore) Get(ctx context.Context, orgID, caseID, id uuid.UUID) (ai.Draft, error) {
	d, err := scanDraft(s.pool.QueryRow(ctx, `SELECT `+draftColumns+draftFrom+`
		WHERE d.org_id = $1 AND d.case_id = $2 AND d.id = $3`, orgID, caseID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return ai.Draft{}, ai.ErrDraftNotFound
	}
	if err != nil {
		return ai.Draft{}, fmt.Errorf("get draft: %w", err)
	}
	return d, nil
}

// Decide implements ai.DraftStore. The conditional update decides a draft
// once even when two reviewers click at the same moment.
func (s *DraftStore) Decide(ctx context.Context, orgID, caseID, id uuid.UUID, status string, by uuid.UUID, at time.Time) (ai.Draft, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE ai_drafts SET status = $4, decided_by = $5, decided_at = $6
		WHERE org_id = $1 AND case_id = $2 AND id = $3 AND status = 'draft'`, orgID, caseID, id, status, by, at)
	if err != nil {
		return ai.Draft{}, fmt.Errorf("decide draft: %w", err)
	}
	if tag.RowsAffected() == 0 {
		if _, err := s.Get(ctx, orgID, caseID, id); err != nil {
			return ai.Draft{}, err
		}
		return ai.Draft{}, ai.ErrNotReviewable
	}
	return s.Get(ctx, orgID, caseID, id)
}

// CountSince implements ai.DraftStore.
func (s *DraftStore) CountSince(ctx context.Context, orgID uuid.UUID, t time.Time) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM ai_drafts WHERE org_id = $1 AND created_at >= $2`, orgID, t).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count drafts: %w", err)
	}
	return n, nil
}
