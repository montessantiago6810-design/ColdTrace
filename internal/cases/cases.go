// Package cases is incident case files: a reviewer opens a case for a
// shipment (usually from one of its alerts) and the evidence on screen at
// that moment is frozen into a hashed, immutable snapshot.
//
// The PostgreSQL side is store.CaseStore (migration 00009). The store
// collects the evidence in one repeatable-read transaction, so the
// snapshot is a consistent picture even while readings keep arriving.
package cases

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Errors returned by Service and Store.
var (
	ErrNotFound         = errors.New("cases: not found")
	ErrShipmentNotFound = errors.New("cases: shipment not found")
	ErrAlertNotFound    = errors.New("cases: alert not found for this shipment")
	ErrTooManyReadings  = errors.New("cases: too many readings for one snapshot")
)

// ExistsError means the alert already has a case.
type ExistsError struct{ CaseID uuid.UUID }

func (e *ExistsError) Error() string {
	return fmt.Sprintf("cases: alert already has case %s", e.CaseID)
}

// ValidationError lists invalid input fields.
type ValidationError struct{ Fields map[string]string }

func (e *ValidationError) Error() string { return fmt.Sprintf("cases: invalid fields %v", e.Fields) }

// Limits on case text.
const (
	MaxTitle = 200
	MaxNote  = 2000
	// DefaultPageSize and MaxPageSize bound case lists.
	DefaultPageSize = 50
	MaxPageSize     = 200
)

// Case is a case row without the snapshot bytes.
type Case struct {
	ID                uuid.UUID
	OrgID             uuid.UUID
	Number            int32
	ShipmentID        uuid.UUID
	ShipmentReference string
	AlertID           *uuid.UUID
	Title             string
	Note              string
	SnapshotFormat    string
	SnapshotSHA256    string
	SnapshotBytes     int
	Readings          int32
	CreatedBy         uuid.UUID
	CreatedByName     string
	CreatedAt         time.Time
}

// Reference is the human case number, e.g. CASE-000042.
func (c Case) Reference() string { return Reference(c.Number) }

// Reference formats a case number.
func Reference(n int32) string { return fmt.Sprintf("CASE-%06d", n) }

// Stored is a case with its snapshot bytes as stored.
type Stored struct {
	Case
	Snapshot []byte
}

// Detail is a case with its verified snapshot. Verified is false (and
// Snapshot empty) when the stored bytes do not match the stored hash.
type Detail struct {
	Stored
	Verified bool
	Decoded  Snapshot
}

// NewCase is the input to Service.Create.
type NewCase struct {
	ShipmentID uuid.UUID
	AlertID    *uuid.UUID
	Title      string
	Note       string
}

// CreateParams is a validated case for Store.Create. The store assigns
// the number, collects the evidence into Snapshot fields it owns and
// encodes it with EncodeSnapshot.
type CreateParams struct {
	ID         uuid.UUID
	OrgID      uuid.UUID
	ShipmentID uuid.UUID
	AlertID    *uuid.UUID
	Title      string
	Note       string
	By         uuid.UUID
	At         time.Time
}

// ListFilter selects cases, newest first.
type ListFilter struct {
	OrgID      uuid.UUID
	ShipmentID *uuid.UUID
	Limit      int
}

// Store persists cases.
type Store interface {
	// Create collects the shipment's evidence, freezes it and inserts the
	// case. It returns ErrShipmentNotFound, ErrAlertNotFound, an
	// *ExistsError or ErrTooManyReadings.
	Create(ctx context.Context, p CreateParams) (Stored, error)
	List(ctx context.Context, f ListFilter) ([]Case, error)
	Get(ctx context.Context, orgID, id uuid.UUID) (Stored, error)
}

// Service validates input and verifies snapshots on read.
type Service struct {
	store        Store
	dispositions DispositionStore
	now          func() time.Time
}

// NewService returns a service; now nil means time.Now.
func NewService(store Store, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{store: store, now: now}
}

// Create opens a case and returns it with its verified snapshot.
func (s *Service) Create(ctx context.Context, orgID, by uuid.UUID, in NewCase) (Detail, error) {
	fields := map[string]string{}
	title := strings.TrimSpace(in.Title)
	switch {
	case title == "":
		fields["title"] = "is required"
	case utf8.RuneCountInString(title) > MaxTitle:
		fields["title"] = fmt.Sprintf("must be at most %d characters", MaxTitle)
	case hasControl(title, false):
		fields["title"] = "must be one line of text"
	}
	note := strings.TrimSpace(in.Note)
	switch {
	case utf8.RuneCountInString(note) > MaxNote:
		fields["note"] = fmt.Sprintf("must be at most %d characters", MaxNote)
	case hasControl(note, true):
		fields["note"] = "must not contain control characters"
	}
	if in.ShipmentID == uuid.Nil {
		fields["shipmentId"] = "is required"
	}
	if in.AlertID != nil && *in.AlertID == uuid.Nil {
		fields["alertId"] = "must be an alert ID"
	}
	if len(fields) > 0 {
		return Detail{}, &ValidationError{Fields: fields}
	}
	st, err := s.store.Create(ctx, CreateParams{
		ID: uuid.New(), OrgID: orgID, ShipmentID: in.ShipmentID, AlertID: in.AlertID,
		Title: title, Note: note, By: by, At: s.now().UTC().Truncate(time.Microsecond),
	})
	if err != nil {
		return Detail{}, err
	}
	return verify(st), nil
}

// List returns cases newest first.
func (s *Service) List(ctx context.Context, f ListFilter) ([]Case, error) {
	return s.store.List(ctx, f)
}

// Get returns a case with its snapshot checked against the stored hash.
func (s *Service) Get(ctx context.Context, orgID, id uuid.UUID) (Detail, error) {
	st, err := s.store.Get(ctx, orgID, id)
	if err != nil {
		return Detail{}, err
	}
	return verify(st), nil
}

func verify(st Stored) Detail {
	snap, err := Verify(st.Snapshot, st.SnapshotSHA256)
	if err != nil {
		return Detail{Stored: st}
	}
	return Detail{Stored: st, Verified: true, Decoded: snap}
}

func hasControl(s string, allowNewlines bool) bool {
	for _, r := range s {
		if allowNewlines && (r == '\n' || r == '\t') {
			continue
		}
		if r == '\r' && allowNewlines {
			continue
		}
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return true
		}
	}
	return false
}
