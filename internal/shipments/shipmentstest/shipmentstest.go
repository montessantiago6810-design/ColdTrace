// Package shipmentstest provides an in-memory shipments.Store with the
// same rules as the PostgreSQL store (version checks, pinning, lifecycle).
package shipmentstest

import (
	"context"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
)

type profile struct {
	p        shipments.Profile
	versions []shipments.ProfileVersion // oldest first
}

// Device is a device as the assignment rules see it.
type Device struct {
	OrgID   uuid.UUID
	Serial  string
	Name    string
	Sensor  bool
	Revoked bool
}

// Reading is one stored reading.
type Reading struct {
	OrgID      uuid.UUID
	DeviceID   uuid.UUID
	MeasuredAt time.Time
	TempMilli  int32
	DoorOpen   bool
}

// Store is an in-memory shipments.Store.
type Store struct {
	mu          sync.Mutex
	profiles    map[uuid.UUID]*profile
	shipments   map[uuid.UUID]*shipments.Detail
	devices     map[uuid.UUID]Device
	assignments []shipments.Assignment
	readings    []Reading
	alertRules  map[uuid.UUID][]string // shipment → rule kinds of its alerts
}

// AddAlert records an alert of the rule kind on the shipment, for the
// list filter's alert condition.
func (s *Store) AddAlert(shipmentID uuid.UUID, rule string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.alertRules == nil {
		s.alertRules = map[uuid.UUID][]string{}
	}
	s.alertRules[shipmentID] = append(s.alertRules[shipmentID], rule)
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{profiles: map[uuid.UUID]*profile{}, shipments: map[uuid.UUID]*shipments.Detail{}, devices: map[uuid.UUID]Device{}}
}

// AddDevice registers a device and returns its id.
func (s *Store) AddDevice(d Device) uuid.UUID {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := uuid.New()
	s.devices[id] = d
	return id
}

// AddReading stores a reading (no duplicate check).
func (s *Store) AddReading(r Reading) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.MeasuredAt = r.MeasuredAt.UTC()
	s.readings = append(s.readings, r)
}

var _ shipments.Store = (*Store)(nil)

// Count returns the number of profiles and shipments.
func (s *Store) Count() (profiles, ships int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.profiles), len(s.shipments)
}

func (pr *profile) detail() shipments.ProfileDetail {
	d := shipments.ProfileDetail{Profile: pr.p, Versions: slices.Clone(pr.versions)}
	slices.Reverse(d.Versions)
	return d
}

// CreateProfile implements shipments.Store.
func (s *Store) CreateProfile(_ context.Context, p shipments.CreateProfileParams) (shipments.ProfileDetail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, pr := range s.profiles {
		if pr.p.OrgID == p.OrgID && pr.p.Code == p.Code {
			return shipments.ProfileDetail{}, shipments.ErrDuplicateCode
		}
	}
	id := uuid.New()
	v := shipments.ProfileVersion{ProfileID: id, Version: 1, Limits: p.Limits, ChangeNote: p.Note, CreatedBy: p.CreatedBy}
	pr := &profile{
		p:        shipments.Profile{ID: id, OrgID: p.OrgID, Code: p.Code, Name: p.Name, LatestVersion: 1, Latest: v},
		versions: []shipments.ProfileVersion{v},
	}
	s.profiles[id] = pr
	return pr.detail(), nil
}

// AddProfileVersion implements shipments.Store.
func (s *Store) AddProfileVersion(_ context.Context, p shipments.AddVersionParams) (shipments.ProfileDetail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pr, ok := s.profiles[p.ProfileID]
	if !ok || pr.p.OrgID != p.OrgID {
		return shipments.ProfileDetail{}, shipments.ErrNotFound
	}
	if pr.p.LatestVersion != p.BaseVersion {
		return shipments.ProfileDetail{}, shipments.ErrStaleVersion
	}
	if pr.p.Latest.Limits.Equal(p.Limits) {
		return shipments.ProfileDetail{}, shipments.ErrUnchanged
	}
	v := shipments.ProfileVersion{ProfileID: p.ProfileID, Version: p.BaseVersion + 1, Limits: p.Limits, ChangeNote: p.Note, CreatedBy: p.CreatedBy}
	pr.versions = append(pr.versions, v)
	pr.p.LatestVersion, pr.p.Latest = v.Version, v
	return pr.detail(), nil
}

