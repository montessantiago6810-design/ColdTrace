package shipments

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Assignment errors.
var (
	// ErrNotAssignable: the shipment is delivered, closed or canceled.
	ErrNotAssignable = errors.New("shipments: devices can only be assigned to planned or in-transit shipments")
	// ErrDeviceNotFound: no active sensor with this id in the organization.
	ErrDeviceNotFound = errors.New("shipments: no active sensor with this id")
	// ErrAssignmentEnded: the assignment already ended or was withdrawn.
	ErrAssignmentEnded = errors.New("shipments: assignment already ended")
)

// OverlapError is returned when the device is already assigned (to this or
// another shipment) during part of the requested period. Conflicts lists
// those assignments; it may be empty if the conflicting one was written
// concurrently and could not be read back.
type OverlapError struct{ Conflicts []Assignment }

func (e *OverlapError) Error() string {
	return fmt.Sprintf("shipments: device already assigned during the period (%d conflicts)", len(e.Conflicts))
}

// AssignmentStatus is active or withdrawn (ended before it started).
type AssignmentStatus string

// Assignment statuses.
const (
	AssignmentActive    AssignmentStatus = "active"
	AssignmentWithdrawn AssignmentStatus = "withdrawn"
)

// Assignment links a sensor to a shipment for the half-open period
// [From, To). To is nil while the period is open.
type Assignment struct {
	ID                uuid.UUID
	ShipmentID        uuid.UUID
	ShipmentReference string
	DeviceID          uuid.UUID
	DeviceSerial      string
	DeviceName        string
	From              time.Time
	To                *time.Time
	Status            AssignmentStatus
	CreatedAt         time.Time
	CreatedBy         uuid.UUID
	EndedAt           *time.Time
	EndedBy           *uuid.UUID
}

// Covers reports whether a reading measured at t belongs to the
// assignment.
func (a Assignment) Covers(t time.Time) bool {
	return a.Status == AssignmentActive && !t.Before(a.From) && (a.To == nil || t.Before(*a.To))
}

// Overlaps reports whether the periods [from, to) and a's period share an
// instant. to == nil is open-ended. Withdrawn assignments overlap nothing.
func (a Assignment) Overlaps(from time.Time, to *time.Time) bool {
	if a.Status != AssignmentActive {
		return false
	}
	startsBeforeOtherEnds := to == nil || a.From.Before(*to)
	otherStartsBeforeEnd := a.To == nil || from.Before(*a.To)
	return startsBeforeOtherEnds && otherStartsBeforeEnd
}

// NewAssignment is the input to Service.Assign. Times are RFC 3339; an
// empty From means now, an empty To means open-ended.
type NewAssignment struct {
	DeviceID string
	From     string
	To       string
}

// AssignParams is what the store inserts.
type AssignParams struct {
	OrgID      uuid.UUID
	ShipmentID uuid.UUID
	DeviceID   uuid.UUID
	From       time.Time
	To         *time.Time
	By         uuid.UUID
	At         time.Time
}

// EndAssignmentParams ends an assignment at At.
type EndAssignmentParams struct {
	OrgID        uuid.UUID
	ShipmentID   uuid.UUID
	AssignmentID uuid.UUID
	By           uuid.UUID
	At           time.Time
}

// Assignment bounds.
const (
	// MaxBackdate is how far before now an assignment may start. Readings
	// already stored must not move to another shipment after the fact.
	MaxBackdate = 5 * time.Minute
	// MaxAssignmentSpan bounds a closed period, like MaxShipmentSpan.
	MaxAssignmentSpan = MaxShipmentSpan
	// MaxAssignments per shipment.
	MaxAssignments = 50
)

