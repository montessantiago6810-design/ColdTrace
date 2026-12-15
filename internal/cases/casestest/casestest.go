// Package casestest provides an in-memory cases.Store for API tests.
package casestest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/cases"
)

type shipment struct {
	org       uuid.UUID
	reference string
	readings  []cases.SnapshotReading
}

// Store keeps shipments, alerts and cases in memory with the same rules as
// store.CaseStore: same-org shipments, alerts of that shipment only, one
// case per alert, numbers per organization.
type Store struct {
	mu        sync.Mutex
	shipments map[uuid.UUID]shipment
	alerts    map[uuid.UUID]uuid.UUID // alert → shipment
	cases     []cases.Stored
	disps     []cases.Disposition
	names     map[uuid.UUID]string
	// MaxReadings mirrors cases.MaxSnapshotReadings (tests lower it).
	MaxReadings int
	// Decorate, when set, adds evidence (evaluations, alerts) to each
	// snapshot before it is encoded.
	Decorate func(*cases.Snapshot)
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{
		shipments: map[uuid.UUID]shipment{}, alerts: map[uuid.UUID]uuid.UUID{}, names: map[uuid.UUID]string{},
		MaxReadings: cases.MaxSnapshotReadings,
	}
}

// shipmentStart is when every test shipment's sensor period begins.
var shipmentStart = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

// AddShipment registers a shipment of org with n readings a minute apart.
func (s *Store) AddShipment(org uuid.UUID, reference string, n int) uuid.UUID {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := uuid.New()
	start := shipmentStart
	readings := make([]cases.SnapshotReading, n)
	for i := range readings {
		readings[i] = cases.SnapshotReading{MeasuredAt: start.Add(time.Duration(i) * time.Minute), Seq: int64(i), TempCMilli: 5000}
	}
	s.shipments[id] = shipment{org: org, reference: reference, readings: readings}
	return id
}

// AddAlert registers an alert of shipment.
func (s *Store) AddAlert(shipmentID uuid.UUID) uuid.UUID {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := uuid.New()
	s.alerts[id] = shipmentID
	return id
}

// SetName sets the display name returned for a user.
func (s *Store) SetName(user uuid.UUID, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.names[user] = name
}

// Tamper replaces a stored snapshot's bytes (keeping the hash), like an
// edit made behind the application's back.
func (s *Store) Tamper(id uuid.UUID, edit func([]byte) []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.cases {
		if s.cases[i].ID == id {
			s.cases[i].Snapshot = edit(slices.Clone(s.cases[i].Snapshot))
		}
	}
}

