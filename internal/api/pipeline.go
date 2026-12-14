package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/jobs"
	"github.com/montessantiago6810-design/coldtrace/internal/pipeline"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
)

// PipelineSource reads pipeline health (store.PipelineStore) and requeues
// dead jobs (store.JobStore).
type PipelineSource interface {
	Health(ctx context.Context, orgID uuid.UUID, now time.Time, p pipeline.Policy) (pipeline.Health, error)
	Requeue(ctx context.Context, orgID uuid.UUID, id int64, extra int, now time.Time) error
}

// RequeueAttempts is how many more attempts a retried dead job gets.
const RequeueAttempts = 3

// PipelineJSON is the body of GET /pipeline.
type PipelineJSON struct {
	GeneratedAt time.Time          `json:"generatedAt"`
	Status      pipeline.Status    `json:"status"`
	Checks      []pipeline.Check   `json:"checks"`
	Policy      PipelinePolicyJSON `json:"policy"`
	Ingest      PipelineIngestJSON `json:"ingest"`
	Evaluator   PipelineEvalJSON   `json:"evaluator"`
	Jobs        PipelineJobsJSON   `json:"jobs"`
	Outbox      PipelineOutboxJSON `json:"outbox"`
	Devices     PipelineDevsJSON   `json:"devices"`
}

// PipelinePolicyJSON tells clients the thresholds in use (seconds).
type PipelinePolicyJSON struct {
	LiveWindowSeconds        int64 `json:"liveWindowSeconds"`
	StaleAfterSeconds        int64 `json:"staleAfterSeconds"`
	IngestLagWarnSeconds     int64 `json:"ingestLagWarnSeconds"`
	IngestLagCriticalSeconds int64 `json:"ingestLagCriticalSeconds"`
}

// PipelineIngestJSON describes ingestion.
type PipelineIngestJSON struct {
	LastReceivedAt *time.Time         `json:"lastReceivedAt"`
	LiveReadings   int64              `json:"liveReadings"`
	LagP50Ms       *int64             `json:"lagP50Ms"`
	LagP95Ms       *int64             `json:"lagP95Ms"`
	Last24h        PipelineCountsJSON `json:"last24h"`
	Hours          []PipelineHourJSON `json:"hours"`
}

// PipelineCountsJSON splits received readings by outcome.
type PipelineCountsJSON struct {
	Received   int64 `json:"received"`
	Inserted   int64 `json:"inserted"`
	Duplicates int64 `json:"duplicates"`
	Dropped    int64 `json:"dropped"`
}

// PipelineHourJSON is one hour of ingest counters.
type PipelineHourJSON struct {
	Hour time.Time `json:"hour"`
	PipelineCountsJSON
}

// PipelineEvalJSON describes the evaluator.
type PipelineEvalJSON struct {
	LiveAssignments        int        `json:"liveAssignments"`
	NeverChecked           int        `json:"neverChecked"`
	OldestCheckAt          *time.Time `json:"oldestCheckAt"`
	MaxWatermarkLagSeconds *int64     `json:"maxWatermarkLagSeconds"`
}

// PipelineJobsJSON describes the organization's jobs.
type PipelineJobsJSON struct {
	Queued      int                   `json:"queued"`
	Retrying    int                   `json:"retrying"`
	Running     int                   `json:"running"`
	Dead        int                   `json:"dead"`
	OldestDueAt *time.Time            `json:"oldestDueAt"`
	RecentDead  []PipelineDeadJobJSON `json:"recentDead"`
}

// PipelineDeadJobJSON is one dead-lettered job.
type PipelineDeadJobJSON struct {
	ID         int64     `json:"id"`
	Kind       string    `json:"kind"`
	Event      string    `json:"event,omitempty"`
	Attempts   int       `json:"attempts"`
	LastError  string    `json:"lastError"`
	CreatedAt  time.Time `json:"createdAt"`
	FinishedAt time.Time `json:"finishedAt"`
}

// PipelineOutboxJSON describes events not yet queued.
type PipelineOutboxJSON struct {
	Pending  int        `json:"pending"`
	OldestAt *time.Time `json:"oldestAt"`
}

// PipelineDevsJSON lists quiet sensors on moving shipments.
type PipelineDevsJSON struct {
	Watched    int                    `json:"watched"`
	StaleCount int                    `json:"staleCount"`
	Stale      []PipelineStaleDevJSON `json:"stale"`
}

// PipelineStaleDevJSON is one stale sensor.
type PipelineStaleDevJSON struct {
	DeviceID          uuid.UUID  `json:"deviceId"`
	Serial            string     `json:"serial"`
	ShipmentID        uuid.UUID  `json:"shipmentId"`
	ShipmentReference string     `json:"shipmentReference"`
	LastReadingAt     *time.Time `json:"lastReadingAt"`
}

type pipelineHandlers struct {
	src    PipelineSource
	policy pipeline.Policy
	now    func() time.Time
	logger *slog.Logger
}

func millis(d *time.Duration) *int64 {
	if d == nil {
		return nil
	}
	v := d.Milliseconds()
	return &v
}