// AssignmentStore persists device assignments and reads the readings they
// attach. Every method filters by the organization.
type AssignmentStore interface {
	// Assign locks the shipment and the device and inserts the period:
	// ErrNotFound (shipment), ErrNotAssignable, ErrDeviceNotFound,
	// *OverlapError (also when the exclusion constraint fires).
	Assign(ctx context.Context, p AssignParams) (Assignment, error)
	// EndAssignment withdraws an assignment that has not started at p.At,
	// or ends its period at p.At: ErrNotFound, ErrAssignmentEnded.
	EndAssignment(ctx context.Context, p EndAssignmentParams) (Assignment, error)
	// ShipmentReadings returns readings of the shipment's active
	// assignments inside [From, To), raw or bucketed.
	ShipmentReadings(ctx context.Context, p ReadingsParams) ([]ReadingPoint, error)
}

// Assign links a sensor to a shipment. The server clock decides "now".
func (s *Service) Assign(ctx context.Context, orgID, shipmentID, by uuid.UUID, in NewAssignment) (Assignment, error) {
	now := s.Now()
	fields := map[string]string{}
	deviceID, err := uuid.Parse(strings.TrimSpace(in.DeviceID))
	if err != nil {
		fields["deviceId"] = "must be a device id"
	}
	from := now
	if v := strings.TrimSpace(in.From); v != "" {
		if from, err = parseTime(v); err != nil {
			fields["from"] = "must be an RFC 3339 time with an offset"
		}
	}
	var to *time.Time
	if v := strings.TrimSpace(in.To); v != "" {
		t, err := parseTime(v)
		if err != nil {
			fields["to"] = "must be an RFC 3339 time with an offset"
		} else {
			to = &t
		}
	}
	if _, bad := fields["from"]; !bad {
		switch {
		case from.Before(now.Add(-MaxBackdate)):
			fields["from"] = "must not be more than 5 minutes in the past: stored readings stay with their shipment"
		case from.After(now.Add(MaxPlannedAhead)):
			fields["from"] = "must be within a year"
		}
		if to != nil {
			switch {
			case !to.After(from):
				fields["to"] = "must be after from"
			case to.Sub(from) > MaxAssignmentSpan:
				fields["to"] = "the period may span at most 90 days"
			}
		}
	}
	if len(fields) > 0 {
		return Assignment{}, &ValidationError{Fields: fields}
	}
	a, err := s.store.Assign(ctx, AssignParams{
		OrgID: orgID, ShipmentID: shipmentID, DeviceID: deviceID, From: from, To: to, By: by, At: now,
	})
	if errors.Is(err, ErrDeviceNotFound) {
		return Assignment{}, &ValidationError{Fields: map[string]string{"deviceId": "no active sensor with this id in this organization"}}
	}
	return a, err
}

// EndAssignment ends an assignment now, or withdraws it if it has not
// started yet.
func (s *Service) EndAssignment(ctx context.Context, orgID, shipmentID, assignmentID, by uuid.UUID) (Assignment, error) {
	return s.store.EndAssignment(ctx, EndAssignmentParams{
		OrgID: orgID, ShipmentID: shipmentID, AssignmentID: assignmentID, By: by, At: s.Now(),
	})
}

// EndAt computes how an active assignment changes when it ends at t: a
// period that has not started is withdrawn, an open or later end moves to
// t, and a period that already ended stays (ok false). The PostgreSQL and
// in-memory stores both apply this rule.
func EndAt(a Assignment, t time.Time) (Assignment, bool) {
	if a.Status != AssignmentActive || (a.To != nil && !a.To.After(t)) {
		return a, false
	}
	if !a.From.Before(t) {
		a.Status = AssignmentWithdrawn
	} else {
		end := t
		a.To = &end
	}
	return a, true
}

// SortAssignments orders by start, then id, like the store.
func SortAssignments(list []Assignment) {
	slices.SortFunc(list, func(a, b Assignment) int {
		if c := a.From.Compare(b.From); c != 0 {
			return c
		}
		return strings.Compare(a.ID.String(), b.ID.String())
	})
}
