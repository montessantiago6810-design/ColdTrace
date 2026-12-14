// Package pipeline judges the health of one organization's data pipeline
// from the figures store.PipelineStore reads: how late live readings
// arrive, what the ingest writers dropped, whether the evaluator keeps up,
// whether notifications are delivered (job queue and outbox) and which
// sensors on moving shipments went quiet.
//
// Everything here is pure, so the thresholds can be tested on their own;
// docs/operations/pipeline-health.md explains each check.
package pipeline

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Health is what the store reports for one organization at GeneratedAt.
type Health struct {
	GeneratedAt time.Time
	Ingest      Ingest
	Evaluator   Evaluator
	Jobs        Jobs
	Outbox      Outbox
	Devices     Devices
}

// Ingest covers the readings of the sensors watched right now (assigned to
// a shipment in transit) and the writers' counters.
type Ingest struct {
	// LastReceivedAt is the newest receive time of a watched sensor's
	// reading measured in the last day.
	LastReceivedAt *time.Time
	// LiveReadings were measured in the last LiveWindow and arrived over
	// MQTT; LagP50/LagP95 are their receive minus measure times.
	LiveReadings int64
	LagP50       *time.Duration
	LagP95       *time.Duration
	// Hours are the ingest counters of the last 24 hours, oldest first
	// (only hours with traffic).
	Hours []HourCounts
}

// HourCounts is one row of ingest_counters.
type HourCounts struct {
	Hour                                    time.Time
	Received, Inserted, Duplicates, Dropped int64
}

// Totals adds up the hours.
func (in Ingest) Totals() HourCounts {
	var t HourCounts
	for _, h := range in.Hours {
		t.Received += h.Received
		t.Inserted += h.Inserted
		t.Duplicates += h.Duplicates
		t.Dropped += h.Dropped
	}
	return t
}

// Evaluator covers the assignments followed live (active, of a shipment
// in transit or delivered, not finalized).
type Evaluator struct {
	Live int
	// OldestCheckAt is the least recent evaluator visit among them (nil:
	// none was visited yet, or there are none).
	OldestCheckAt *time.Time
	// NeverChecked counts live assignments the evaluator has not visited.
	NeverChecked int
	// MaxWatermarkLag is the largest now − watermark (by design at least
	// the allowed lateness).
	MaxWatermarkLag *time.Duration
}

// Jobs counts the organization's jobs by state.
type Jobs struct {
	Queued, Retrying, Running, Dead int
	// OldestDueAt is the earliest run_after of a queued job.
	OldestDueAt *time.Time
	// RecentDead lists the newest dead jobs (at most MaxDeadListed).
	RecentDead []DeadJob
}

// MaxDeadListed bounds Jobs.RecentDead.
const MaxDeadListed = 20

// DeadJob is one dead-lettered job.
type DeadJob struct {
	ID         int64
	Kind       string
	Attempts   int
	LastError  string
	CreatedAt  time.Time
	FinishedAt time.Time
	// Event is the outbox event type a notify job carries ("" otherwise).
	Event string
}

// Outbox counts events not yet moved into jobs.
type Outbox struct {
	Pending  int
	OldestAt *time.Time
}

// Devices are the sensors watched right now.
type Devices struct {
	Watched int
	// Stale went quiet for longer than the policy allows (at most
	// MaxStaleListed listed, StaleCount counts all).
	Stale      []StaleDevice
	StaleCount int
}

// MaxStaleListed bounds Devices.Stale.
const MaxStaleListed = 50

// StaleDevice is a watched sensor without recent readings.
type StaleDevice struct {
	DeviceID          uuid.UUID
	Serial            string
	ShipmentID        uuid.UUID
	ShipmentReference string
	// LastReadingAt is the newest measure time (nil: never reported).
	LastReadingAt *time.Time
}

