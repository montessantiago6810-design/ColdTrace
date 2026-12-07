package shipments

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Resolution is how readings are returned: raw, or bucketed per device.
type Resolution string

// Resolutions. Auto picks one from the window length.
const (
	ResolutionAuto Resolution = "auto"
	ResolutionRaw  Resolution = "raw"
	Resolution1m   Resolution = "1m"
	Resolution15m  Resolution = "15m"
)

// Bucket returns the bucket width; 0 for raw.
func (r Resolution) Bucket() time.Duration {
	switch r {
	case Resolution1m:
		return time.Minute
	case Resolution15m:
		return 15 * time.Minute
	default:
		return 0
	}
}

// Readings bounds.
const (
	// MaxRawPoints is the most raw readings one response carries; more are
	// cut off and reported as truncated.
	MaxRawPoints = 10000
	// MaxBuckets is the most buckets per device a window may need.
	MaxBuckets = 10000
	// MaxReadingsWindow bounds the requested window.
	MaxReadingsWindow = MaxShipmentSpan + 7*24*time.Hour
)

// AutoResolution picks raw for up to 6 hours, 1-minute buckets for up to 7
// days and 15-minute buckets beyond.
func AutoResolution(window time.Duration) Resolution {
	switch {
	case window <= 6*time.Hour:
		return ResolutionRaw
	case window <= 7*24*time.Hour:
		return Resolution1m
	default:
		return Resolution15m
	}
}

// ReadingsParams selects readings of one shipment.
type ReadingsParams struct {
	OrgID      uuid.UUID
	ShipmentID uuid.UUID
	From       time.Time
	To         time.Time
	// Bucket is 0 for raw readings, else the bucket width; buckets start
	// at multiples of the width since 2000-01-01 UTC (date_bin).
	Bucket  time.Duration
	MaxRows int
}

// ReadingPoint is one raw reading (N = 1) or one bucket of a device.
type ReadingPoint struct {
	DeviceID uuid.UUID
	At       time.Time
	MinMilli int32
	MaxMilli int32
	AvgMilli int32
	N        int32
	// DoorOpen counts readings with the door open.
	DoorOpen int32
}

// Series is the points of one device, oldest first.
type Series struct {
	DeviceID     uuid.UUID
	DeviceSerial string
	DeviceName   string
	Points       []ReadingPoint
}

// ReadingsQuery is a readings request. Empty From/To default to the
// shipment's assigned span (To capped at now).
type ReadingsQuery struct {
	Resolution string
	From       string
	To         string
}

// ShipmentReadings is the answer: limits to draw, window and series.
type ShipmentReadings struct {
	Shipment   Shipment
	Limits     Limits
	Resolution Resolution
	From       time.Time
	To         time.Time
	Truncated  bool
	Series     []Series
}

// Readings returns the readings attached to a shipment through its
// assignments, at the requested resolution.
func (s *Service) Readings(ctx context.Context, orgID, shipmentID uuid.UUID, q ReadingsQuery) (ShipmentReadings, error) {
	fields := map[string]string{}
	res := Resolution(strings.TrimSpace(q.Resolution))
	switch res {
	case "":
		res = ResolutionAuto
	case ResolutionAuto, ResolutionRaw, Resolution1m, Resolution15m:
	default:
		fields["resolution"] = "must be auto, raw, 1m or 15m"
	}
	var from, to time.Time
	var err error
	if v := strings.TrimSpace(q.From); v != "" {
		if from, err = parseTime(v); err != nil {
			fields["from"] = "must be an RFC 3339 time with an offset"
		}
	}
	if v := strings.TrimSpace(q.To); v != "" {
		if to, err = parseTime(v); err != nil {
			fields["to"] = "must be an RFC 3339 time with an offset"
		}
	}
	if len(fields) > 0 {
		return ShipmentReadings{}, &ValidationError{Fields: fields}
	}

	d, err := s.store.GetShipment(ctx, orgID, shipmentID)
	if err != nil {
		return ShipmentReadings{}, err
	}
	out := ShipmentReadings{Shipment: d.Shipment, Limits: d.Profile.Version.Limits, Series: []Series{}}

	// Default window: from the first active assignment start to the last
	// end, never past now (nothing can be measured in the future).
	now := s.Now()
	active := []Assignment{}
	for _, a := range d.Assignments {
		if a.Status == AssignmentActive {
			active = append(active, a)
		}
	}
	if from.IsZero() {
		from = d.Shipment.PlannedStart
		if len(active) > 0 {
			from = active[0].From
			for _, a := range active {
				if a.From.Before(from) {
					from = a.From
				}
			}
		}
	}
	if to.IsZero() {
		to = now
		if len(active) > 0 {
			var last time.Time
			open := false
			for _, a := range active {
				if a.To == nil {
					open = true
				} else if a.To.After(last) {
					last = *a.To
				}
			}
			if !open && last.Before(now) {
				to = last
			}
		}
		if !to.After(from) {
			to = from.Add(time.Minute)
		}
	}
	switch {
	case !to.After(from):
		fields["to"] = "must be after from"
	case to.Sub(from) > MaxReadingsWindow:
		fields["to"] = "the window may span at most 97 days"
	}
	if res == ResolutionAuto {
		res = AutoResolution(to.Sub(from))
	}
	if b := res.Bucket(); b > 0 && len(fields) == 0 && to.Sub(from)/b > MaxBuckets {
		fields["resolution"] = "too many buckets for this window: use 15m or a shorter window"
	}
	if len(fields) > 0 {
		return ShipmentReadings{}, &ValidationError{Fields: fields}
	}
	out.Resolution, out.From, out.To = res, from, to
	if len(active) == 0 {
		return out, nil
	}

	maxRows := MaxRawPoints + 1
	if b := res.Bucket(); b > 0 {
		maxRows = len(active) * (MaxBuckets + 2)
	}
	points, err := s.store.ShipmentReadings(ctx, ReadingsParams{
		OrgID: orgID, ShipmentID: shipmentID, From: from, To: to, Bucket: res.Bucket(), MaxRows: maxRows,
	})
	if err != nil {
		return ShipmentReadings{}, err
	}
	if res == ResolutionRaw && len(points) > MaxRawPoints {
		points, out.Truncated = points[:MaxRawPoints], true
	}
	out.Series = groupSeries(active, points)
	return out, nil
}

// groupSeries splits points (ordered by device, then time) into one series
// per assigned device, in assignment order.
func groupSeries(active []Assignment, points []ReadingPoint) []Series {
	out := []Series{}
	index := map[uuid.UUID]int{}
	for _, a := range active {
		if _, ok := index[a.DeviceID]; ok {
			continue
		}
		index[a.DeviceID] = len(out)
		out = append(out, Series{DeviceID: a.DeviceID, DeviceSerial: a.DeviceSerial, DeviceName: a.DeviceName, Points: []ReadingPoint{}})
	}
	for _, p := range points {
		if i, ok := index[p.DeviceID]; ok {
			out[i].Points = append(out[i].Points, p)
		}
	}
	return out
}
