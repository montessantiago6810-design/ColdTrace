package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
)

// LimitsJSON are the limits of one profile version.
type LimitsJSON struct {
	MinCMilli               int32  `json:"minCMilli"`
	MaxCMilli               int32  `json:"maxCMilli"`
	MaxExcursionMin         int32  `json:"maxExcursionMin"`
	MaxCumulativeMin        int32  `json:"maxCumulativeMin"`
	MKTLimitCMilli          *int32 `json:"mktLimitCMilli"`
	ActivationEnergyJPerMol int32  `json:"activationEnergyJPerMol"`
}

// ProfileVersionJSON is one immutable profile version.
type ProfileVersionJSON struct {
	Version    int32      `json:"version"`
	Limits     LimitsJSON `json:"limits"`
	ChangeNote string     `json:"changeNote"`
	CreatedAt  time.Time  `json:"createdAt"`
}

// ProfileJSON is a profile with its latest limits.
type ProfileJSON struct {
	ID            uuid.UUID          `json:"id"`
	Code          string             `json:"code"`
	Name          string             `json:"name"`
	LatestVersion int32              `json:"latestVersion"`
	Latest        ProfileVersionJSON `json:"latest"`
	UpdatedAt     time.Time          `json:"updatedAt"`
}

// ProfileDetailJSON adds every version, newest first.
type ProfileDetailJSON struct {
	ProfileJSON
	Versions []ProfileVersionJSON `json:"versions"`
}

// ShipmentJSON is a shipment in lists and details.
type ShipmentJSON struct {
	ID             uuid.UUID          `json:"id"`
	Reference      string             `json:"reference"`
	Status         string             `json:"status"`
	ProfileID      uuid.UUID          `json:"profileId"`
	ProfileVersion int32              `json:"profileVersion"`
	PlannedStart   time.Time          `json:"plannedStart"`
	PlannedEnd     time.Time          `json:"plannedEnd"`
	ActualStart    *time.Time         `json:"actualStart"`
	ActualEnd      *time.Time         `json:"actualEnd"`
	ClosedAt       *time.Time         `json:"closedAt"`
	CanceledAt     *time.Time         `json:"canceledAt"`
	CancelReason   string             `json:"cancelReason,omitempty"`
	Version        int32              `json:"version"`
	AllowedActions []shipments.Action `json:"allowedActions"`
	CreatedAt      time.Time          `json:"createdAt"`
	UpdatedAt      time.Time          `json:"updatedAt"`
}

// ShipmentProfileJSON is the pinned profile version of a shipment.
type ShipmentProfileJSON struct {
	ID            uuid.UUID  `json:"id"`
	Code          string     `json:"code"`
	Name          string     `json:"name"`
	Version       int32      `json:"version"`
	LatestVersion int32      `json:"latestVersion"`
	Limits        LimitsJSON `json:"limits"`
}

// LegJSON is one planned leg.
type LegJSON struct {
	Seq              int16     `json:"seq"`
	Origin           string    `json:"origin"`
	Destination      string    `json:"destination"`
	Mode             string    `json:"mode"`
	PlannedDeparture time.Time `json:"plannedDeparture"`
	PlannedArrival   time.Time `json:"plannedArrival"`
}

// ShipmentEventJSON is one lifecycle log entry.
type ShipmentEventJSON struct {
	Version int32     `json:"version"`
	Action  string    `json:"action"`
	From    string    `json:"from,omitempty"`
	To      string    `json:"to"`
	Reason  string    `json:"reason,omitempty"`
	At      time.Time `json:"at"`
	Actor   uuid.UUID `json:"actor"`
}

// AssignmentJSON is one device assignment. To is null while open.
type AssignmentJSON struct {
	ID                uuid.UUID  `json:"id"`
	ShipmentID        uuid.UUID  `json:"shipmentId"`
	ShipmentReference string     `json:"shipmentReference"`
	DeviceID          uuid.UUID  `json:"deviceId"`
	DeviceSerial      string     `json:"deviceSerial"`
	DeviceName        string     `json:"deviceName"`
	From              time.Time  `json:"from"`
	To                *time.Time `json:"to"`
	Status            string     `json:"status"`
	CreatedAt         time.Time  `json:"createdAt"`
	EndedAt           *time.Time `json:"endedAt"`
}

