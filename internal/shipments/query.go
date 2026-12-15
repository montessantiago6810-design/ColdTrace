package shipments

import (
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Query is the typed shipment filter behind the list page. Every field is
// optional and set fields are combined with AND. It is the only shape a
// natural-language request can be turned into: there is no free SQL, no
// sort order and no other column.
type Query struct {
	Status Status `json:"status,omitempty"`
	// Mode, Origin and Destination match any leg of the shipment. Sites
	// compare trimmed and case-insensitive.
	Mode        Mode   `json:"mode,omitempty"`
	Origin      string `json:"origin,omitempty"`
	Destination string `json:"destination,omitempty"`
	// PlannedFrom and PlannedTo are UTC dates (YYYY-MM-DD), both inclusive,
	// on the shipment's planned start.
	PlannedFrom string `json:"plannedFrom,omitempty"`
	PlannedTo   string `json:"plannedTo,omitempty"`
	// Alert keeps shipments with at least one alert of this rule kind (any
	// status), or of any rule with AlertAny.
	Alert string `json:"alert,omitempty"`
}

// AlertAny matches an alert of any rule.
const AlertAny = "any"

// AlertKinds are the accepted Alert values: AlertAny and the rule kinds of
// the rule engine (internal/rules).
var AlertKinds = []string{
	AlertAny, "threshold", "excursion_duration", "cumulative_duration", "data_gap", "mean_kinetic_temperature",
}

// QueryFields is the allowlist of filter fields, in display order. The
// query string uses the same names.
var QueryFields = []string{"status", "mode", "origin", "destination", "plannedFrom", "plannedTo", "alert"}

// Limits of a Query.
const (
	MaxSiteLength   = 120
	MaxPlannedRange = 366 // days, inclusive
	dateLayout      = time.DateOnly
)

// QueryFromValues reads the allowlisted fields of a query string; other
// keys are ignored here (the handler reads limit and cursor itself).
func QueryFromValues(v url.Values) Query {
	return Query{
		Status: Status(v.Get("status")), Mode: Mode(v.Get("mode")),
		Origin: v.Get("origin"), Destination: v.Get("destination"),
		PlannedFrom: v.Get("plannedFrom"), PlannedTo: v.Get("plannedTo"), Alert: v.Get("alert"),
	}
}

// Values encodes the set fields as a query string.
func (q Query) Values() url.Values {
	v := url.Values{}
	for _, f := range QueryFields {
		if s := q.Get(f); s != "" {
			v.Set(f, s)
		}
	}
	return v
}

// Get returns one field by its allowlisted name ("" when unset or unknown).
func (q Query) Get(field string) string {
	switch field {
	case "status":
		return string(q.Status)
	case "mode":
		return string(q.Mode)
	case "origin":
		return q.Origin
	case "destination":
		return q.Destination
	case "plannedFrom":
		return q.PlannedFrom
	case "plannedTo":
		return q.PlannedTo
	case "alert":
		return q.Alert
	}
	return ""
}

// Empty reports whether no field is set.
func (q Query) Empty() bool { return q == Query{} }

// Normalize trims the site names.
func (q Query) Normalize() Query {
	q.Origin = strings.TrimSpace(q.Origin)
	q.Destination = strings.TrimSpace(q.Destination)
	return q
}

// Validate checks every field and returns the invalid ones by name (nil
// when the query is valid). Call it on a normalized query.
func (q Query) Validate() map[string]string {
	bad := map[string]string{}
	if q.Status != "" && !q.Status.Valid() {
		bad["status"] = "unknown status"
	}
	switch q.Mode {
	case "", ModeRoad, ModeAir, ModeSea, ModeRail:
	default:
		bad["mode"] = "unknown mode"
	}
	for name, site := range map[string]string{"origin": q.Origin, "destination": q.Destination} {
		if msg := checkSite(site); msg != "" {
			bad[name] = msg
		}
	}
	from, fromOK := parseDate(q.PlannedFrom)
	to, toOK := parseDate(q.PlannedTo)
	if !fromOK {
		bad["plannedFrom"] = "must be a date (YYYY-MM-DD)"
	}
	if !toOK {
		bad["plannedTo"] = "must be a date (YYYY-MM-DD)"
	}
	if fromOK && toOK && from != nil && to != nil {
		switch days := int(to.Sub(*from)/(24*time.Hour)) + 1; {
		case days < 1:
			bad["plannedTo"] = "must not be before plannedFrom"
		case days > MaxPlannedRange:
			bad["plannedTo"] = "the date range must not exceed 366 days"
		}
	}
	if q.Alert != "" && !validAlert(q.Alert) {
		bad["alert"] = "unknown alert kind"
	}
	if len(bad) == 0 {
		return nil
	}
	return bad
}

// Apply copies a valid query into the list filter.
func (q Query) Apply(f *ListFilter) {
	f.Status, f.Mode, f.Origin, f.Destination, f.AlertRule = q.Status, q.Mode, q.Origin, q.Destination, q.Alert
	if from, ok := parseDate(q.PlannedFrom); ok && from != nil {
		f.PlannedFrom = from
	}
	if to, ok := parseDate(q.PlannedTo); ok && to != nil {
		end := to.AddDate(0, 0, 1)
		f.PlannedBefore = &end
	}
}

func checkSite(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > MaxSiteLength {
		return "must be at most 120 characters"
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return "must not contain control or format characters"
		}
	}
	return ""
}

// parseDate returns (nil, true) for "", the UTC midnight for a valid date,
// and ok=false otherwise.
func parseDate(s string) (*time.Time, bool) {
	if s == "" {
		return nil, true
	}
	t, err := time.Parse(dateLayout, s)
	if err != nil || t.Format(dateLayout) != s {
		return nil, false
	}
	return &t, true
}

func validAlert(s string) bool {
	for _, k := range AlertKinds {
		if s == k {
			return true
		}
	}
	return false
}