func (h *pipelineHandlers) get(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	now := h.now().UTC().Truncate(time.Second)
	hl, err := h.src.Health(r.Context(), mem.OrgID, now, h.policy)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "pipeline health", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "pipeline health request failed")
		return
	}
	status, checks := h.policy.Assess(hl)
	t := hl.Ingest.Totals()
	out := PipelineJSON{
		GeneratedAt: now, Status: status, Checks: checks,
		Policy: PipelinePolicyJSON{
			LiveWindowSeconds: int64(h.policy.LiveWindow / time.Second), StaleAfterSeconds: int64(h.policy.StaleAfter / time.Second),
			IngestLagWarnSeconds: int64(h.policy.IngestLagWarn / time.Second), IngestLagCriticalSeconds: int64(h.policy.IngestLagCritical / time.Second),
		},
		Ingest: PipelineIngestJSON{
			LastReceivedAt: hl.Ingest.LastReceivedAt, LiveReadings: hl.Ingest.LiveReadings,
			LagP50Ms: millis(hl.Ingest.LagP50), LagP95Ms: millis(hl.Ingest.LagP95),
			Last24h: PipelineCountsJSON{Received: t.Received, Inserted: t.Inserted, Duplicates: t.Duplicates, Dropped: t.Dropped},
			Hours:   make([]PipelineHourJSON, len(hl.Ingest.Hours)),
		},
		Evaluator: PipelineEvalJSON{
			LiveAssignments: hl.Evaluator.Live, NeverChecked: hl.Evaluator.NeverChecked, OldestCheckAt: hl.Evaluator.OldestCheckAt,
		},
		Jobs: PipelineJobsJSON{
			Queued: hl.Jobs.Queued, Retrying: hl.Jobs.Retrying, Running: hl.Jobs.Running, Dead: hl.Jobs.Dead,
			OldestDueAt: hl.Jobs.OldestDueAt, RecentDead: make([]PipelineDeadJobJSON, len(hl.Jobs.RecentDead)),
		},
		Outbox:  PipelineOutboxJSON{Pending: hl.Outbox.Pending, OldestAt: hl.Outbox.OldestAt},
		Devices: PipelineDevsJSON{Watched: hl.Devices.Watched, StaleCount: hl.Devices.StaleCount, Stale: make([]PipelineStaleDevJSON, len(hl.Devices.Stale))},
	}
	if l := hl.Evaluator.MaxWatermarkLag; l != nil {
		s := int64(*l / time.Second)
		out.Evaluator.MaxWatermarkLagSeconds = &s
	}
	for i, c := range hl.Ingest.Hours {
		out.Ingest.Hours[i] = PipelineHourJSON{Hour: c.Hour, PipelineCountsJSON: PipelineCountsJSON{
			Received: c.Received, Inserted: c.Inserted, Duplicates: c.Duplicates, Dropped: c.Dropped}}
	}
	for i, d := range hl.Jobs.RecentDead {
		out.Jobs.RecentDead[i] = PipelineDeadJobJSON{ID: d.ID, Kind: d.Kind, Event: d.Event, Attempts: d.Attempts,
			LastError: d.LastError, CreatedAt: d.CreatedAt, FinishedAt: d.FinishedAt}
	}
	for i, d := range hl.Devices.Stale {
		out.Devices.Stale[i] = PipelineStaleDevJSON{DeviceID: d.DeviceID, Serial: d.Serial, ShipmentID: d.ShipmentID,
			ShipmentReference: d.ShipmentReference, LastReadingAt: d.LastReadingAt}
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, out)
}

// RequeueJSON is the answer of POST /pipeline/jobs/{id}/retry.
type RequeueJSON struct {
	ID     int64       `json:"id"`
	Status jobs.Status `json:"status"`
}

func (h *pipelineHandlers) retry(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.WriteError(w, r, http.StatusNotFound, "not_found", "job not found")
		return
	}
	err = h.src.Requeue(r.Context(), mem.OrgID, id, RequeueAttempts, h.now().UTC())
	switch {
	case errors.Is(err, jobs.ErrNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "not_found", "job not found")
	case errors.Is(err, jobs.ErrNotDead):
		httpx.WriteError(w, r, http.StatusConflict, "job_not_dead", "only a dead job can be retried")
	case errors.Is(err, jobs.ErrNoAttemptsLeft):
		httpx.WriteError(w, r, http.StatusConflict, "no_attempts_left", "the job used every attempt it may have")
	case err != nil:
		h.logger.ErrorContext(r.Context(), "requeue job", slog.Int64("job_id", id), slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "retry failed")
	default:
		pr, _ := auth.PrincipalFrom(r.Context())
		h.logger.InfoContext(r.Context(), "dead job requeued", slog.Int64("job_id", id),
			slog.String("org_id", mem.OrgID.String()), slog.String("user_id", pr.UserID.String()))
		httpx.WriteJSON(w, http.StatusOK, RequeueJSON{ID: id, Status: jobs.StatusQueued})
	}
}