// ShipmentDetailJSON is the body of GET /shipments/{id}.
type ShipmentDetailJSON struct {
	ShipmentJSON
	Profile     ShipmentProfileJSON `json:"profile"`
	Legs        []LegJSON           `json:"legs"`
	Events      []ShipmentEventJSON `json:"events"`
	Assignments []AssignmentJSON    `json:"assignments"`
	// CanAssign is true while devices may be assigned (planned, in transit).
	CanAssign bool `json:"canAssign"`
}

// ReadingPointJSON is one raw reading (n = 1) or one bucket.
type ReadingPointJSON struct {
	T        time.Time `json:"t"`
	MinMilli int32     `json:"minCMilli"`
	MaxMilli int32     `json:"maxCMilli"`
	AvgMilli int32     `json:"avgCMilli"`
	N        int32     `json:"n"`
	DoorOpen int32     `json:"doorOpen"`
}

// SeriesJSON is the readings of one device.
type SeriesJSON struct {
	DeviceID     uuid.UUID          `json:"deviceId"`
	DeviceSerial string             `json:"deviceSerial"`
	DeviceName   string             `json:"deviceName"`
	Points       []ReadingPointJSON `json:"points"`
}

// ShipmentReadingsJSON is the body of GET /shipments/{id}/readings.
type ShipmentReadingsJSON struct {
	ShipmentID     uuid.UUID    `json:"shipmentId"`
	ProfileVersion int32        `json:"profileVersion"`
	Limits         LimitsJSON   `json:"limits"`
	Resolution     string       `json:"resolution"`
	From           time.Time    `json:"from"`
	To             time.Time    `json:"to"`
	Truncated      bool         `json:"truncated"`
	Series         []SeriesJSON `json:"series"`
}

type assignRequest struct {
	DeviceID string `json:"deviceId"`
	From     string `json:"from"`
	To       string `json:"to"`
}

type limitsRequest struct {
	MinCMilli               *int32 `json:"minCMilli"`
	MaxCMilli               *int32 `json:"maxCMilli"`
	MaxExcursionMin         *int32 `json:"maxExcursionMin"`
	MaxCumulativeMin        *int32 `json:"maxCumulativeMin"`
	MKTLimitCMilli          *int32 `json:"mktLimitCMilli"`
	ActivationEnergyJPerMol *int32 `json:"activationEnergyJPerMol"`
}

type createProfileRequest struct {
	Code   string        `json:"code"`
	Name   string        `json:"name"`
	Limits limitsRequest `json:"limits"`
	Note   string        `json:"note"`
}

type addVersionRequest struct {
	BaseVersion int32         `json:"baseVersion"`
	Limits      limitsRequest `json:"limits"`
	Note        string        `json:"note"`
}

type legRequest struct {
	Origin           string `json:"origin"`
	Destination      string `json:"destination"`
	Mode             string `json:"mode"`
	PlannedDeparture string `json:"plannedDeparture"`
	PlannedArrival   string `json:"plannedArrival"`
}

type createShipmentRequest struct {
	Reference string       `json:"reference"`
	ProfileID string       `json:"profileId"`
	Legs      []legRequest `json:"legs"`
}

type transitionRequest struct {
	Version int32  `json:"version"`
	Reason  string `json:"reason"`
}

type shipmentHandlers struct {
	svc    *shipments.Service
	logger *slog.Logger
}

func limitsJSON(l shipments.Limits) LimitsJSON {
	return LimitsJSON{
		MinCMilli: l.MinCMilli, MaxCMilli: l.MaxCMilli, MaxExcursionMin: l.MaxExcursionMin,
		MaxCumulativeMin: l.MaxCumulativeMin, MKTLimitCMilli: l.MKTLimitCMilli, ActivationEnergyJPerMol: l.ActivationEnergyJPerMol,
	}
}

func (r limitsRequest) input() shipments.LimitsInput {
	return shipments.LimitsInput{
		MinCMilli: r.MinCMilli, MaxCMilli: r.MaxCMilli, MaxExcursionMin: r.MaxExcursionMin,
		MaxCumulativeMin: r.MaxCumulativeMin, MKTLimitCMilli: r.MKTLimitCMilli, ActivationEnergyJPerMol: r.ActivationEnergyJPerMol,
	}
}

