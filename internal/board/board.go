// Package board orders the dispatcher board: every shipment that is not
// closed or canceled, most urgent first, with a freshness badge for its
// sensor data.
//
// Ordering is a pure function of the rows and the clock (Rank), so it can
// be tested and documented without a database. The rows come from
// store.BoardStore.
package board

import (
	"cmp"
	"slices"
	"time"

	"github.com/google/uuid"
)

// Row is what the board knows about one shipment.
type Row struct {
	ShipmentID   uuid.UUID
	Reference    string
	Status       string // planned, in_transit or delivered
	ProfileCode  string
	ProfileName  string
	PlannedStart time.Time
	PlannedEnd   time.Time
	ActualStart  *time.Time

	// OpenAlerts are alerts nobody acknowledged yet; MaxEscalation is the
	// highest escalation level among them and OldestOpenAlertAt the
	// opening time of the oldest.
	OpenAlerts         int
	AcknowledgedAlerts int
	MaxEscalation      int16
	OldestOpenAlertAt  *time.Time

	// ActiveSensors counts sensors assigned right now; LastReadingAt and
	// LastTempCMilli are the newest reading among them.
	ActiveSensors  int
	LastReadingAt  *time.Time
	LastTempCMilli *int32

	Cases int
}

// Freshness says how recent the newest sensor reading is.
type Freshness string

// Freshness badges.
const (
	FreshnessFresh    Freshness = "fresh"
	FreshnessDelayed  Freshness = "delayed"
	FreshnessStale    Freshness = "stale"
	FreshnessNoData   Freshness = "no_data"
	FreshnessNoSensor Freshness = "no_sensor"
)

// Reason explains why a shipment sits where it does.
type Reason string

// Reasons, in the order they are listed on a card.
const (
	ReasonEscalatedAlert    Reason = "escalated_alert"
	ReasonOpenAlert         Reason = "open_alert"
	ReasonStaleData         Reason = "stale_data"
	ReasonNoData            Reason = "no_data"
	ReasonNoSensor          Reason = "no_sensor"
	ReasonAcknowledgedAlert Reason = "acknowledged_alert"
	ReasonDelayedData       Reason = "delayed_data"
	ReasonAwaitingClose     Reason = "awaiting_close"
)

// Tier is the urgency group; lower tiers come first.
type Tier int

// Tiers. The board is sorted by tier, then within a tier by the oldest
// unacknowledged alert, the oldest data and the planned end.
const (
	TierEscalated     Tier = iota // an unacknowledged alert was escalated
	TierOpenAlert                 // an alert nobody acknowledged
	TierBlind                     // in transit without current data (stale, none, no sensor)
	TierAcknowledged              // alerts someone is working on
	TierDelayed                   // in transit, data late but not stale
	TierInTransit                 // in transit, nothing wrong
	TierAwaitingClose             // delivered, waiting for QA to close
	TierPlanned                   // not started
)

// Policy sets the freshness thresholds.
type Policy struct {
	// FreshWithin: a newest reading at most this old is fresh.
	FreshWithin time.Duration
	// StaleAfter: older than this is stale; in between is delayed.
	StaleAfter time.Duration
}

// DefaultPolicy suits sensors reporting every minute: three missed
// readings is late, fifteen minutes is stale (the default gap threshold).
var DefaultPolicy = Policy{FreshWithin: 3 * time.Minute, StaleAfter: 15 * time.Minute}

// Entry is a ranked board row.
type Entry struct {
	Row
	Freshness Freshness
	// DataAge is now minus LastReadingAt (nil without readings).
	DataAge *time.Duration
	Tier    Tier
	Reasons []Reason
}

