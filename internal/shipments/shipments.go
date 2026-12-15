package shipments

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Errors returned by Service and Store.
var (
	ErrNotFound          = errors.New("shipments: not found")
	ErrProfileNotFound   = errors.New("shipments: profile not found")
	ErrDuplicateCode     = errors.New("shipments: profile code already used in this organization")
	ErrDuplicateRef      = errors.New("shipments: reference already used in this organization")
	ErrStaleVersion      = errors.New("shipments: changed by someone else")
	ErrUnchanged         = errors.New("shipments: new version has the same limits")
	ErrInvalidTransition = errors.New("shipments: action not allowed in the current status")
	ErrInvalidCursor     = errors.New("shipments: invalid cursor")
)

// ValidationError lists invalid input fields.
type ValidationError struct{ Fields map[string]string }

func (e *ValidationError) Error() string {
	return fmt.Sprintf("shipments: invalid fields %v", e.Fields)
}

// Mode is how a leg travels.
type Mode string

// Leg modes.
const (
	ModeRoad Mode = "road"
	ModeAir  Mode = "air"
	ModeSea  Mode = "sea"
	ModeRail Mode = "rail"
)

// Leg is one planned hop between two sites.
type Leg struct {
	Seq              int16
	Origin           string
	Destination      string
	Mode             Mode
	PlannedDeparture time.Time
	PlannedArrival   time.Time
}

// Shipment is a shipment row.
type Shipment struct {
	ID             uuid.UUID
	OrgID          uuid.UUID
	Reference      string
	ProfileID      uuid.UUID
	ProfileVersion int32
	Status         Status
	PlannedStart   time.Time
	PlannedEnd     time.Time
	ActualStart    *time.Time
	ActualEnd      *time.Time
	ClosedAt       *time.Time
	CanceledAt     *time.Time
	CancelReason   string
	Version        int32
	CreatedAt      time.Time
	CreatedBy      uuid.UUID
	UpdatedAt      time.Time
}

// Event is one entry of the append-only lifecycle log.
type Event struct {
	Version int32
	Action  Action
	From    Status // empty for create
	To      Status
	Reason  string
	At      time.Time
	Actor   uuid.UUID
}

// ProfileSnapshot is the pinned profile version of a shipment.
type ProfileSnapshot struct {
	Code    string
	Name    string
	Version ProfileVersion
	// LatestVersion is the profile's newest version now, so a client can
	// show that the shipment runs on older limits.
	LatestVersion int32
}

// Detail is a shipment with its profile snapshot, legs, history and
// device assignments (ordered by start).
type Detail struct {
	Shipment    Shipment
	Profile     ProfileSnapshot
	Legs        []Leg
	Events      []Event
	Assignments []Assignment
}

// LegInput is one leg as sent by a client. Times are RFC 3339.
type LegInput struct {
	Origin           string
	Destination      string
	Mode             string
	PlannedDeparture string
	PlannedArrival   string
}

// NewShipment is the input to Service.CreateShipment.
type NewShipment struct {
	Reference string
	ProfileID string
	Legs      []LegInput
}

// CreateShipmentParams is what the store inserts. The store pins the
// profile's latest version inside its transaction.
type CreateShipmentParams struct {
	OrgID        uuid.UUID
	Reference    string
	ProfileID    uuid.UUID
	PlannedStart time.Time
	PlannedEnd   time.Time
	Legs         []Leg
	CreatedBy    uuid.UUID
	At           time.Time
}

// TransitionParams is a lifecycle change as the store applies it.
type TransitionParams struct {
	OrgID           uuid.UUID
	ID              uuid.UUID
	ExpectedVersion int32
	Action          Action
	Reason          string
	By              uuid.UUID
	At              time.Time
}

// Cursor is a keyset position in the newest-first shipment list.
type Cursor struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

// Encode returns the opaque cursor string.
func (c Cursor) Encode() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(c.CreatedAt.UnixMicro(), 10) + "_" + c.ID.String()))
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
	if err != nil {
		return Cursor{}, ErrInvalidCursor
	}
	uid, err := uuid.Parse(id)
	if err != nil || uid.String() != id {
		return Cursor{}, ErrInvalidCursor
	}
	return Cursor{CreatedAt: time.UnixMicro(us).UTC(), ID: uid}, nil
}

// ListFilter selects shipments of one organization, newest first.
type ListFilter struct {
	OrgID  uuid.UUID
	Status Status // empty: any
	// The fields below come from a Query (see Query.Apply); empty or nil
	// means no condition.
	Mode          Mode
	Origin        string
	Destination   string
	PlannedFrom   *time.Time // planned start ≥ PlannedFrom
	PlannedBefore *time.Time // planned start < PlannedBefore
	AlertRule     string     // AlertAny or a rule kind
	After         *Cursor
	Limit         int
}