func versionJSON(v shipments.ProfileVersion) ProfileVersionJSON {
	return ProfileVersionJSON{Version: v.Version, Limits: limitsJSON(v.Limits), ChangeNote: v.ChangeNote, CreatedAt: v.CreatedAt}
}

func profileJSON(p shipments.Profile) ProfileJSON {
	return ProfileJSON{
		ID: p.ID, Code: p.Code, Name: p.Name, LatestVersion: p.LatestVersion, Latest: versionJSON(p.Latest), UpdatedAt: p.UpdatedAt,
	}
}

func profileDetailJSON(d shipments.ProfileDetail) ProfileDetailJSON {
	out := ProfileDetailJSON{ProfileJSON: profileJSON(d.Profile), Versions: make([]ProfileVersionJSON, len(d.Versions))}
	for i, v := range d.Versions {
		out.Versions[i] = versionJSON(v)
	}
	return out
}

func shipmentJSON(s shipments.Shipment) ShipmentJSON {
	return ShipmentJSON{
		ID: s.ID, Reference: s.Reference, Status: string(s.Status), ProfileID: s.ProfileID, ProfileVersion: s.ProfileVersion,
		PlannedStart: s.PlannedStart, PlannedEnd: s.PlannedEnd, ActualStart: s.ActualStart, ActualEnd: s.ActualEnd,
		ClosedAt: s.ClosedAt, CanceledAt: s.CanceledAt, CancelReason: s.CancelReason, Version: s.Version,
		AllowedActions: shipments.AllowedActions(s.Status), CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
	}
}

func shipmentDetailJSON(d shipments.Detail) ShipmentDetailJSON {
	out := ShipmentDetailJSON{
		ShipmentJSON: shipmentJSON(d.Shipment),
		Profile: ShipmentProfileJSON{
			ID: d.Shipment.ProfileID, Code: d.Profile.Code, Name: d.Profile.Name, Version: d.Profile.Version.Version,
			LatestVersion: d.Profile.LatestVersion, Limits: limitsJSON(d.Profile.Version.Limits),
		},
		Legs:        make([]LegJSON, len(d.Legs)),
		Events:      make([]ShipmentEventJSON, len(d.Events)),
		Assignments: make([]AssignmentJSON, len(d.Assignments)),
		CanAssign:   d.Shipment.Status.AcceptsAssignments(),
	}
	for i, a := range d.Assignments {
		out.Assignments[i] = assignmentJSON(a)
	}
	for i, l := range d.Legs {
		out.Legs[i] = LegJSON{
			Seq: l.Seq, Origin: l.Origin, Destination: l.Destination, Mode: string(l.Mode),
			PlannedDeparture: l.PlannedDeparture, PlannedArrival: l.PlannedArrival,
		}
	}
	for i, e := range d.Events {
		out.Events[i] = ShipmentEventJSON{
			Version: e.Version, Action: string(e.Action), From: string(e.From), To: string(e.To), Reason: e.Reason, At: e.At, Actor: e.Actor,
		}
	}
	return out
}

func assignmentJSON(a shipments.Assignment) AssignmentJSON {
	return AssignmentJSON{
		ID: a.ID, ShipmentID: a.ShipmentID, ShipmentReference: a.ShipmentReference, DeviceID: a.DeviceID,
		DeviceSerial: a.DeviceSerial, DeviceName: a.DeviceName, From: a.From, To: a.To, Status: string(a.Status),
		CreatedAt: a.CreatedAt, EndedAt: a.EndedAt,
	}
}

func pathID(w http.ResponseWriter, r *http.Request, what string) (uuid.UUID, bool) {
	return pathUUID(w, r, "id", what)
}

func pathUUID(w http.ResponseWriter, r *http.Request, name, what string) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		// Same answer as an unknown row.
		httpx.WriteError(w, r, http.StatusNotFound, "not_found", what+" not found")
		return uuid.UUID{}, false
	}
	return id, true
}

func (h *shipmentHandlers) listProfiles(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	list, err := h.svc.ListProfiles(r.Context(), mem.OrgID)
	if err != nil {
		h.fail(w, r, "profile", err)
		return
	}
	out := make([]ProfileJSON, len(list))
	for i, p := range list {
		out[i] = profileJSON(p)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"profiles": out})
}

