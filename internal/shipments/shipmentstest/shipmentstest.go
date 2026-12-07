// Package shipmentstest provides an in-memory shipments.Store with the
// same rules as the PostgreSQL store (version checks, pinning, lifecycle).
package shipmentstest

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
)

type profile struct {
	p        shipments.Profile
	versions []shipments.ProfileVersion // oldest first
}

// Store is an in-memory shipments.Store.
type Store struct {
	mu        sync.Mutex
	profiles  map[uuid.UUID]*profile
	shipments map[uuid.UUID]*shipments.Detail
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{profiles: map[uuid.UUID]*profile{}, shipments: map[uuid.UUID]*shipments.Detail{}}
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
	return d
}

// ListShipments implements shipments.Store.
func (s *Store) ListShipments(_ context.Context, f shipments.ListFilter) ([]shipments.Shipment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []shipments.Shipment{}
	for _, d := range s.shipments {
		sh := d.Shipment
		if sh.OrgID != f.OrgID || (f.Status != "" && sh.Status != f.Status) {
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
	d.Events = append(d.Events, shipments.Event{Version: sh.Version, Action: p.Action, From: from, To: to, Reason: p.Reason, At: at, Actor: p.By})
	return s.withProfile(*d), nil
}