// Store persists profiles and shipments. Every method filters by the
// organization; rows of another organization are not found.
type Store interface {
	CreateProfile(ctx context.Context, p CreateProfileParams) (ProfileDetail, error) // ErrDuplicateCode
	// AddProfileVersion appends version BaseVersion+1 under a lock on the
	// profile: ErrNotFound, ErrStaleVersion if BaseVersion is not the
	// latest, ErrUnchanged if the limits equal the latest ones.
	AddProfileVersion(ctx context.Context, p AddVersionParams) (ProfileDetail, error)
	ListProfiles(ctx context.Context, orgID uuid.UUID, limit int) ([]Profile, error)
	GetProfile(ctx context.Context, orgID, id uuid.UUID) (ProfileDetail, error) // ErrNotFound

	// CreateShipment pins the profile's latest version and writes the
	// shipment, its legs and its create event in one transaction:
	// ErrProfileNotFound, ErrDuplicateRef.
	CreateShipment(ctx context.Context, p CreateShipmentParams) (Detail, error)
	ListShipments(ctx context.Context, f ListFilter) ([]Shipment, error)
	GetShipment(ctx context.Context, orgID, id uuid.UUID) (Detail, error) // ErrNotFound
	// Transition locks the shipment and applies the action: ErrNotFound,
	// ErrStaleVersion if ExpectedVersion is not current (checked first),
	// ErrInvalidTransition. Deliver and cancel end every assignment still
	// open at that moment (EndAt) in the same transaction.
	Transition(ctx context.Context, p TransitionParams) (Detail, error)

	AssignmentStore
}

// Service validates input and applies the lifecycle rules.
type Service struct {
	store Store
	now   func() time.Time
}

// NewService builds a Service. now may be nil (time.Now).
func NewService(store Store, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{store: store, now: now}
}

// Now returns the service clock in UTC, truncated to microseconds (the
// database precision).
func (s *Service) Now() time.Time { return s.now().UTC().Truncate(time.Microsecond) }

// List bounds.
const (
	MaxProfiles      = 200
	DefaultPageSize  = 50
	MaxPageSize      = 200
	MaxLegs          = 10
	MaxReason        = 500
	MaxShipmentSpan  = 90 * 24 * time.Hour
	MaxPlannedAhead  = 366 * 24 * time.Hour
	MaxSiteNameRunes = 120
)

// CreateProfile stores a profile and its version 1.
func (s *Service) CreateProfile(ctx context.Context, orgID, by uuid.UUID, in NewProfile) (ProfileDetail, error) {
	p, err := validateProfile(orgID, by, in)
	if err != nil {
		return ProfileDetail{}, err
	}
	return s.store.CreateProfile(ctx, p)
}

// AddProfileVersion appends new limits. Shipments already created keep
// the version they pinned.
func (s *Service) AddProfileVersion(ctx context.Context, orgID, profileID, by uuid.UUID, in NewVersion) (ProfileDetail, error) {
	p, err := validateVersion(orgID, profileID, by, in)
	if err != nil {
		return ProfileDetail{}, err
	}
	return s.store.AddProfileVersion(ctx, p)
}

// ListProfiles returns the organization's profiles ordered by code.
func (s *Service) ListProfiles(ctx context.Context, orgID uuid.UUID) ([]Profile, error) {
	return s.store.ListProfiles(ctx, orgID, MaxProfiles)
}

// GetProfile returns a profile with all its versions.
func (s *Service) GetProfile(ctx context.Context, orgID, id uuid.UUID) (ProfileDetail, error) {
	return s.store.GetProfile(ctx, orgID, id)
}

var referenceRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,63}$`)

// CreateShipment validates the route and stores a planned shipment.
func (s *Service) CreateShipment(ctx context.Context, orgID, by uuid.UUID, in NewShipment) (Detail, error) {
	p, err := s.validateShipment(orgID, by, in)
	if err != nil {
		return Detail{}, err
	}
	d, err := s.store.CreateShipment(ctx, p)
	if errors.Is(err, ErrProfileNotFound) {
		return Detail{}, &ValidationError{Fields: map[string]string{"profileId": "no such profile in this organization"}}
	}
	return d, err
}

func (s *Service) validateShipment(orgID, by uuid.UUID, in NewShipment) (CreateShipmentParams, error) {
	fields := map[string]string{}
	p := CreateShipmentParams{OrgID: orgID, CreatedBy: by, At: s.Now()}

	p.Reference = strings.TrimSpace(in.Reference)
	if !referenceRe.MatchString(p.Reference) {
		fields["reference"] = "1–64 letters, digits, '.', '_', '-' or '/', starting with a letter or digit"
	}
	id, err := uuid.Parse(in.ProfileID)
	if err != nil {
		fields["profileId"] = "must be a profile id"
	}
	p.ProfileID = id

	switch n := len(in.Legs); {
	case n == 0:
		fields["legs"] = "at least one leg"
	case n > MaxLegs:
		fields["legs"] = "at most 10 legs"
	default:
		p.Legs = validateLegs(in.Legs, fields)
	}
	if len(fields) == 0 {
		p.PlannedStart = p.Legs[0].PlannedDeparture
		p.PlannedEnd = p.Legs[len(p.Legs)-1].PlannedArrival
		switch {
		case p.PlannedEnd.Sub(p.PlannedStart) > MaxShipmentSpan:
			fields["legs"] = "the route may span at most 90 days"
		case p.PlannedStart.After(p.At.Add(MaxPlannedAhead)):
			fields["legs[0].plannedDeparture"] = "must be within a year"
		}
	}
	if len(fields) > 0 {
		return CreateShipmentParams{}, &ValidationError{Fields: fields}
	}
	return p, nil
}

func validateLegs(in []LegInput, fields map[string]string) []Leg {
	legs := make([]Leg, len(in))
	for i, li := range in {
		key := func(f string) string { return fmt.Sprintf("legs[%d].%s", i, f) }
		l := Leg{Seq: int16(i + 1)} //nolint:gosec // at most MaxLegs
		l.Origin = strings.TrimSpace(li.Origin)
		l.Destination = strings.TrimSpace(li.Destination)
		for f, v := range map[string]string{"origin": l.Origin, "destination": l.Destination} {
			if n := len([]rune(v)); n < 1 || n > MaxSiteNameRunes {
				fields[key(f)] = "1–120 characters"
			}
		}
		if l.Origin != "" && l.Origin == l.Destination {
			fields[key("destination")] = "must differ from the origin"
		}
		switch Mode(li.Mode) {
		case ModeRoad, ModeAir, ModeSea, ModeRail:
			l.Mode = Mode(li.Mode)
		default:
			fields[key("mode")] = "must be road, air, sea or rail"
		}
		dep, depErr := parseTime(li.PlannedDeparture)
		arr, arrErr := parseTime(li.PlannedArrival)
		if depErr != nil {
			fields[key("plannedDeparture")] = "must be an RFC 3339 time with an offset"
		}
		if arrErr != nil {
			fields[key("plannedArrival")] = "must be an RFC 3339 time with an offset"
		}
		if depErr == nil && arrErr == nil && !arr.After(dep) {
			fields[key("plannedArrival")] = "must be after the departure"
		}
		l.PlannedDeparture, l.PlannedArrival = dep, arr
		if i > 0 {
			prev := legs[i-1]
			if prev.Destination != "" && l.Origin != "" && l.Origin != prev.Destination {
				fields[key("origin")] = "must be the previous leg's destination"
			}
			if depErr == nil && !prev.PlannedArrival.IsZero() && dep.Before(prev.PlannedArrival) {
				fields[key("plannedDeparture")] = "must not be before the previous leg arrives"
			}
		}
		legs[i] = l
	}
	return legs
}

func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC().Truncate(time.Microsecond), nil
}

// ListShipments returns one page, newest first.
func (s *Service) ListShipments(ctx context.Context, f ListFilter) ([]Shipment, error) {
	q := Query{Status: f.Status, Mode: f.Mode, Origin: f.Origin, Destination: f.Destination, Alert: f.AlertRule}
	if bad := q.Validate(); bad != nil {
		return nil, &ValidationError{Fields: bad}
	}
	if f.PlannedFrom != nil && f.PlannedBefore != nil && !f.PlannedBefore.After(*f.PlannedFrom) {
		return nil, &ValidationError{Fields: map[string]string{"plannedTo": "must not be before plannedFrom"}}
	}
	if f.Limit <= 0 {
		f.Limit = DefaultPageSize
	}
	f.Limit = min(f.Limit, MaxPageSize)
	return s.store.ListShipments(ctx, f)
}

// GetShipment returns a shipment with its snapshot, legs and history.
func (s *Service) GetShipment(ctx context.Context, orgID, id uuid.UUID) (Detail, error) {
	return s.store.GetShipment(ctx, orgID, id)
}

// TransitionInput is a lifecycle request. Version is the shipment version
// the caller saw.
type TransitionInput struct {
	Version int32
	Reason  string
}

// Transition applies a lifecycle action at the server clock.
func (s *Service) Transition(ctx context.Context, orgID, id, by uuid.UUID, a Action, in TransitionInput) (Detail, error) {
	if _, ok := transitions[a]; !ok {
		return Detail{}, ErrInvalidTransition
	}
	fields := map[string]string{}
	if in.Version < 1 {
		fields["version"] = "required: the shipment version you saw"
	}
	reason := strings.TrimSpace(in.Reason)
	switch n := len([]rune(reason)); {
	case n > MaxReason:
		fields["reason"] = "at most 500 characters"
	case n == 0 && a == ActionCancel:
		fields["reason"] = "say why the shipment is canceled"
	}
	if len(fields) > 0 {
		return Detail{}, &ValidationError{Fields: fields}
	}
	return s.store.Transition(ctx, TransitionParams{
		OrgID: orgID, ID: id, ExpectedVersion: in.Version, Action: a, Reason: reason, By: by, At: s.Now(),
	})
}
