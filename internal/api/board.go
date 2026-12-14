package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/board"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
)

// BoardSource reads the dispatcher board rows (store.BoardStore).
type BoardSource interface {
	Rows(ctx context.Context, orgID uuid.UUID, now time.Time) ([]board.Row, bool, error)
}

// BoardEntryJSON is one card of GET /board.
type BoardEntryJSON struct {
	ShipmentID         uuid.UUID      `json:"shipmentId"`
	Reference          string         `json:"reference"`
	Status             string         `json:"status"`
	ProfileCode        string         `json:"profileCode"`
	ProfileName        string         `json:"profileName"`
	PlannedStart       time.Time      `json:"plannedStart"`
	PlannedEnd         time.Time      `json:"plannedEnd"`
	ActualStart        *time.Time     `json:"actualStart"`
	OpenAlerts         int            `json:"openAlerts"`
	AcknowledgedAlerts int            `json:"acknowledgedAlerts"`
	MaxEscalation      int16          `json:"maxEscalation"`
	OldestOpenAlertAt  *time.Time     `json:"oldestOpenAlertAt"`
	ActiveSensors      int            `json:"activeSensors"`
	LastReadingAt      *time.Time     `json:"lastReadingAt"`
	LastTempCMilli     *int32         `json:"lastTempCMilli"`
	DataAgeSeconds     *int64         `json:"dataAgeSeconds"`
	Freshness          string         `json:"freshness"`
	Tier               int            `json:"tier"`
	Reasons            []board.Reason `json:"reasons"`
	Cases              int            `json:"cases"`
}

// BoardJSON is the body of GET /board.
type BoardJSON struct {
	GeneratedAt time.Time        `json:"generatedAt"`
	Policy      BoardPolicyJSON  `json:"policy"`
	Truncated   bool             `json:"truncated"`
	Entries     []BoardEntryJSON `json:"entries"`
}

// BoardPolicyJSON tells clients the freshness thresholds in use.
type BoardPolicyJSON struct {
	FreshWithinSeconds int64 `json:"freshWithinSeconds"`
	StaleAfterSeconds  int64 `json:"staleAfterSeconds"`
}

type boardHandlers struct {
	src    BoardSource
	policy board.Policy
	now    func() time.Time
	logger *slog.Logger
}

func (h *boardHandlers) get(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	now := h.now().UTC().Truncate(time.Second)
	rows, truncated, err := h.src.Rows(r.Context(), mem.OrgID, now)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "board request", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "board request failed")
		return
	}
	ranked := h.policy.Rank(rows, now)
	out := BoardJSON{
		GeneratedAt: now, Truncated: truncated, Entries: make([]BoardEntryJSON, len(ranked)),
		Policy: BoardPolicyJSON{
			FreshWithinSeconds: int64(h.policy.FreshWithin / time.Second), StaleAfterSeconds: int64(h.policy.StaleAfter / time.Second),
		},
	}
	for i, e := range ranked {
		var age *int64
		if e.DataAge != nil {
			s := int64(*e.DataAge / time.Second)
			age = &s
		}
		out.Entries[i] = BoardEntryJSON{
			ShipmentID: e.ShipmentID, Reference: e.Reference, Status: e.Status, ProfileCode: e.ProfileCode, ProfileName: e.ProfileName,
			PlannedStart: e.PlannedStart, PlannedEnd: e.PlannedEnd, ActualStart: e.ActualStart,
			OpenAlerts: e.OpenAlerts, AcknowledgedAlerts: e.AcknowledgedAlerts, MaxEscalation: e.MaxEscalation,
			OldestOpenAlertAt: e.OldestOpenAlertAt, ActiveSensors: e.ActiveSensors, LastReadingAt: e.LastReadingAt,
			LastTempCMilli: e.LastTempCMilli, DataAgeSeconds: age, Freshness: string(e.Freshness), Tier: int(e.Tier),
			Reasons: e.Reasons, Cases: e.Cases,
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