// ListProfiles implements shipments.Store.
func (s *Store) ListProfiles(_ context.Context, orgID uuid.UUID, limit int) ([]shipments.Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []shipments.Profile{}
	for _, pr := range s.profiles {
		if pr.p.OrgID == orgID {
			out = append(out, pr.p)
		}
	}
	slices.SortFunc(out, func(a, b shipments.Profile) int { return strings.Compare(a.Code, b.Code) })
	return out[:min(len(out), limit)], nil
}

// GetProfile implements shipments.Store.
func (s *Store) GetProfile(_ context.Context, orgID, id uuid.UUID) (shipments.ProfileDetail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pr, ok := s.profiles[id]
	if !ok || pr.p.OrgID != orgID {
		return shipments.ProfileDetail{}, shipments.ErrNotFound
	}
	return pr.detail(), nil
}

// CreateShipment implements shipments.Store.
func (s *Store) CreateShipment(_ context.Context, p shipments.CreateShipmentParams) (shipments.Detail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pr, ok := s.profiles[p.ProfileID]
	if !ok || pr.p.OrgID != p.OrgID {
		return shipments.Detail{}, shipments.ErrProfileNotFound
	}
	for _, d := range s.shipments {
		if d.Shipment.OrgID == p.OrgID && d.Shipment.Reference == p.Reference {
			return shipments.Detail{}, shipments.ErrDuplicateRef
		}
	}
	d := &shipments.Detail{
		Shipment: shipments.Shipment{
			ID: uuid.New(), OrgID: p.OrgID, Reference: p.Reference, ProfileID: p.ProfileID, ProfileVersion: pr.p.LatestVersion,
			Status: shipments.StatusPlanned, PlannedStart: p.PlannedStart, PlannedEnd: p.PlannedEnd, Version: 1,
			CreatedAt: p.At, CreatedBy: p.CreatedBy, UpdatedAt: p.At,
		},
		Legs:   slices.Clone(p.Legs),
		Events: []shipments.Event{{Version: 1, Action: shipments.ActionCreate, To: shipments.StatusPlanned, At: p.At, Actor: p.CreatedBy}},
	}
	s.shipments[d.Shipment.ID] = d
	return s.withProfile(*d), nil
}

func (s *Store) withProfile(d shipments.Detail) shipments.Detail {
	pr := s.profiles[d.Shipment.ProfileID]
	d.Profile = shipments.ProfileSnapshot{
		Code: pr.p.Code, Name: pr.p.Name, Version: pr.versions[d.Shipment.ProfileVersion-1], LatestVersion: pr.p.LatestVersion,
	}
	d.Legs, d.Events = slices.Clone(d.Legs), slices.Clone(d.Events)
	d.Assignments = s.assignmentsOf(d.Shipment.ID)
	return d
}

func (s *Store) assignmentsOf(shipmentID uuid.UUID) []shipments.Assignment {
	out := []shipments.Assignment{}
	for _, a := range s.assignments {
		if a.ShipmentID == shipmentID {
			out = append(out, a)
		}
	}
	shipments.SortAssignments(out)
	return out
}

// Assign implements shipments.AssignmentStore.
func (s *Store) Assign(_ context.Context, p shipments.AssignParams) (shipments.Assignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.shipments[p.ShipmentID]
	if !ok || d.Shipment.OrgID != p.OrgID {
		return shipments.Assignment{}, shipments.ErrNotFound
	}
	if !d.Shipment.Status.AcceptsAssignments() {
		return shipments.Assignment{}, shipments.ErrNotAssignable
	}
	dev, ok := s.devices[p.DeviceID]
	if !ok || dev.OrgID != p.OrgID || !dev.Sensor || dev.Revoked {
		return shipments.Assignment{}, shipments.ErrDeviceNotFound
	}
	if len(s.assignmentsOf(p.ShipmentID)) >= shipments.MaxAssignments {
		return shipments.Assignment{}, &shipments.ValidationError{Fields: map[string]string{"deviceId": "a shipment has at most 50 assignments"}}
	}
	conflicts := []shipments.Assignment{}
	for _, a := range s.assignments {
		if a.DeviceID == p.DeviceID && a.Overlaps(p.From, p.To) {
			conflicts = append(conflicts, a)
		}
	}
	if len(conflicts) > 0 {
		shipments.SortAssignments(conflicts)
		return shipments.Assignment{}, &shipments.OverlapError{Conflicts: conflicts}
	}
	a := shipments.Assignment{
		ID: uuid.New(), ShipmentID: p.ShipmentID, ShipmentReference: d.Shipment.Reference,
		DeviceID: p.DeviceID, DeviceSerial: dev.Serial, DeviceName: dev.Name,
		From: p.From, To: p.To, Status: shipments.AssignmentActive, CreatedAt: p.At, CreatedBy: p.By,
	}
	s.assignments = append(s.assignments, a)
	return a, nil
}

