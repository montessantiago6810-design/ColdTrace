package api

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/ai"
	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/cases"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
)

// FactsJSON is the body of GET /cases/{id}/facts: the envelope a
// summarizer gets and its SHA-256.
type FactsJSON struct {
	SHA256   string      `json:"sha256"`
	Envelope ai.Envelope `json:"envelope"`
}

// DraftJSON is an AI draft in lists and details. AIGenerated is always
// true so every client can label it.
type DraftJSON struct {
	ID             uuid.UUID   `json:"id"`
	CaseID         uuid.UUID   `json:"caseId"`
	Kind           string      `json:"kind"`
	Status         string      `json:"status"`
	AIGenerated    bool        `json:"aiGenerated"`
	EnvelopeSHA256 string      `json:"envelopeSha256"`
	Provider       string      `json:"provider"`
	Model          string      `json:"model"`
	PromptVersion  string      `json:"promptVersion"`
	PromptSHA256   string      `json:"promptSha256"`
	Content        *ai.Content `json:"content"`
	FactRefs       []string    `json:"factRefs"`
	Issues         []ai.Issue  `json:"issues"`
	Usage          struct {
		PromptTokens     int   `json:"promptTokens"`
		CompletionTokens int   `json:"completionTokens"`
		LatencyMs        int64 `json:"latencyMs"`
	} `json:"usage"`
	CreatedBy     uuid.UUID  `json:"createdBy"`
	CreatedByName string     `json:"createdByName"`
	CreatedAt     time.Time  `json:"createdAt"`
	DecidedBy     *uuid.UUID `json:"decidedBy"`
	DecidedByName string     `json:"decidedByName,omitempty"`
	DecidedAt     *time.Time `json:"decidedAt"`
}

func draftJSON(d ai.Draft) DraftJSON {
	out := DraftJSON{
		ID: d.ID, CaseID: d.CaseID, Kind: d.Kind, Status: d.Status, AIGenerated: true, EnvelopeSHA256: d.EnvelopeSHA256,
		Provider: d.Provider, Model: d.Model, PromptVersion: d.PromptVersion, PromptSHA256: d.PromptSHA256,
		Content: d.Content, FactRefs: d.FactRefs, Issues: d.Issues, CreatedBy: d.CreatedBy, CreatedByName: d.CreatedByName,
		CreatedAt: d.CreatedAt, DecidedBy: d.DecidedBy, DecidedByName: d.DecidedByName, DecidedAt: d.DecidedAt,
	}
	if out.FactRefs == nil {
		out.FactRefs = []string{}
	}
	if out.Issues == nil {
		out.Issues = []ai.Issue{}
	}
	out.Usage.PromptTokens, out.Usage.CompletionTokens, out.Usage.LatencyMs = d.PromptTokens, d.CompletionTokens, d.LatencyMs
	return out
}

type draftHandlers struct {
	svc    *ai.DraftService
	logger *slog.Logger
}

func (h *draftHandlers) facts(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	id, ok := pathID(w, r, "case")
	if !ok {
		return
	}
	env, err := h.svc.Facts(r.Context(), mem.OrgID, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	_, digest, err := env.Encode()
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, FactsJSON{SHA256: digest, Envelope: env})
}

func (h *draftHandlers) list(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	id, ok := pathID(w, r, "case")
	if !ok {
		return
	}
	list, err := h.svc.List(r.Context(), mem.OrgID, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := make([]DraftJSON, len(list))
	for i, d := range list {
		out[i] = draftJSON(d)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"drafts": out, "enabled": h.svc.Enabled()})
}

// create asks the model for a summary. The answer is checked before it is
// stored: 201 with status "draft", or 201 with status "rejected" and the
// issues (the reviewer then writes the summary by hand).
func (h *draftHandlers) create(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	p, _ := auth.PrincipalFrom(r.Context())
	id, ok := pathID(w, r, "case")
	if !ok {
		return
	}
	d, err := h.svc.Generate(r.Context(), mem.OrgID, id, p.UserID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, draftJSON(d))
}

func (h *draftHandlers) decide(dec ai.Decision) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mem, _ := auth.MembershipFrom(r.Context())
		p, _ := auth.PrincipalFrom(r.Context())
		caseID, ok := pathID(w, r, "case")
		if !ok {
			return
		}
		draftID, ok := pathUUID(w, r, "draft", "draft")
		if !ok {
			return
		}
		d, err := h.svc.Decide(r.Context(), mem.OrgID, caseID, draftID, p.UserID, dec)
		if errors.Is(err, ai.ErrNotReviewable) {
			httpx.WriteError(w, r, http.StatusConflict, "draft_not_reviewable", "this draft is not waiting for review")
			return
		}
		if err != nil {
			h.fail(w, r, err)
			return
		}
		h.logger.InfoContext(r.Context(), "summary draft decided", slog.String("org_id", mem.OrgID.String()),
			slog.String("case_id", caseID.String()), slog.String("draft_id", d.ID.String()), slog.String("status", d.Status),
			slog.String("by", p.UserID.String()))
		httpx.WriteJSON(w, http.StatusOK, draftJSON(d))
	}
}

func (h *draftHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, cases.ErrNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "not_found", "case not found")
	case errors.Is(err, ai.ErrDraftNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "not_found", "draft not found")
	case errors.Is(err, ai.ErrNotVerified):
		httpx.WriteError(w, r, http.StatusConflict, "snapshot_not_verified",
			"the case snapshot does not match its hash; no facts are built from it")
	case errors.Is(err, ai.ErrDisabled):
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "ai_disabled", "AI drafting is turned off; write the summary by hand")
	case errors.Is(err, ai.ErrUnavailable):
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "model_unavailable",
			"the summary model did not answer; try again later or write the summary by hand")
	case errors.Is(err, ai.ErrBudgetExhausted):
		httpx.WriteError(w, r, http.StatusTooManyRequests, "ai_budget_exhausted",
			"today's AI draft budget for this organization is used up")
	default:
		h.logger.ErrorContext(r.Context(), "draft request", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "draft request failed")
	}
}