// TamperWithHash replaces a stored snapshot's bytes and stores their new
// hash as well (reported to done), like an edit by someone who can write
// both columns.
func (s *Store) TamperWithHash(id uuid.UUID, edit func([]byte) []byte, done func(digest string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.cases {
		if s.cases[i].ID == id {
			b := edit(slices.Clone(s.cases[i].Snapshot))
			s.cases[i].Snapshot = b
			s.cases[i].SnapshotSHA256 = cases.Digest(b)
			s.cases[i].SnapshotBytes = len(b)
			done(s.cases[i].SnapshotSHA256)
		}
	}
}

// Create implements cases.Store.
func (s *Store) Create(_ context.Context, p cases.CreateParams) (cases.Stored, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sh, ok := s.shipments[p.ShipmentID]
	if !ok || sh.org != p.OrgID {
		return cases.Stored{}, cases.ErrShipmentNotFound
	}
	if p.AlertID != nil {
		if s.alerts[*p.AlertID] != p.ShipmentID {
			return cases.Stored{}, cases.ErrAlertNotFound
		}
		for _, c := range s.cases {
			if c.AlertID != nil && *c.AlertID == *p.AlertID {
				return cases.Stored{}, &cases.ExistsError{CaseID: c.ID}
			}
		}
	}
	if len(sh.readings) > s.MaxReadings {
		return cases.Stored{}, cases.ErrTooManyReadings
	}
	var number int32 = 1
	for _, c := range s.cases {
		if c.OrgID == p.OrgID && c.Number >= number {
			number = c.Number + 1
		}
	}
	snap := cases.Snapshot{
		Format: cases.SnapshotFormat, CaseID: p.ID, OrgID: p.OrgID, Reference: cases.Reference(number), AlertID: p.AlertID,
		Title: p.Title, CapturedAt: p.At, CapturedBy: p.By,
		Shipment: cases.SnapshotShipment{ID: p.ShipmentID, Reference: sh.reference, Status: "in_transit", Version: 2},
		Profile:  cases.SnapshotProfile{Code: "CHILLED", Name: "Chilled", Version: 1, MinCMilli: 2000, MaxCMilli: 8000},
		Assignments: []cases.SnapshotAssignment{{
			ID: uuid.New(), DeviceID: uuid.New(), DeviceSerial: "SN-1", DeviceName: "Sensor 1", From: shipmentStart, Readings: sh.readings,
		}},
	}
	if s.Decorate != nil {
		s.Decorate(&snap)
	}
	raw, digest, err := cases.EncodeSnapshot(snap)
	if err != nil {
		return cases.Stored{}, err
	}
	st := cases.Stored{Snapshot: raw, Case: cases.Case{
		ID: p.ID, OrgID: p.OrgID, Number: number, ShipmentID: p.ShipmentID, ShipmentReference: sh.reference, AlertID: p.AlertID,
		Title: p.Title, Note: p.Note, SnapshotFormat: cases.SnapshotFormat, SnapshotSHA256: digest, SnapshotBytes: len(raw),
		Readings: int32(len(sh.readings)), CreatedBy: p.By, CreatedByName: s.names[p.By], CreatedAt: p.At, //nolint:gosec // test data
	}}
	s.cases = append(s.cases, st)
	return st, nil
}

// List implements cases.Store.
func (s *Store) List(_ context.Context, f cases.ListFilter) ([]cases.Case, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []cases.Case{}
	for i := len(s.cases) - 1; i >= 0 && len(out) < f.Limit; i-- {
		c := s.cases[i]
		if c.OrgID == f.OrgID && (f.ShipmentID == nil || c.ShipmentID == *f.ShipmentID) {
			out = append(out, c.Case)
		}
	}
	return out, nil
}

// Get implements cases.Store.
func (s *Store) Get(_ context.Context, orgID, id uuid.UUID) (cases.Stored, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.cases {
		if c.ID == id && c.OrgID == orgID {
			c.Snapshot = slices.Clone(c.Snapshot)
			return c, nil
		}
	}
	return cases.Stored{}, cases.ErrNotFound
}

var _ cases.DispositionStore = (*Store)(nil)

// InsertDisposition implements cases.DispositionStore with the database's
// rules: one per case, the case's own snapshot hash, step-up at most
// cases.StepUpMaxAge before the decision.
func (s *Store) InsertDisposition(_ context.Context, d cases.Disposition) (cases.Disposition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var c *cases.Stored
	for i := range s.cases {
		if s.cases[i].ID == d.CaseID && s.cases[i].OrgID == d.OrgID {
			c = &s.cases[i]
		}
	}
	if c == nil || c.SnapshotSHA256 != d.SnapshotSHA256 {
		return cases.Disposition{}, errors.New("casestest: disposition does not match a case snapshot")
	}
	if d.DecidedAt.Before(d.ReauthenticatedAt) || d.DecidedAt.Sub(d.ReauthenticatedAt) > cases.StepUpMaxAge {
		return cases.Disposition{}, errors.New("casestest: step-up too old")
	}
	for _, x := range s.disps {
		if x.CaseID == d.CaseID {
			return cases.Disposition{}, cases.ErrDispositionExists
		}
	}
	d.DecidedByName = s.names[d.DecidedBy]
	s.disps = append(s.disps, d)
	return d, nil
}

// Disposition implements cases.DispositionStore.
func (s *Store) Disposition(_ context.Context, orgID, caseID uuid.UUID) (cases.Disposition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.disps {
		if d.CaseID == caseID && d.OrgID == orgID {
			return d, nil
		}
	}
	return cases.Disposition{}, cases.ErrNoDisposition
}

// TamperDisposition edits a stored disposition behind the service's back.
func (s *Store) TamperDisposition(caseID uuid.UUID, edit func(*cases.Disposition)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.disps {
		if s.disps[i].CaseID == caseID {
			edit(&s.disps[i])
		}
	}
}
