package api

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/montessantiago6810-design/coldtrace/internal/ai"
	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
)

// FilterSuggestionJSON is the body of POST /shipments/filter-suggestions:
// a checked query, its chips and the query string that runs it with
// GET /shipments. AIGenerated is always true so clients can label it.
type FilterSuggestionJSON struct {
	AIGenerated   bool            `json:"aiGenerated"`
	Filter        shipments.Query `json:"filter"`
	Chips         []ai.Chip       `json:"chips"`
	Unparsed      []string        `json:"unparsed"`
	QueryString   string          `json:"queryString"`
	Today         string          `json:"today"`
	Provider      string          `json:"provider"`
	Model         string          `json:"model"`
	PromptVersion string          `json:"promptVersion"`
	PromptSHA256  string          `json:"promptSha256"`
	LatencyMs     int64           `json:"latencyMs"`
}

type filterHandlers struct {
	svc    *ai.FilterService
	logger *slog.Logger
}

type filterRequest struct {
	Text string `json:"text"`
}

// suggest turns the dispatcher's text into filter chips. Nothing is stored
// and no shipment is read: the dashboard shows the chips for editing and
// the dispatcher runs the list query.
func (h *filterHandlers) suggest(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	var req filterRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	s, err := h.svc.Suggest(r.Context(), mem.OrgID, req.Text)
	var rejected *ai.RejectedFilterError
	switch {
	case err == nil:
		httpx.WriteJSON(w, http.StatusOK, FilterSuggestionJSON{
			AIGenerated: true, Filter: s.Query, Chips: s.Chips, Unparsed: s.Unparsed, QueryString: s.Query.Values().Encode(),
			Today: s.Today, Provider: s.Provider, Model: s.Model, PromptVersion: s.PromptVersion, PromptSHA256: s.PromptSHA256,
			LatencyMs: s.LatencyMs,
		})
	case errors.Is(err, ai.ErrFilterText):
		httpx.WriteValidation(w, r, map[string]string{"text": "must be 1 to 300 characters without control characters"})
	case errors.As(err, &rejected):
		httpx.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"code": "filter_rejected", "message": "the model's answer broke the filter rules; set the filters by hand",
			"requestId": httpx.RequestIDFrom(r.Context()), "issues": rejected.Issues,
		})
	case errors.Is(err, ai.ErrDisabled):
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "ai_disabled", "natural-language filters are turned off; set the filters by hand")
	case errors.Is(err, ai.ErrRateLimited):
		httpx.WriteError(w, r, http.StatusTooManyRequests, "rate_limited", "too many filter requests; try again in a minute")
	case errors.Is(err, ai.ErrUnavailable):
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "model_unavailable", "the filter model did not answer; set the filters by hand")
	default:
		h.logger.ErrorContext(r.Context(), "filter suggestion", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "filter request failed")
	}
}
