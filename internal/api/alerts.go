package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/alerts"
	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
)

// AlertJSON is an alert in lists and details.
type AlertJSON struct {
	ID                uuid.UUID       `json:"id"`
	ShipmentID        uuid.UUID       `json:"shipmentId"`
	ShipmentReference string          `json:"shipmentReference"`
	AssignmentID      uuid.UUID       `json:"assignmentId"`
	DeviceID          uuid.UUID       `json:"deviceId"`
	DeviceSerial      string          `json:"deviceSerial"`
	RuleID            string          `json:"ruleId"`
	Rule              string          `json:"rule"`
	RuleText          string          `json:"ruleText"`
	Direction         string          `json:"direction,omitempty"`
	EpisodeKey        string          `json:"episodeKey"`
	EpisodeStart      time.Time       `json:"episodeStart"`
	EpisodeEnd        time.Time       `json:"episodeEnd"`
	LimitMs           *int64          `json:"limitMs"`
	ObservedMs        *int64          `json:"observedMs"`
	MKTCMilli         *int32          `json:"mktCMilli"`
	EngineVersion     string          `json:"engineVersion"`
	Status            string          `json:"status"`
	Version           int32           `json:"version"`
	EscalationLevel   int16           `json:"escalationLevel"`
	EscalatedAt       *time.Time      `json:"escalatedAt"`
	AcknowledgedBy    *uuid.UUID      `json:"acknowledgedBy"`
	AcknowledgedAt    *time.Time      `json:"acknowledgedAt"`
	AckNote           string          `json:"ackNote,omitempty"`
	ResolvedBy        *uuid.UUID      `json:"resolvedBy"`
	ResolvedAt        *time.Time      `json:"resolvedAt"`
	ResolutionNote    string          `json:"resolutionNote,omitempty"`
	AllowedActions    []alerts.Action `json:"allowedActions"`
	OpenedAt          time.Time       `json:"openedAt"`
	UpdatedAt         time.Time       `json:"updatedAt"`
}

// AlertEventJSON is one history entry.
type AlertEventJSON struct {
	Type    string     `json:"type"`
	Version int32      `json:"version"`
	Level   int16      `json:"level,omitempty"`
	Actor   *uuid.UUID `json:"actor"`
	Note    string     `json:"note,omitempty"`
	At      time.Time  `json:"at"`
}

// AlertDetailJSON is the body of GET /alerts/{id}.
type AlertDetailJSON struct {
	AlertJSON
	Events []AlertEventJSON `json:"events"`
}

type alertActionRequest struct {
	Version int32  `json:"version"`
	Note    string `json:"note"`
}

type alertHandlers struct {
	svc    *alerts.Service
	logger *slog.Logger
}

func alertJSON(a alerts.Alert) AlertJSON {
	return AlertJSON{
		ID: a.ID, ShipmentID: a.ShipmentID, ShipmentReference: a.ShipmentReference, AssignmentID: a.AssignmentID,
		DeviceID: a.DeviceID, DeviceSerial: a.DeviceSerial, RuleID: a.RuleID, Rule: a.Rule, RuleText: alerts.RuleText(a),
		Direction: a.Direction, EpisodeKey: a.EpisodeKey, EpisodeStart: a.EpisodeStart, EpisodeEnd: a.EpisodeEnd,
		LimitMs: a.LimitMs, ObservedMs: a.ObservedMs, MKTCMilli: a.MKTCMilli, EngineVersion: a.EngineVersion,
		Status: string(a.Status), Version: a.Version, EscalationLevel: a.EscalationLevel, EscalatedAt: a.EscalatedAt,
		AcknowledgedBy: a.AcknowledgedBy, AcknowledgedAt: a.AcknowledgedAt, AckNote: a.AckNote,
		ResolvedBy: a.ResolvedBy, ResolvedAt: a.ResolvedAt, ResolutionNote: a.ResolutionNote,
		AllowedActions: alerts.AllowedActions(a.Status), OpenedAt: a.OpenedAt, UpdatedAt: a.UpdatedAt,
	}
}

