package shipments

// Status is the shipment lifecycle state.
type Status string

// Shipment statuses. closed and canceled are final.
const (
	StatusPlanned   Status = "planned"
	StatusInTransit Status = "in_transit"
	StatusDelivered Status = "delivered"
	StatusClosed    Status = "closed"
	StatusCanceled  Status = "canceled"
)

// Statuses lists every status in lifecycle order.
var Statuses = []Status{StatusPlanned, StatusInTransit, StatusDelivered, StatusClosed, StatusCanceled}

// Valid reports whether s is a known status.
func (s Status) Valid() bool {
	for _, k := range Statuses {
		if s == k {
			return true
		}
	}
	return false
}

// Final reports whether no action applies any more.
func (s Status) Final() bool { return s == StatusClosed || s == StatusCanceled }

// Action moves a shipment from one status to the next.
type Action string

// Lifecycle actions. ActionCreate only appears in the event log.
const (
	ActionCreate  Action = "create"
	ActionStart   Action = "start"
	ActionDeliver Action = "deliver"
	ActionClose   Action = "close"
	ActionCancel  Action = "cancel"
)

// transitions is the whole state machine. The database trigger
// shipments_guard allows exactly the same moves.
var transitions = map[Action]struct{ from, to Status }{
	ActionStart:   {StatusPlanned, StatusInTransit},
	ActionDeliver: {StatusInTransit, StatusDelivered},
	ActionClose:   {StatusDelivered, StatusClosed},
	ActionCancel:  {StatusPlanned, StatusCanceled},
}

// Next returns the status after applying a to a shipment in from, or
// ErrInvalidTransition. Steps cannot be skipped and final states stay
// final.
func Next(from Status, a Action) (Status, error) {
	t, ok := transitions[a]
	if !ok || t.from != from {
		return "", ErrInvalidTransition
	}
	return t.to, nil
}

// AllowedActions lists the actions that apply to a shipment in s, in a
// stable order.
func AllowedActions(s Status) []Action {
	out := []Action{}
	for _, a := range []Action{ActionStart, ActionDeliver, ActionClose, ActionCancel} {
		if transitions[a].from == s {
			out = append(out, a)
		}
	}
	return out
}

// AcceptsAssignments reports whether devices may be assigned to a
// shipment in s: only before delivery.
func (s Status) AcceptsAssignments() bool { return s == StatusPlanned || s == StatusInTransit }
