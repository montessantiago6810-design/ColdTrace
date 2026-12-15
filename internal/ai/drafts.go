package ai

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/cases"
)

// Draft statuses. A validated draft waits for review (draft) until a
// quality reviewer accepts or dismisses it; a draft that failed validation
// is stored as rejected with its issues and no content.
const (
	StatusDraft     = "draft"
	StatusRejected  = "rejected"
	StatusAccepted  = "accepted"
	StatusDismissed = "dismissed"
)

// KindSummary is the only draft kind so far (CAPA drafts come later).
const KindSummary = "summary"

// Errors returned by DraftService and DraftStore.
var (
	ErrDisabled        = errors.New("ai: drafting is turned off")
	ErrNotVerified     = errors.New("ai: the case snapshot does not match its hash")
	ErrBudgetExhausted = errors.New("ai: daily draft budget used up")
	ErrDraftNotFound   = errors.New("ai: draft not found")
	ErrNotReviewable   = errors.New("ai: draft is not waiting for review")
)

// Draft is one stored summary attempt.
type Draft struct {
	ID             uuid.UUID
	OrgID          uuid.UUID
	CaseID         uuid.UUID
	Kind           string
	Status         string
	EnvelopeSHA256 string
	Provider       string
	Model          string
	PromptVersion  string
	PromptSHA256   string
	// Content is set unless the draft was rejected.
	Content  *Content
	FactRefs []string
	Issues   []Issue

	PromptTokens     int
	CompletionTokens int
	LatencyMs        int64

	CreatedBy     uuid.UUID
	CreatedByName string
	CreatedAt     time.Time
	DecidedBy     *uuid.UUID
	DecidedByName string
	DecidedAt     *time.Time
}

// Decision is a reviewer's verdict on a draft.
type Decision string

// Decisions.
const (
	DecisionAccept  Decision = "accept"
	DecisionDismiss Decision = "dismiss"
)

// DraftStore persists drafts. Insert and List are scoped to the case's
// organization; Decide changes a draft from draft to accepted or dismissed
// exactly once and returns ErrNotReviewable otherwise.
type DraftStore interface {
	Insert(ctx context.Context, d Draft) (Draft, error)
	List(ctx context.Context, orgID, caseID uuid.UUID) ([]Draft, error)
	Get(ctx context.Context, orgID, caseID, id uuid.UUID) (Draft, error)
	Decide(ctx context.Context, orgID, caseID, id uuid.UUID, status string, by uuid.UUID, at time.Time) (Draft, error)
	// CountSince counts an organization's drafts created at or after t.
	CountSince(ctx context.Context, orgID uuid.UUID, t time.Time) (int, error)
}

// CaseReader is the part of cases.Service the drafts need.
type CaseReader interface {
	Get(ctx context.Context, orgID, id uuid.UUID) (cases.Detail, error)
}

// Settings configure a DraftService.
type Settings struct {
	// Model nil turns drafting off (ErrDisabled); facts still work.
	Model Summarizer
	// Timeout bounds one model call (default 30s).
	Timeout time.Duration
	// DailyLimit is the drafts per organization per UTC day (0: no limit).
	DailyLimit int
	Now        func() time.Time
	Logger     *slog.Logger
}

// DraftService builds envelopes, asks the model and stores drafts.
type DraftService struct {
	cases CaseReader
	store DraftStore
	s     Settings
}