func (h *shipmentHandlers) getProfile(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	id, ok := pathID(w, r, "profile")
	if !ok {
		return
	}
	d, err := h.svc.GetProfile(r.Context(), mem.OrgID, id)
	if err != nil {
		h.fail(w, r, "profile", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, profileDetailJSON(d))
}

func (h *shipmentHandlers) createProfile(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	p, _ := auth.PrincipalFrom(r.Context())
	var req createProfileRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	d, err := h.svc.CreateProfile(r.Context(), mem.OrgID, p.UserID, shipments.NewProfile{
		Code: req.Code, Name: req.Name, Limits: req.Limits.input(), Note: req.Note,
	})
	if err != nil {
		h.fail(w, r, "profile", err)
		return
	}
	h.logger.InfoContext(r.Context(), "profile created",
		slog.String("org_id", mem.OrgID.String()), slog.String("profile_id", d.Profile.ID.String()), slog.String("by", p.UserID.String()))
	w.Header().Set("Location", r.URL.Path+"/"+d.Profile.ID.String())
	httpx.WriteJSON(w, http.StatusCreated, profileDetailJSON(d))
}

func (h *shipmentHandlers) addProfileVersion(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	p, _ := auth.PrincipalFrom(r.Context())
	id, ok := pathID(w, r, "profile")
	if !ok {
		return
	}
	var req addVersionRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	d, err := h.svc.AddProfileVersion(r.Context(), mem.OrgID, id, p.UserID, shipments.NewVersion{
		BaseVersion: req.BaseVersion, Limits: req.Limits.input(), Note: req.Note,
	})
	if errors.Is(err, shipments.ErrStaleVersion) {
		h.conflictWithProfile(w, r, mem.OrgID, id)
		return
	}
	if err != nil {
		h.fail(w, r, "profile", err)
		return
	}
	h.logger.InfoContext(r.Context(), "profile version added",
		slog.String("org_id", mem.OrgID.String()), slog.String("profile_id", id.String()),
		slog.Int("version", int(d.Profile.LatestVersion)), slog.String("by", p.UserID.String()))
	httpx.WriteJSON(w, http.StatusCreated, profileDetailJSON(d))
}

// conflictWithProfile answers 409 stale_version with the current profile,
// so the editor can show what changed.
func (h *shipmentHandlers) conflictWithProfile(w http.ResponseWriter, r *http.Request, orgID, id uuid.UUID) {
	cur, err := h.svc.GetProfile(r.Context(), orgID, id)
	if err != nil {
		h.fail(w, r, "profile", err)
		return
	}
	httpx.WriteJSON(w, http.StatusConflict, map[string]any{
		"code": "stale_version", "message": "the profile changed since you loaded it",
		"requestId": httpx.RequestIDFrom(r.Context()), "current": profileDetailJSON(cur),
	})
}

func (h *shipmentHandlers) listShipments(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	q := r.URL.Query()
	f := shipments.ListFilter{OrgID: mem.OrgID}
	query := shipments.QueryFromValues(q).Normalize()
	if bad := query.Validate(); bad != nil {
		httpx.WriteValidation(w, r, bad)
		return
	}
	query.Apply(&f)
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > shipments.MaxPageSize {
			httpx.WriteValidation(w, r, map[string]string{"limit": "must be between 1 and 200"})
			return
		}
		f.Limit = n
	}
	if v := q.Get("cursor"); v != "" {
		c, err := shipments.DecodeCursor(v)
		if err != nil {
			httpx.WriteValidation(w, r, map[string]string{"cursor": "invalid cursor"})
			return
		}
		f.After = &c
	}
	limit := f.Limit
	if limit == 0 {
		limit = shipments.DefaultPageSize
	}
	// Ask for one more row to know whether another page exists.
	f.Limit = limit + 1
	list, err := h.svc.ListShipments(r.Context(), f)
	if err != nil {
		h.fail(w, r, "shipment", err)
		return
	}
	var next *string
	if len(list) > limit {
		list = list[:limit]
		last := list[len(list)-1]
		c := shipments.Cursor{CreatedAt: last.CreatedAt, ID: last.ID}.Encode()
		next = &c
	}
	out := make([]ShipmentJSON, len(list))
	for i, s := range list {
		out[i] = shipmentJSON(s)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"shipments": out, "nextCursor": next})
}