// Policy holds the thresholds.
type Policy struct {
	// LiveWindow is how far back live readings are looked at (15 min).
	LiveWindow time.Duration
	// StaleAfter: a watched sensor without a reading measured this
	// recently is stale (15 min, the board's stale threshold).
	StaleAfter time.Duration
	// IngestLagWarn / IngestLagCritical apply to the p95 lag (2 / 10 min).
	IngestLagWarn, IngestLagCritical time.Duration
	// EvaluatorWarn / EvaluatorCritical apply to the time since the
	// evaluator last visited a live assignment (1 / 5 min).
	EvaluatorWarn, EvaluatorCritical time.Duration
	// DeliveryWarn / DeliveryCritical apply to the oldest outbox event or
	// due job still waiting (2 / 10 min).
	DeliveryWarn, DeliveryCritical time.Duration
}

// DefaultPolicy is used by the API.
var DefaultPolicy = Policy{
	LiveWindow:        15 * time.Minute,
	StaleAfter:        15 * time.Minute,
	IngestLagWarn:     2 * time.Minute,
	IngestLagCritical: 10 * time.Minute,
	EvaluatorWarn:     time.Minute,
	EvaluatorCritical: 5 * time.Minute,
	DeliveryWarn:      2 * time.Minute,
	DeliveryCritical:  10 * time.Minute,
}

// Status of a check, ordered by severity.
type Status string

// Statuses.
const (
	StatusOK       Status = "ok"
	StatusIdle     Status = "idle"
	StatusWarning  Status = "warning"
	StatusCritical Status = "critical"
)

func (s Status) rank() int {
	switch s {
	case StatusCritical:
		return 3
	case StatusWarning:
		return 2
	case StatusOK:
		return 1
	}
	return 0
}

// Check is one judged aspect.
type Check struct {
	ID      string `json:"id"`
	Status  Status `json:"status"`
	Message string `json:"message"`
}

// Check identifiers, in the order Assess returns them.
const (
	CheckIngestLag    = "ingest_lag"
	CheckDropped      = "dropped_readings"
	CheckEvaluator    = "evaluator"
	CheckDelivery     = "notification_delivery"
	CheckDeadJobs     = "dead_jobs"
	CheckStaleSensors = "stale_sensors"
)

// Assess judges h. Overall is the worst check; idle (nothing to judge)
// only when every check is idle.
func (p Policy) Assess(h Health) (overall Status, checks []Check) {
	now := h.GeneratedAt
	checks = []Check{
		p.ingestLag(h.Ingest),
		dropped(h.Ingest),
		p.evaluator(h.Evaluator, now),
		p.delivery(h.Jobs, h.Outbox, now),
		deadJobs(h.Jobs),
		staleSensors(h.Devices, p.StaleAfter),
	}
	overall = StatusIdle
	for _, c := range checks {
		if c.Status.rank() > overall.rank() {
			overall = c.Status
		}
	}
	return overall, checks
}

func level(v, warn, crit time.Duration) Status {
	switch {
	case v > crit:
		return StatusCritical
	case v > warn:
		return StatusWarning
	}
	return StatusOK
}

func (p Policy) ingestLag(in Ingest) Check {
	c := Check{ID: CheckIngestLag}
	if in.LagP95 == nil || in.LiveReadings == 0 {
		c.Status, c.Message = StatusIdle, "No live readings in the last "+Human(p.LiveWindow)+"."
		return c
	}
	c.Status = level(*in.LagP95, p.IngestLagWarn, p.IngestLagCritical)
	c.Message = fmt.Sprintf("95%% of %d live readings arrived within %s of being measured.", in.LiveReadings, Human(*in.LagP95))
	return c
}

func dropped(in Ingest) Check {
	c := Check{ID: CheckDropped}
	t := in.Totals()
	switch {
	case t.Received == 0:
		c.Status, c.Message = StatusIdle, "No readings received in the last 24 hours."
	case t.Dropped > 0:
		c.Status = StatusWarning
		c.Message = fmt.Sprintf("%d of %d readings in the last 24 hours came from unknown or revoked devices and were dropped.", t.Dropped, t.Received)
	default:
		c.Status = StatusOK
		c.Message = fmt.Sprintf("All %d readings of the last 24 hours came from registered devices (%d duplicates ignored).", t.Received, t.Duplicates)
	}
	return c
}

