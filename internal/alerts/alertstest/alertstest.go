// Package alertstest is an in-memory alerts.Store for handler tests.
package alertstest

import (
	"context"
	"slices"
	"sync"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/alerts"
)

// Store keeps alerts and their history in memory. It applies the same
// version and transition checks as store.AlertStore.
type Store struct {
	mu     sync.Mutex
	alerts map[uuid.UUID]*alerts.Detail
	nextID int64
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{alerts: map[uuid.UUID]*alerts.Detail{}}
}

var _ alerts.Store = (*Store)(nil)

// Add stores an alert as the evaluator would open it (status open,
// version 1) and returns it.
func (s *Store) Add(a alerts.Alert) alerts.Alert {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a.ID == uuid.Nil {
		a.ID = uuid.New()
	}
	if a.Status == "" {
		a.Status = alerts.StatusOpen
	}
	if a.Version == 0 {
		a.Version = 1
	}
	if a.UpdatedAt.IsZero() {
		a.UpdatedAt = a.OpenedAt
	}
	s.alerts[a.ID] = &alerts.Detail{Alert: a}
	return a
}

// List implements alerts.Store.
func (s *Store) List(_ context.Context, f alerts.ListFilter) ([]alerts.Alert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []alerts.Alert
	for _, d := range s.alerts {
		a := d.Alert
		if a.OrgID != f.OrgID || (f.Status != "" && a.Status != f.Status) || (f.ShipmentID != nil && a.ShipmentID != *f.ShipmentID) {
			continue
		}
		if f.After != nil && !before(a, *f.After) {
			continue
		}
		out = append(out, a)
	}
	slices.SortFunc(out, func(x, y alerts.Alert) int {
		if c := y.OpenedAt.Compare(x.OpenedAt); c != 0 {
			return c
		}
		return slices.Compare(y.ID[:], x.ID[:])
	})
	if len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

// before reports whether a sorts after the cursor in the newest-first list.
func before(a alerts.Alert, c alerts.Cursor) bool {
	if !a.OpenedAt.Equal(c.OpenedAt) {
		return a.OpenedAt.Before(c.OpenedAt)
	}
	return slices.Compare(a.ID[:], c.ID[:]) < 0
}

// Get implements alerts.Store.
func (s *Store) Get(_ context.Context, orgID, id uuid.UUID) (alerts.Detail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.alerts[id]
	if !ok || d.OrgID != orgID {
		return alerts.Detail{}, alerts.ErrNotFound
	}
	return clone(d), nil
}

// Apply implements alerts.Store.
func (s *Store) Apply(_ context.Context, c alerts.Change) (alerts.Detail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.alerts[c.AlertID]
	if !ok || d.OrgID != c.OrgID {
		return alerts.Detail{}, alerts.ErrNotFound
	}
	if d.Version != c.ExpectedVersion {
		return alerts.Detail{}, alerts.ErrStaleVersion
	}
	to, err := alerts.Next(d.Status, c.Action)
	if err != nil {
		return alerts.Detail{}, err
	}
	by, at := c.By, c.At
	ev := alerts.EventAcknowledged
	switch c.Action {
	case alerts.ActionAcknowledge:
		d.AcknowledgedBy, d.AcknowledgedAt, d.AckNote = &by, &at, c.Note
	case alerts.ActionResolve:
		ev = alerts.EventResolved
		d.ResolvedBy, d.ResolvedAt, d.ResolutionNote = &by, &at, c.Note
	}
	d.Status, d.Version, d.UpdatedAt = to, d.Version+1, at
	s.nextID++
	d.Events = append(d.Events, alerts.Event{ID: s.nextID, Type: ev, Version: d.Version, Actor: &by, Note: c.Note, At: at})
	return clone(d), nil
}

func clone(d *alerts.Detail) alerts.Detail {
	out := *d
	out.Events = slices.Clone(d.Events)
	return out
}
