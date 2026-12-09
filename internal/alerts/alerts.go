// Package alerts is the alert lifecycle after the evaluator opened an
// alert: acknowledgment and resolution by staff, escalation of alerts
// nobody acknowledged, and notifications relayed from the outbox.
//
// The evaluator (internal/evaluator) decides when an alert exists; this
// package decides what people do with it. The PostgreSQL side is
// store.AlertStore (migration 00008).
package alerts

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Errors returned by Service and Store.
var (
	ErrNotFound          = errors.New("alerts: not found")
	ErrStaleVersion      = errors.New("alerts: changed by someone else")
	ErrInvalidTransition = errors.New("alerts: action not allowed in the current status")
	ErrInvalidCursor     = errors.New("alerts: invalid cursor")
)

// ValidationError lists invalid input fields.
type ValidationError struct{ Fields map[string]string }

func (e *ValidationError) Error() string { return fmt.Sprintf("alerts: invalid fields %v", e.Fields) }

// Status is where an alert is in its lifecycle.
type Status string

// Alert statuses. resolved is final.
const (
	StatusOpen         Status = "open"
	StatusAcknowledged Status = "acknowledged"
	StatusResolved     Status = "resolved"
)

// Statuses lists every status in lifecycle order.
var Statuses = []Status{StatusOpen, StatusAcknowledged, StatusResolved}

// Valid reports whether s is a known status.
func (s Status) Valid() bool {
	for _, k := range Statuses {
		if s == k {
			return true
		}
	}
	return false
}

// Action is what a person does to an alert.
type Action string

// Staff actions.
const (
	ActionAcknowledge Action = "acknowledge"
	ActionResolve     Action = "resolve"
)

// transitions is the whole state machine. The alerts_guard trigger allows
// exactly the same moves.
var transitions = map[Action]map[Status]Status{
	ActionAcknowledge: {StatusOpen: StatusAcknowledged},
	ActionResolve:     {StatusOpen: StatusResolved, StatusAcknowledged: StatusResolved},
}

// Next returns the status after applying a to an alert in from, or
// ErrInvalidTransition.
func Next(from Status, a Action) (Status, error) {
	to, ok := transitions[a][from]
	if !ok {
		return "", ErrInvalidTransition
	}
	return to, nil
}

// AllowedActions lists the actions that apply in s, in a stable order.
func AllowedActions(s Status) []Action {
	out := []Action{}
	for _, a := range []Action{ActionAcknowledge, ActionResolve} {
		if _, err := Next(s, a); err == nil {
			out = append(out, a)
		}
	}
	return out
}

// EventType names an entry of an alert's history.
type EventType string

// History entries. Opening is the alert row itself.
const (
	EventAcknowledged EventType = "acknowledged"
	EventResolved     EventType = "resolved"
	EventEscalated    EventType = "escalated"
)

// Alert is an alert row with the names people need to read it.
type Alert struct {
	ID                uuid.UUID
	OrgID             uuid.UUID
	ShipmentID        uuid.UUID
	ShipmentReference string
	AssignmentID      uuid.UUID
	DeviceID          uuid.UUID
	DeviceSerial      string
	RuleID            string
	Rule              string
	Direction         string // excursion_duration only
	EpisodeKey        string
	EpisodeStart      time.Time
	EpisodeEnd        time.Time
	LimitMs           *int64
	ObservedMs        *int64
	MKTCMilli         *int32
	EngineVersion     string

	Status          Status
	Version         int32
	EscalationLevel int16
	EscalatedAt     *time.Time
	AcknowledgedBy  *uuid.UUID
	AcknowledgedAt  *time.Time
	AckNote         string
	ResolvedBy      *uuid.UUID
	ResolvedAt      *time.Time
	ResolutionNote  string

	OpenedAt  time.Time
	UpdatedAt time.Time
}

// Event is one entry of an alert's append-only history.
type Event struct {
	ID      int64
	Type    EventType
	Version int32 // alert version after the entry
	Level   int16 // escalation level (escalated only)
	Actor   *uuid.UUID
	Note    string
	At      time.Time
}

// Detail is an alert with its history, oldest first.
type Detail struct {
	Alert
	Events []Event
}

// Cursor is a keyset position in the newest-first alert list.
type Cursor struct {
	OpenedAt time.Time
	ID       uuid.UUID
}