// EndAssignment implements shipments.AssignmentStore.
func (s *Store) EndAssignment(_ context.Context, p shipments.EndAssignmentParams) (shipments.Assignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, a := range s.assignments {
		if a.ID != p.AssignmentID || a.ShipmentID != p.ShipmentID {
			continue
		}
		if d := s.shipments[a.ShipmentID]; d.Shipment.OrgID != p.OrgID {
			break
		}
		next, ok := shipments.EndAt(a, p.At)
		if !ok {
			return shipments.Assignment{}, shipments.ErrAssignmentEnded
		}
		at, by := p.At, p.By
		next.EndedAt, next.EndedBy = &at, &by
		s.assignments[i] = next
		return next, nil
	}
	return shipments.Assignment{}, shipments.ErrNotFound
}

// ShipmentReadings implements shipments.AssignmentStore with the same
// ordering and bucketing as the SQL (buckets aligned to 2000-01-01 UTC,
// which Truncate matches for whole minutes).
func (s *Store) ShipmentReadings(_ context.Context, p shipments.ReadingsParams) ([]shipments.ReadingPoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.shipments[p.ShipmentID]
	if !ok || d.Shipment.OrgID != p.OrgID {
		return []shipments.ReadingPoint{}, nil
	}
	raw := []shipments.ReadingPoint{}
	for _, r := range s.readings {
		if r.OrgID != p.OrgID || r.MeasuredAt.Before(p.From) || !r.MeasuredAt.Before(p.To) {
			continue
		}
		for _, a := range s.assignments {
			if a.ShipmentID == p.ShipmentID && a.DeviceID == r.DeviceID && a.Covers(r.MeasuredAt) {
				door := int32(0)
				if r.DoorOpen {
					door = 1
				}
				raw = append(raw, shipments.ReadingPoint{
					DeviceID: r.DeviceID, At: r.MeasuredAt, MinMilli: r.TempMilli, MaxMilli: r.TempMilli, AvgMilli: r.TempMilli, N: 1, DoorOpen: door,
				})
				break
			}
		}
	}
	order := func(a, b shipments.ReadingPoint) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(a.DeviceID.String(), b.DeviceID.String())
	}
	slices.SortStableFunc(raw, order)
	if p.Bucket == 0 {
		return raw[:min(len(raw), p.MaxRows)], nil
	}
	type key struct {
		dev uuid.UUID
		at  time.Time
	}
	type acc struct {
		pt  shipments.ReadingPoint
		sum int64
	}
	buckets := map[key]*acc{}
	for _, r := range raw {
		k := key{r.DeviceID, r.At.Truncate(p.Bucket)}
		b, ok := buckets[k]
		if !ok {
			b = &acc{pt: shipments.ReadingPoint{DeviceID: k.dev, At: k.at, MinMilli: r.MinMilli, MaxMilli: r.MaxMilli}}
			buckets[k] = b
		}
		b.pt.MinMilli, b.pt.MaxMilli = min(b.pt.MinMilli, r.MinMilli), max(b.pt.MaxMilli, r.MaxMilli)
		b.pt.N++
		b.pt.DoorOpen += r.DoorOpen
		b.sum += int64(r.AvgMilli)
	}
	out := make([]shipments.ReadingPoint, 0, len(buckets))
	for _, b := range buckets {
		b.pt.AvgMilli = int32(math.Round(float64(b.sum) / float64(b.pt.N))) //nolint:gosec // mean of int32 values
		out = append(out, b.pt)
	}
	slices.SortFunc(out, order)
	return out[:min(len(out), p.MaxRows)], nil
}