// NewDraftService returns a service.
func NewDraftService(cs CaseReader, store DraftStore, s Settings) *DraftService {
	if s.Timeout <= 0 {
		s.Timeout = 30 * time.Second
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Logger == nil {
		s.Logger = slog.New(slog.DiscardHandler)
	}
	return &DraftService{cases: cs, store: store, s: s}
}

// Enabled reports whether a model is configured.
func (s *DraftService) Enabled() bool { return s.s.Model != nil }

// Facts returns the envelope of a case. It returns cases.ErrNotFound or
// ErrNotVerified.
func (s *DraftService) Facts(ctx context.Context, orgID, caseID uuid.UUID) (Envelope, error) {
	d, err := s.cases.Get(ctx, orgID, caseID)
	if err != nil {
		return Envelope{}, err
	}
	if !d.Verified {
		return Envelope{}, ErrNotVerified
	}
	return BuildEnvelope(d.Decoded, d.SnapshotSHA256), nil
}

// Generate asks the model for a summary of the case and stores the
// result: a draft when it passes Validate, else a rejected draft with the
// issues. Outages return an error wrapping ErrUnavailable and store
// nothing.
func (s *DraftService) Generate(ctx context.Context, orgID, caseID, by uuid.UUID) (Draft, error) {
	if s.s.Model == nil {
		return Draft{}, ErrDisabled
	}
	env, err := s.Facts(ctx, orgID, caseID)
	if err != nil {
		return Draft{}, err
	}
	now := s.s.Now().UTC()
	if s.s.DailyLimit > 0 {
		day := now.Truncate(24 * time.Hour)
		n, err := s.store.CountSince(ctx, orgID, day)
		if err != nil {
			return Draft{}, err
		}
		if n >= s.s.DailyLimit {
			return Draft{}, ErrBudgetExhausted
		}
	}
	raw, digest, err := env.Encode()
	if err != nil {
		return Draft{}, err
	}
	system, promptSHA := Prompt()

	callCtx, cancel := context.WithTimeout(ctx, s.s.Timeout)
	defer cancel()
	start := time.Now()
	resp, err := s.s.Model.Summarize(callCtx, Request{System: system, Envelope: raw, Facts: env})
	latency := time.Since(start).Milliseconds()
	if err != nil {
		if !errors.Is(err, ErrUnavailable) {
			err = fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		s.s.Logger.WarnContext(ctx, "summary model unavailable", slog.String("org_id", orgID.String()),
			slog.String("case_id", caseID.String()), slog.String("provider", s.s.Model.Provider()), slog.Int64("latency_ms", latency))
		return Draft{}, err
	}

	v := Validate(resp.Content, env)
	d := Draft{
		ID: uuid.New(), OrgID: orgID, CaseID: caseID, Kind: KindSummary, EnvelopeSHA256: digest,
		Provider: s.s.Model.Provider(), Model: resp.Model, PromptVersion: PromptVersion, PromptSHA256: promptSHA,
		PromptTokens: resp.PromptTokens, CompletionTokens: resp.CompletionTokens, LatencyMs: latency,
		CreatedBy: by, CreatedAt: now.Truncate(time.Microsecond),
	}
	if v.OK() {
		d.Status, d.Content, d.FactRefs = StatusDraft, &v.Content, v.FactRefs
	} else {
		d.Status, d.Issues = StatusRejected, v.Issues
	}
	stored, err := s.store.Insert(ctx, d)
	if err != nil {
		return Draft{}, err
	}
	codes := make([]string, len(d.Issues))
	for i, is := range d.Issues {
		codes[i] = is.Code + "@" + is.Path
	}
	s.s.Logger.InfoContext(ctx, "summary drafted", slog.String("org_id", orgID.String()), slog.String("case_id", caseID.String()),
		slog.String("draft_id", d.ID.String()), slog.String("status", d.Status), slog.String("model", d.Model),
		slog.Int64("latency_ms", latency), slog.Any("issues", codes))
	return stored, nil
}

// List returns a case's drafts, newest first.
func (s *DraftService) List(ctx context.Context, orgID, caseID uuid.UUID) ([]Draft, error) {
	if _, err := s.cases.Get(ctx, orgID, caseID); err != nil {
		return nil, err
	}
	return s.store.List(ctx, orgID, caseID)
}

// Decide records a reviewer's decision on a draft waiting for review.
func (s *DraftService) Decide(ctx context.Context, orgID, caseID, id, by uuid.UUID, dec Decision) (Draft, error) {
	status := StatusAccepted
	switch dec {
	case DecisionAccept:
	case DecisionDismiss:
		status = StatusDismissed
	default:
		return Draft{}, fmt.Errorf("ai: unknown decision %q", dec)
	}
	return s.store.Decide(ctx, orgID, caseID, id, status, by, s.s.Now().UTC().Truncate(time.Microsecond))
}