func alertDetailJSON(d alerts.Detail) AlertDetailJSON {
	out := AlertDetailJSON{AlertJSON: alertJSON(d.Alert), Events: make([]AlertEventJSON, len(d.Events))}
	for i, e := range d.Events {
		out.Events[i] = AlertEventJSON{Type: string(e.Type), Version: e.Version, Level: e.Level, Actor: e.Actor, Note: e.Note, At: e.At}
	}
	return out
}

func (h *alertHandlers) list(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	q := r.URL.Query()
	f := alerts.ListFilter{OrgID: mem.OrgID, Status: alerts.Status(q.Get("status"))}
	fields := map[string]string{}
	limit := alerts.DefaultPageSize
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > alerts.MaxPageSize {
			fields["limit"] = "must be between 1 and 200"
		}
		limit = n
	}
	if v := q.Get("shipmentId"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			fields["shipmentId"] = "must be a shipment ID"
		}
		f.ShipmentID = &id
	}
	if v := q.Get("cursor"); v != "" {
		c, err := alerts.DecodeCursor(v)
		if err != nil {
			fields["cursor"] = "invalid cursor"
		}
		f.After = &c
	}
	if f.Status != "" && !f.Status.Valid() {
		fields["status"] = "must be open, acknowledged or resolved"
	}
	if len(fields) > 0 {
		httpx.WriteValidation(w, r, fields)
		return
	}
	// One more row tells whether another page exists.
	f.Limit = limit + 1
	list, err := h.svc.List(r.Context(), f)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var next *string
	if len(list) > limit {
		list = list[:limit]
		last := list[len(list)-1]
		c := alerts.Cursor{OpenedAt: last.OpenedAt, ID: last.ID}.Encode()
		next = &c
	}
	out := make([]AlertJSON, len(list))
	for i, a := range list {
		out[i] = alertJSON(a)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"alerts": out, "nextCursor": next})
}

func (h *alertHandlers) get(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	id, ok := pathID(w, r, "alert")
	if !ok {
		return
	}
	d, err := h.svc.Get(r.Context(), mem.OrgID, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, alertDetailJSON(d))
}

// action returns the handler of acknowledge or resolve.
func (h *alertHandlers) action(a alerts.Action) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mem, _ := auth.MembershipFrom(r.Context())
		p, _ := auth.PrincipalFrom(r.Context())
		id, ok := pathID(w, r, "alert")
		if !ok {
			return
		}
		var req alertActionRequest
		if !httpx.DecodeJSON(w, r, &req) {
			return
		}
		d, err := h.svc.Apply(r.Context(), mem.OrgID, id, p.UserID, a, alerts.Input(req))
		if errors.Is(err, alerts.ErrStaleVersion) || errors.Is(err, alerts.ErrInvalidTransition) {
			h.conflict(w, r, mem.OrgID, id, err)
			return
		}
		if err != nil {
			h.fail(w, r, err)
			return
		}
		h.logger.InfoContext(r.Context(), "alert "+string(a),
			slog.String("org_id", mem.OrgID.String()), slog.String("alert_id", id.String()),
			slog.String("status", string(d.Status)), slog.String("by", p.UserID.String()))
		httpx.WriteJSON(w, http.StatusOK, alertDetailJSON(d))
	}
}

// conflict answers 409 with the current alert, so a stale tab can show
// who acknowledged or resolved it.
func (h *alertHandlers) conflict(w http.ResponseWriter, r *http.Request, orgID, id uuid.UUID, cause error) {
	cur, err := h.svc.Get(r.Context(), orgID, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	code, msg := "invalid_transition", "this action is not allowed in the alert's current status"
	if errors.Is(cause, alerts.ErrStaleVersion) {
		code, msg = "stale_version", "the alert changed since you loaded it"
	}
	httpx.WriteJSON(w, http.StatusConflict, map[string]any{
		"code": code, "message": msg, "requestId": httpx.RequestIDFrom(r.Context()), "current": alertDetailJSON(cur),
	})
}

func (h *alertHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var verr *alerts.ValidationError
	switch {
	case errors.As(err, &verr):
		httpx.WriteValidation(w, r, verr.Fields)
	case errors.Is(err, alerts.ErrNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "not_found", "alert not found")
	default:
		h.logger.ErrorContext(r.Context(), "alert request", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "alert request failed")
	}
}