// FreshnessOf classifies a row's newest reading at now.
func (p Policy) FreshnessOf(r Row, now time.Time) (Freshness, *time.Duration) {
	if r.ActiveSensors == 0 {
		return FreshnessNoSensor, nil
	}
	if r.LastReadingAt == nil {
		return FreshnessNoData, nil
	}
	age := max(now.Sub(*r.LastReadingAt), 0)
	switch {
	case age <= p.FreshWithin:
		return FreshnessFresh, &age
	case age <= p.StaleAfter:
		return FreshnessDelayed, &age
	default:
		return FreshnessStale, &age
	}
}

// Classify returns the tier and reasons of one row.
func (p Policy) Classify(r Row, now time.Time) Entry {
	e := Entry{Row: r, Reasons: []Reason{}}
	e.Freshness, e.DataAge = p.FreshnessOf(r, now)
	inTransit := r.Status == "in_transit"

	if r.OpenAlerts > 0 && r.MaxEscalation > 0 {
		e.Reasons = append(e.Reasons, ReasonEscalatedAlert)
	} else if r.OpenAlerts > 0 {
		e.Reasons = append(e.Reasons, ReasonOpenAlert)
	}
	if inTransit {
		switch e.Freshness {
		case FreshnessStale:
			e.Reasons = append(e.Reasons, ReasonStaleData)
		case FreshnessNoData:
			e.Reasons = append(e.Reasons, ReasonNoData)
		case FreshnessNoSensor:
			e.Reasons = append(e.Reasons, ReasonNoSensor)
		}
	}
	if r.AcknowledgedAlerts > 0 {
		e.Reasons = append(e.Reasons, ReasonAcknowledgedAlert)
	}
	if inTransit && e.Freshness == FreshnessDelayed {
		e.Reasons = append(e.Reasons, ReasonDelayedData)
	}
	if r.Status == "delivered" {
		e.Reasons = append(e.Reasons, ReasonAwaitingClose)
	}

	blind := inTransit && (e.Freshness == FreshnessStale || e.Freshness == FreshnessNoData || e.Freshness == FreshnessNoSensor)
	switch {
	case r.OpenAlerts > 0 && r.MaxEscalation > 0:
		e.Tier = TierEscalated
	case r.OpenAlerts > 0:
		e.Tier = TierOpenAlert
	case blind:
		e.Tier = TierBlind
	case r.AcknowledgedAlerts > 0:
		e.Tier = TierAcknowledged
	case inTransit && e.Freshness == FreshnessDelayed:
		e.Tier = TierDelayed
	case inTransit:
		e.Tier = TierInTransit
	case r.Status == "delivered":
		e.Tier = TierAwaitingClose
	default:
		e.Tier = TierPlanned
	}
	return e
}

// Rank classifies rows and sorts them most urgent first. Within a tier:
// higher escalation, then the oldest unacknowledged alert, then the oldest
// newest reading (blind shipments without readings first), then the
// earliest planned end, then reference and ID so the order is total.
func (p Policy) Rank(rows []Row, now time.Time) []Entry {
	out := make([]Entry, len(rows))
	for i, r := range rows {
		out[i] = p.Classify(r, now)
	}
	slices.SortStableFunc(out, func(a, b Entry) int {
		return cmp.Or(
			cmp.Compare(a.Tier, b.Tier),
			cmp.Compare(b.MaxEscalation, a.MaxEscalation),
			compareOldestFirst(a.OldestOpenAlertAt, b.OldestOpenAlertAt),
			compareOldestFirst(a.LastReadingAt, b.LastReadingAt),
			a.PlannedEnd.Compare(b.PlannedEnd),
			cmp.Compare(a.Reference, b.Reference),
			cmp.Compare(a.ShipmentID.String(), b.ShipmentID.String()),
		)
	})
	return out
}

// compareOldestFirst orders older times first. A missing time sorts
// before any time: for readings that means "never heard from", which is
// the worst case; alert times are only compared within tiers where both
// rows have open alerts or neither has.
func compareOldestFirst(a, b *time.Time) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return -1
	case b == nil:
		return 1
	}
	return a.Compare(*b)
}