// Encode returns the opaque cursor string.
func (c Cursor) Encode() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(c.OpenedAt.UnixMicro(), 10) + "_" + c.ID.String()))
}

// DecodeCursor parses a cursor from Encode.
func DecodeCursor(s string) (Cursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Cursor{}, ErrInvalidCursor
	}
	ts, id, ok := strings.Cut(string(raw), "_")
	if !ok {
		return Cursor{}, ErrInvalidCursor
	}
	us, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || strconv.FormatInt(us, 10) != ts {
		return Cursor{}, ErrInvalidCursor
	}
	uid, err := uuid.Parse(id)
	if err != nil || uid.String() != id {
		return Cursor{}, ErrInvalidCursor
	}
	return Cursor{OpenedAt: time.UnixMicro(us).UTC(), ID: uid}, nil
}

// Page sizes of the alert list.
const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

// ListFilter selects alerts of one organization, newest first.
type ListFilter struct {
	OrgID      uuid.UUID
	Status     Status     // empty: any
	ShipmentID *uuid.UUID // nil: any
	After      *Cursor
	Limit      int
}

// Change is one staff action on one alert.
type Change struct {
	OrgID           uuid.UUID
	AlertID         uuid.UUID
	Action          Action
	ExpectedVersion int32
	Note            string
	By              uuid.UUID
	At              time.Time
}

// Store persists alerts. Every method filters by organization; alerts of
// another organization are not found.
type Store interface {
	List(ctx context.Context, f ListFilter) ([]Alert, error)
	Get(ctx context.Context, orgID, id uuid.UUID) (Detail, error) // ErrNotFound
	// Apply locks the alert, checks ExpectedVersion (ErrStaleVersion) and
	// the transition (ErrInvalidTransition), then writes the new status,
	// version + 1, one history entry and an outbox event in one
	// transaction.
	Apply(ctx context.Context, c Change) (Detail, error)
}

// Note limits. A resolution must say what was decided; an
// acknowledgment may say who is on it.
const (
	MaxAckNote        = 500
	MaxResolutionNote = 1000
)

// Input is the body of an acknowledge or resolve request.
type Input struct {
	Version int32
	Note    string
}

// Service applies the rules that do not need the database.
type Service struct {
	store Store
	now   func() time.Time
}

// NewService returns a service. now nil means time.Now.
func NewService(s Store, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{store: s, now: now}
}

// List returns one page of alerts.
func (s *Service) List(ctx context.Context, f ListFilter) ([]Alert, error) {
	if f.Status != "" && !f.Status.Valid() {
		return nil, &ValidationError{Fields: map[string]string{"status": "must be open, acknowledged or resolved"}}
	}
	if f.Limit <= 0 {
		f.Limit = DefaultPageSize
	}
	if f.Limit > MaxPageSize+1 {
		f.Limit = MaxPageSize + 1
	}
	return s.store.List(ctx, f)
}

// Get returns one alert with its history.
func (s *Service) Get(ctx context.Context, orgID, id uuid.UUID) (Detail, error) {
	return s.store.Get(ctx, orgID, id)
}

// Apply validates and performs a staff action.
func (s *Service) Apply(ctx context.Context, orgID, id, by uuid.UUID, a Action, in Input) (Detail, error) {
	fields := map[string]string{}
	if in.Version < 1 {
		fields["version"] = "must be the version you loaded"
	}
	note, msg := cleanNote(in.Note, a)
	if msg != "" {
		fields["note"] = msg
	}
	if len(fields) > 0 {
		return Detail{}, &ValidationError{Fields: fields}
	}
	return s.store.Apply(ctx, Change{
		OrgID: orgID, AlertID: id, Action: a, ExpectedVersion: in.Version, Note: note, By: by, At: s.now().UTC(),
	})
}

// cleanNote trims the note and checks it for the action: optional for an
// acknowledgment, required for a resolution, no control characters except
// line breaks and tabs.
func cleanNote(raw string, a Action) (string, string) {
	note := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	limit := MaxAckNote
	if a == ActionResolve {
		limit = MaxResolutionNote
		if note == "" {
			return "", "a resolution needs a note saying what was decided"
		}
	}
	if !utf8.ValidString(note) {
		return "", "must be valid UTF-8"
	}
	if utf8.RuneCountInString(note) > limit {
		return "", fmt.Sprintf("must be at most %d characters", limit)
	}
	for _, r := range note {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return "", "must not contain control characters"
		}
	}
	return note, ""
}
