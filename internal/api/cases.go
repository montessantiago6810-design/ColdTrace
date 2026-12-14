package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/cases"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
)

// CaseJSON is a case in lists and details.
type CaseJSON struct {
	ID                uuid.UUID  `json:"id"`
	Reference         string     `json:"reference"`
	ShipmentID        uuid.UUID  `json:"shipmentId"`
	ShipmentReference string     `json:"shipmentReference"`
	AlertID           *uuid.UUID `json:"alertId"`
	Title             string     `json:"title"`
	Note              string     `json:"note,omitempty"`
	SnapshotFormat    string     `json:"snapshotFormat"`
	SnapshotSHA256    string     `json:"snapshotSha256"`
	SnapshotBytes     int        `json:"snapshotBytes"`
	Readings          int32      `json:"readings"`
	CreatedBy         uuid.UUID  `json:"createdBy"`
	CreatedByName     string     `json:"createdByName"`
	CreatedAt         time.Time  `json:"createdAt"`
}

// CaseDetailJSON is the body of GET /cases/{id} and POST /cases. Snapshot
// is the stored bytes verbatim (written with httpx.WriteJSONVerbatim),
// present only when they match the stored hash; Verified says which.
type CaseDetailJSON struct {
	CaseJSON
	Verified bool            `json:"verified"`
	Snapshot json.RawMessage `json:"snapshot"`
}

type caseRequest struct {
	ShipmentID string  `json:"shipmentId"`
	AlertID    *string `json:"alertId"`
	Title      string  `json:"title"`
	Note       string  `json:"note"`
}

type caseHandlers struct {
	svc    *cases.Service
	logger *slog.Logger
}

func caseJSON(c cases.Case) CaseJSON {
	return CaseJSON{
		ID: c.ID, Reference: c.Reference(), ShipmentID: c.ShipmentID, ShipmentReference: c.ShipmentReference, AlertID: c.AlertID,
		Title: c.Title, Note: c.Note, SnapshotFormat: c.SnapshotFormat, SnapshotSHA256: c.SnapshotSHA256,
		SnapshotBytes: c.SnapshotBytes, Readings: c.Readings, CreatedBy: c.CreatedBy, CreatedByName: c.CreatedByName,
		CreatedAt: c.CreatedAt,
	}
}

func caseDetailJSON(d cases.Detail) CaseDetailJSON {
	out := CaseDetailJSON{CaseJSON: caseJSON(d.Case), Verified: d.Verified, Snapshot: json.RawMessage("null")}
	if d.Verified {
		out.Snapshot = json.RawMessage(d.Snapshot)
	}
	return out
}

func (h *caseHandlers) list(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	q := r.URL.Query()
	f := cases.ListFilter{OrgID: mem.OrgID, Limit: cases.DefaultPageSize}
	fields := map[string]string{}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > cases.MaxPageSize {
			fields["limit"] = "must be between 1 and 200"
		}
		f.Limit = n
	}
	if v := q.Get("shipmentId"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			fields["shipmentId"] = "must be a shipment ID"
		}
		f.ShipmentID = &id
	}
	if len(fields) > 0 {
		httpx.WriteValidation(w, r, fields)
		return
	}
	list, err := h.svc.List(r.Context(), f)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := make([]CaseJSON, len(list))
	for i, c := range list {
		out[i] = caseJSON(c)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"cases": out})
}

func (h *caseHandlers) create(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	p, _ := auth.PrincipalFrom(r.Context())
	var req caseRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	in := cases.NewCase{Title: req.Title, Note: req.Note}
	fields := map[string]string{}
	if id, err := uuid.Parse(req.ShipmentID); err != nil {
		fields["shipmentId"] = "must be a shipment ID"
	} else {
		in.ShipmentID = id
	}
	if req.AlertID != nil {
		id, err := uuid.Parse(*req.AlertID)
		if err != nil {
			fields["alertId"] = "must be an alert ID"
		}
		in.AlertID = &id
	}
	if len(fields) > 0 {
		httpx.WriteValidation(w, r, fields)
		return
	}
	d, err := h.svc.Create(r.Context(), mem.OrgID, p.UserID, in)
	var exists *cases.ExistsError
	switch {
	case errors.As(err, &exists):
		httpx.WriteJSON(w, http.StatusConflict, map[string]any{
			"code": "case_exists", "message": "this alert already has a case",
			"requestId": httpx.RequestIDFrom(r.Context()), "caseId": exists.CaseID,
		})
		return
	case err != nil:
		h.fail(w, r, err)
		return
	}
	h.logger.InfoContext(r.Context(), "case opened",
		slog.String("org_id", mem.OrgID.String()), slog.String("case_id", d.ID.String()),
		slog.String("shipment_id", d.ShipmentID.String()), slog.String("snapshot_sha256", d.SnapshotSHA256),
		slog.Int("readings", int(d.Readings)), slog.String("by", p.UserID.String()))
	httpx.WriteJSONVerbatim(w, http.StatusCreated, caseDetailJSON(d))
}

func (h *caseHandlers) get(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	id, ok := pathID(w, r, "case")
	if !ok {
		return
	}
	d, err := h.svc.Get(r.Context(), mem.OrgID, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !d.Verified {
		h.logger.ErrorContext(r.Context(), "case snapshot does not match its hash",
			slog.String("org_id", mem.OrgID.String()), slog.String("case_id", id.String()))
	}
	httpx.WriteJSONVerbatim(w, http.StatusOK, caseDetailJSON(d))
}

// snapshot returns the stored bytes exactly, so anyone can check them with
// sha256sum against the hash in the header and in the case record. A
// snapshot that fails verification is still served (it is evidence too),
// flagged by X-Snapshot-Verified: false.
func (h *caseHandlers) snapshot(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	id, ok := pathID(w, r, "case")
	if !ok {
		return
	}
	d, err := h.svc.Get(r.Context(), mem.OrgID, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "application/json")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Disposition", `attachment; filename="`+d.Reference()+`-snapshot.json"`)
	hdr.Set("X-Snapshot-SHA256", d.SnapshotSHA256)
	hdr.Set("X-Snapshot-Format", d.SnapshotFormat)
	hdr.Set("X-Snapshot-Verified", strconv.FormatBool(d.Verified))
	hdr.Set("Content-Length", strconv.Itoa(len(d.Snapshot)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(d.Snapshot)
}

func (h *caseHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var verr *cases.ValidationError
	switch {
	case errors.As(err, &verr):
		httpx.WriteValidation(w, r, verr.Fields)
	case errors.Is(err, cases.ErrShipmentNotFound):
		httpx.WriteValidation(w, r, map[string]string{"shipmentId": "shipment not found"})
	case errors.Is(err, cases.ErrAlertNotFound):
		httpx.WriteValidation(w, r, map[string]string{"alertId": "alert not found for this shipment"})
	case errors.Is(err, cases.ErrTooManyReadings):
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "snapshot_too_large",
			"the shipment has too many readings for one case snapshot")
	case errors.Is(err, cases.ErrNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "not_found", "case not found")
	default:
		h.logger.ErrorContext(r.Context(), "case request", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "case request failed")
	}
}