func (h *shipmentHandlers) getShipment(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	id, ok := pathID(w, r, "shipment")
	if !ok {
		return
	}
	d, err := h.svc.GetShipment(r.Context(), mem.OrgID, id)
	if err != nil {
		h.fail(w, r, "shipment", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, shipmentDetailJSON(d))
}

func (h *shipmentHandlers) createShipment(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	p, _ := auth.PrincipalFrom(r.Context())
	var req createShipmentRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	in := shipments.NewShipment{Reference: req.Reference, ProfileID: req.ProfileID, Legs: make([]shipments.LegInput, len(req.Legs))}
	for i, l := range req.Legs {
		in.Legs[i] = shipments.LegInput(l)
	}
	d, err := h.svc.CreateShipment(r.Context(), mem.OrgID, p.UserID, in)
	if err != nil {
		h.fail(w, r, "shipment", err)
		return
	}
	h.logger.InfoContext(r.Context(), "shipment created",
		slog.String("org_id", mem.OrgID.String()), slog.String("shipment_id", d.Shipment.ID.String()), slog.String("by", p.UserID.String()))
	w.Header().Set("Location", r.URL.Path+"/"+d.Shipment.ID.String())
	httpx.WriteJSON(w, http.StatusCreated, shipmentDetailJSON(d))
}

// transition returns the handler of one lifecycle action.
func (h *shipmentHandlers) transition(a shipments.Action) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mem, _ := auth.MembershipFrom(r.Context())
		p, _ := auth.PrincipalFrom(r.Context())
		id, ok := pathID(w, r, "shipment")
		if !ok {
			return
		}
		var req transitionRequest
		if !httpx.DecodeJSON(w, r, &req) {
			return
		}
		d, err := h.svc.Transition(r.Context(), mem.OrgID, id, p.UserID, a, shipments.TransitionInput(req))
		if errors.Is(err, shipments.ErrStaleVersion) || errors.Is(err, shipments.ErrInvalidTransition) {
			h.conflictWithShipment(w, r, mem.OrgID, id, err)
			return
		}
		if err != nil {
			h.fail(w, r, "shipment", err)
			return
		}
		h.logger.InfoContext(r.Context(), "shipment "+string(a),
			slog.String("org_id", mem.OrgID.String()), slog.String("shipment_id", id.String()),
			slog.String("status", string(d.Shipment.Status)), slog.String("by", p.UserID.String()))
		httpx.WriteJSON(w, http.StatusOK, shipmentDetailJSON(d))
	}
}

// conflictWithShipment answers 409 with the current shipment, so a stale
// tab can reload instead of guessing.
func (h *shipmentHandlers) conflictWithShipment(w http.ResponseWriter, r *http.Request, orgID, id uuid.UUID, cause error) {
	cur, err := h.svc.GetShipment(r.Context(), orgID, id)
	if err != nil {
		h.fail(w, r, "shipment", err)
		return
	}
	code, msg := "invalid_transition", "this action is not allowed in the shipment's current status"
	if errors.Is(cause, shipments.ErrStaleVersion) {
		code, msg = "stale_version", "the shipment changed since you loaded it"
	}
	httpx.WriteJSON(w, http.StatusConflict, map[string]any{
		"code": code, "message": msg, "requestId": httpx.RequestIDFrom(r.Context()), "current": shipmentDetailJSON(cur),
	})
}

func (h *shipmentHandlers) assign(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	p, _ := auth.PrincipalFrom(r.Context())
	id, ok := pathID(w, r, "shipment")
	if !ok {
		return
	}
	var req assignRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	a, err := h.svc.Assign(r.Context(), mem.OrgID, id, p.UserID, shipments.NewAssignment(req))
	if err != nil {
		h.fail(w, r, "shipment", err)
		return
	}
	h.logger.InfoContext(r.Context(), "device assigned",
		slog.String("org_id", mem.OrgID.String()), slog.String("shipment_id", id.String()),
		slog.String("assignment_id", a.ID.String()), slog.String("device_id", a.DeviceID.String()), slog.String("by", p.UserID.String()))
	w.Header().Set("Location", r.URL.Path+"/"+a.ID.String())
	httpx.WriteJSON(w, http.StatusCreated, assignmentJSON(a))
}