// ListShipments implements shipments.Store.
func (s *Store) ListShipments(_ context.Context, f shipments.ListFilter) ([]shipments.Shipment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []shipments.Shipment{}
	for _, d := range s.shipments {
		sh := d.Shipment
		if sh.OrgID != f.OrgID || (f.Status != "" && sh.Status != f.Status) || !s.matches(d, f) {
			continue
		}
		if f.After != nil && !before(sh, *f.After) {
			continue
		}
		out = append(out, sh)
	}
	slices.SortFunc(out, func(a, b shipments.Shipment) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(b.ID.String(), a.ID.String())
	})
	return out[:min(len(out), f.Limit)], nil
}

// before reports whether sh sorts after the cursor in the newest-first
// order, i.e. (created_at, id) < cursor like the SQL query.
func before(sh shipments.Shipment, c shipments.Cursor) bool {
	if c := sh.CreatedAt.Compare(c.CreatedAt); c != 0 {
		return c < 0
	}
	return strings.Compare(sh.ID.String(), c.ID.String()) < 0
}

// GetShipment implements shipments.Store.
func (s *Store) GetShipment(_ context.Context, orgID, id uuid.UUID) (shipments.Detail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.shipments[id]
	if !ok || d.Shipment.OrgID != orgID {
		return shipments.Detail{}, shipments.ErrNotFound
	}
	return s.withProfile(*d), nil
}

// Transition implements shipments.Store.
func (s *Store) Transition(_ context.Context, p shipments.TransitionParams) (shipments.Detail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.shipments[p.ID]
	if !ok || d.Shipment.OrgID != p.OrgID {
		return shipments.Detail{}, shipments.ErrNotFound
	}
	if d.Shipment.Version != p.ExpectedVersion {
		return shipments.Detail{}, shipments.ErrStaleVersion
	}
	from := d.Shipment.Status
	to, err := shipments.Next(from, p.Action)
	if err != nil {
		return shipments.Detail{}, err
	}
	at := p.At
	sh := &d.Shipment
	switch p.Action {
	case shipments.ActionStart:
		sh.ActualStart = &at
	case shipments.ActionDeliver:
		sh.ActualEnd = &at
	case shipments.ActionClose:
		sh.ClosedAt = &at
	case shipments.ActionCancel:
		sh.CanceledAt, sh.CancelReason = &at, p.Reason
	}
	sh.Status, sh.Version, sh.UpdatedAt = to, sh.Version+1, at
	if p.Action == shipments.ActionDeliver || p.Action == shipments.ActionCancel {
		for i, a := range s.assignments {
			if a.ShipmentID != sh.ID {
				continue
			}
			if next, ok := shipments.EndAt(a, at); ok {
				by := p.By
				next.EndedAt, next.EndedBy = &at, &by
				s.assignments[i] = next
			}
		}
	}
	d.Events = append(d.Events, shipments.Event{Version: sh.Version, Action: p.Action, From: from, To: to, Reason: p.Reason, At: at, Actor: p.By})
	return s.withProfile(*d), nil
}

// matches applies the query conditions of the list filter like the SQL.
func (s *Store) matches(d *shipments.Detail, f shipments.ListFilter) bool {
	sh := d.Shipment
	if f.PlannedFrom != nil && sh.PlannedStart.Before(*f.PlannedFrom) {
		return false
	}
	if f.PlannedBefore != nil && !sh.PlannedStart.Before(*f.PlannedBefore) {
		return false
	}
	anyLeg := func(ok func(shipments.Leg) bool) bool {
		for _, l := range d.Legs {
			if ok(l) {
				return true
			}
		}
		return false
	}
	site := func(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), b) }
	if f.Mode != "" && !anyLeg(func(l shipments.Leg) bool { return l.Mode == f.Mode }) {
		return false
	}
	if f.Origin != "" && !anyLeg(func(l shipments.Leg) bool { return site(l.Origin, f.Origin) }) {
		return false
	}
	if f.Destination != "" && !anyLeg(func(l shipments.Leg) bool { return site(l.Destination, f.Destination) }) {
		return false
	}
	if f.AlertRule != "" {
		found := false
		for _, r := range s.alertRules[sh.ID] {
			if f.AlertRule == shipments.AlertAny || r == f.AlertRule {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}