func (p Policy) evaluator(e Evaluator, now time.Time) Check {
	c := Check{ID: CheckEvaluator}
	if e.Live == 0 {
		c.Status, c.Message = StatusIdle, "No sensor assignments are being evaluated live."
		return c
	}
	if e.OldestCheckAt == nil {
		// Every live assignment is new and unvisited: only a problem once
		// they are older than the critical threshold, which the store
		// cannot tell; report it as a warning.
		c.Status, c.Message = StatusWarning, fmt.Sprintf("The evaluator has not visited any of the %d live assignments yet.", e.Live)
		return c
	}
	ago := max(0, now.Sub(*e.OldestCheckAt))
	c.Status = level(ago, p.EvaluatorWarn, p.EvaluatorCritical)
	c.Message = fmt.Sprintf("Every one of the %d live assignments was evaluated within the last %s.", e.Live, Human(ago))
	if e.NeverChecked > 0 {
		c.Status = max2(c.Status, StatusWarning)
		c.Message += fmt.Sprintf(" %d new ones were not evaluated yet.", e.NeverChecked)
	}
	return c
}

func (p Policy) delivery(j Jobs, o Outbox, now time.Time) Check {
	c := Check{ID: CheckDelivery}
	var oldest *time.Time
	if o.OldestAt != nil {
		oldest = o.OldestAt
	}
	if j.OldestDueAt != nil && (oldest == nil || j.OldestDueAt.Before(*oldest)) {
		oldest = j.OldestDueAt
	}
	waiting := o.Pending + j.Queued
	if waiting == 0 || oldest == nil {
		c.Status, c.Message = StatusOK, "No notification is waiting to be sent."
		if j.Running > 0 {
			c.Message = fmt.Sprintf("%d notifications are being sent; none is waiting.", j.Running)
		}
		return c
	}
	ago := max(0, now.Sub(*oldest))
	c.Status = level(ago, p.DeliveryWarn, p.DeliveryCritical)
	c.Message = fmt.Sprintf("%d notifications are waiting (%d being retried); the oldest has waited %s.", waiting, j.Retrying, Human(ago))
	return c
}

func deadJobs(j Jobs) Check {
	c := Check{ID: CheckDeadJobs, Status: StatusOK, Message: "No notification has failed for good."}
	if j.Dead > 0 {
		c.Status = StatusWarning
		c.Message = fmt.Sprintf("%d notifications failed every attempt and were not delivered; retry them once the cause is fixed.", j.Dead)
	}
	return c
}

func staleSensors(d Devices, after time.Duration) Check {
	c := Check{ID: CheckStaleSensors}
	switch {
	case d.Watched == 0:
		c.Status, c.Message = StatusIdle, "No sensors are assigned to shipments in transit."
	case d.StaleCount > 0:
		c.Status = StatusWarning
		c.Message = fmt.Sprintf("%d of %d sensors on shipments in transit have sent nothing for more than %s.", d.StaleCount, d.Watched, Human(after))
	default:
		c.Status = StatusOK
		c.Message = fmt.Sprintf("All %d sensors on shipments in transit reported within %s.", d.Watched, Human(after))
	}
	return c
}

func max2(a, b Status) Status {
	if b.rank() > a.rank() {
		return b
	}
	return a
}

// Human renders a duration for people: "45 s", "3 min", "2 h 5 min".
func Human(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d/time.Minute))
	}
	h, m := int(d/time.Hour), int((d%time.Hour)/time.Minute)
	if m == 0 {
		return fmt.Sprintf("%d h", h)
	}
	return fmt.Sprintf("%d h %d min", h, m)
}