func (h *shipmentHandlers) endAssignment(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	p, _ := auth.PrincipalFrom(r.Context())
	id, ok := pathID(w, r, "assignment")
	if !ok {
		return
	}
	aid, ok := pathUUID(w, r, "assignment", "assignment")
	if !ok {
		return
	}
	a, err := h.svc.EndAssignment(r.Context(), mem.OrgID, id, aid, p.UserID)
	if err != nil {
		h.fail(w, r, "assignment", err)
		return
	}
	h.logger.InfoContext(r.Context(), "device assignment ended",
		slog.String("org_id", mem.OrgID.String()), slog.String("shipment_id", id.String()),
		slog.String("assignment_id", aid.String()), slog.String("status", string(a.Status)), slog.String("by", p.UserID.String()))
	httpx.WriteJSON(w, http.StatusOK, assignmentJSON(a))
}

func (h *shipmentHandlers) readings(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	id, ok := pathID(w, r, "shipment")
	if !ok {
		return
	}
	q := r.URL.Query()
	res, err := h.svc.Readings(r.Context(), mem.OrgID, id, shipments.ReadingsQuery{
		Resolution: q.Get("resolution"), From: q.Get("from"), To: q.Get("to"),
	})
	if err != nil {
		h.fail(w, r, "shipment", err)
		return
	}
	out := ShipmentReadingsJSON{
		ShipmentID: res.Shipment.ID, ProfileVersion: res.Shipment.ProfileVersion, Limits: limitsJSON(res.Limits),
		Resolution: string(res.Resolution), From: res.From, To: res.To, Truncated: res.Truncated,
		Series: make([]SeriesJSON, len(res.Series)),
	}
	for i, s := range res.Series {
		js := SeriesJSON{DeviceID: s.DeviceID, DeviceSerial: s.DeviceSerial, DeviceName: s.DeviceName, Points: make([]ReadingPointJSON, len(s.Points))}
		for j, pt := range s.Points {
			js.Points[j] = ReadingPointJSON{T: pt.At, MinMilli: pt.MinMilli, MaxMilli: pt.MaxMilli, AvgMilli: pt.AvgMilli, N: pt.N, DoorOpen: pt.DoorOpen}
		}
		out.Series[i] = js
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *shipmentHandlers) fail(w http.ResponseWriter, r *http.Request, what string, err error) {
	var verr *shipments.ValidationError
	var overlap *shipments.OverlapError
	switch {
	case errors.As(err, &verr):
		httpx.WriteValidation(w, r, verr.Fields)
	case errors.As(err, &overlap):
		conflicts := make([]AssignmentJSON, len(overlap.Conflicts))
		for i, c := range overlap.Conflicts {
			conflicts[i] = assignmentJSON(c)
		}
		httpx.WriteJSON(w, http.StatusConflict, map[string]any{
			"code": "assignment_overlap", "message": "the device is already assigned during part of this period",
			"requestId": httpx.RequestIDFrom(r.Context()), "conflicts": conflicts,
		})
	case errors.Is(err, shipments.ErrNotAssignable):
		httpx.WriteError(w, r, http.StatusConflict, "shipment_not_assignable", "devices can only be assigned before the shipment is delivered")
	case errors.Is(err, shipments.ErrAssignmentEnded):
		httpx.WriteError(w, r, http.StatusConflict, "assignment_ended", "the assignment has already ended")
	case errors.Is(err, shipments.ErrNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "not_found", what+" not found")
	case errors.Is(err, shipments.ErrDuplicateCode):
		httpx.WriteError(w, r, http.StatusConflict, "code_taken", "a profile with this code already exists")
	case errors.Is(err, shipments.ErrDuplicateRef):
		httpx.WriteError(w, r, http.StatusConflict, "reference_taken", "a shipment with this reference already exists")
	case errors.Is(err, shipments.ErrUnchanged):
		httpx.WriteError(w, r, http.StatusConflict, "unchanged", "the limits equal the latest version; nothing to add")
	default:
		h.logger.ErrorContext(r.Context(), what+" request", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", what+" request failed")
	}
}
