package cases

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/rules"
)

// SnapshotFormat names the snapshot layout. A new layout gets a new name;
// stored snapshots keep theirs (the database accepts known names only).
const SnapshotFormat = "coldtrace-case-snapshot/1"

// MaxSnapshotReadings bounds the readings copied into one snapshot.
const MaxSnapshotReadings = 100_000

// Snapshot is the evidence frozen when a case is opened. It is encoded
// once (EncodeSnapshot), the bytes are hashed and stored as they are, and
// every later reader verifies them against the hash. Field order is the
// struct order; Go's encoder never reorders it.
type Snapshot struct {
	Format     string     `json:"format"`
	CaseID     uuid.UUID  `json:"caseId"`
	OrgID      uuid.UUID  `json:"orgId"`
	Reference  string     `json:"reference"`
	AlertID    *uuid.UUID `json:"alertId"`
	Title      string     `json:"title"`
	CapturedAt time.Time  `json:"capturedAt"`
	CapturedBy uuid.UUID  `json:"capturedBy"`

	Shipment    SnapshotShipment     `json:"shipment"`
	Profile     SnapshotProfile      `json:"profile"`
	Assignments []SnapshotAssignment `json:"assignments"`
	Alerts      []SnapshotAlert      `json:"alerts"`
}

// SnapshotShipment is the shipment as it was at capture time.
type SnapshotShipment struct {
	ID           uuid.UUID  `json:"id"`
	Reference    string     `json:"reference"`
	Status       string     `json:"status"`
	PlannedStart time.Time  `json:"plannedStart"`
	PlannedEnd   time.Time  `json:"plannedEnd"`
	ActualStart  *time.Time `json:"actualStart"`
	ActualEnd    *time.Time `json:"actualEnd"`
	ClosedAt     *time.Time `json:"closedAt"`
	Version      int32      `json:"version"`
}

// SnapshotProfile is the pinned product profile version.
type SnapshotProfile struct {
	ID                      uuid.UUID `json:"id"`
	Code                    string    `json:"code"`
	Name                    string    `json:"name"`
	Version                 int32     `json:"version"`
	MinCMilli               int32     `json:"minCMilli"`
	MaxCMilli               int32     `json:"maxCMilli"`
	MaxExcursionMin         int32     `json:"maxExcursionMin"`
	MaxCumulativeMin        int32     `json:"maxCumulativeMin"`
	MKTLimitCMilli          *int32    `json:"mktLimitCMilli"`
	ActivationEnergyJPerMol int32     `json:"activationEnergyJPerMol"`
}

// SnapshotAssignment is one sensor period with its readings and the
// evaluator's latest result for it.
type SnapshotAssignment struct {
	ID           uuid.UUID  `json:"id"`
	DeviceID     uuid.UUID  `json:"deviceId"`
	DeviceSerial string     `json:"deviceSerial"`
	DeviceName   string     `json:"deviceName"`
	From         time.Time  `json:"from"`
	To           *time.Time `json:"to"`
	// Readings are every reading of the period received by capture time,
	// oldest first (by measured time, then sequence number).
	Readings   []SnapshotReading   `json:"readings"`
	Evaluation *SnapshotEvaluation `json:"evaluation"`
}

// SnapshotReading is one reading.
type SnapshotReading struct {
	MeasuredAt time.Time `json:"at"`
	Seq        int64     `json:"seq"`
	TempCMilli int32     `json:"tempCMilli"`
	// DoorOpen is null when the sensor has no door contact.
	DoorOpen *bool `json:"doorOpen"`
}

// SnapshotEvaluation is the stored rule evaluation the dashboard showed:
// its id in rule_evaluations, the gap threshold used and the result with
// episodes, gaps and rule outcomes.
type SnapshotEvaluation struct {
	ID              int64            `json:"id"`
	GapThresholdMin int32            `json:"gapThresholdMin"`
	Result          rules.Evaluation `json:"result"`
}

// SnapshotAlert is an alert of the shipment at capture time.
type SnapshotAlert struct {
	ID              uuid.UUID `json:"id"`
	AssignmentID    uuid.UUID `json:"assignmentId"`
	RuleID          string    `json:"ruleId"`
	Rule            string    `json:"rule"`
	Direction       string    `json:"direction,omitempty"`
	EpisodeStart    time.Time `json:"episodeStart"`
	EpisodeEnd      time.Time `json:"episodeEnd"`
	LimitMs         *int64    `json:"limitMs"`
	ObservedMs      *int64    `json:"observedMs"`
	MKTCMilli       *int32    `json:"mktCMilli"`
	Status          string    `json:"status"`
	EscalationLevel int16     `json:"escalationLevel"`
	OpenedAt        time.Time `json:"openedAt"`
}

// ReadingCount returns the readings across all assignments.
func (s Snapshot) ReadingCount() int {
	n := 0
	for _, a := range s.Assignments {
		n += len(a.Readings)
	}
	return n
}

// EncodeSnapshot returns the bytes to store and their SHA-256 (lower-case
// hex). Times are written in UTC so the bytes do not depend on the
// server's zone.
func EncodeSnapshot(s Snapshot) ([]byte, string, error) {
	if s.Format != SnapshotFormat {
		return nil, "", fmt.Errorf("cases: unknown snapshot format %q", s.Format)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(utcSnapshot(s)); err != nil {
		return nil, "", fmt.Errorf("cases: encode snapshot: %w", err)
	}
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return b, Digest(b), nil
}

// Digest is the lower-case hex SHA-256 of b.
func Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ErrTampered means stored snapshot bytes no longer match their hash.
var ErrTampered = errors.New("cases: snapshot does not match its SHA-256")

// Verify checks raw against the stored hash and decodes it. It refuses
// snapshots of an unknown format and bytes that are not exactly what
// EncodeSnapshot writes for their content, so a re-encoded or edited
// snapshot is caught even when someone updated the hash too.
func Verify(raw []byte, sha256Hex string) (Snapshot, error) {
	if Digest(raw) != sha256Hex {
		return Snapshot{}, ErrTampered
	}
	var s Snapshot
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w", ErrTampered, err)
	}
	if s.Format != SnapshotFormat {
		return Snapshot{}, fmt.Errorf("%w: format %q", ErrTampered, s.Format)
	}
	again, _, err := EncodeSnapshot(s)
	if err != nil || !bytes.Equal(again, raw) {
		return Snapshot{}, fmt.Errorf("%w: not in canonical form", ErrTampered)
	}
	return s, nil
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func utcSnapshot(s Snapshot) Snapshot {
	s.CapturedAt = s.CapturedAt.UTC()
	sh := &s.Shipment
	sh.PlannedStart, sh.PlannedEnd = sh.PlannedStart.UTC(), sh.PlannedEnd.UTC()
	sh.ActualStart, sh.ActualEnd, sh.ClosedAt = utcPtr(sh.ActualStart), utcPtr(sh.ActualEnd), utcPtr(sh.ClosedAt)
	if s.Assignments == nil {
		s.Assignments = []SnapshotAssignment{}
	}
	if s.Alerts == nil {
		s.Alerts = []SnapshotAlert{}
	}
	assignments := make([]SnapshotAssignment, len(s.Assignments))
	for i, a := range s.Assignments {
		a.From, a.To = a.From.UTC(), utcPtr(a.To)
		readings := make([]SnapshotReading, len(a.Readings))
		for j, r := range a.Readings {
			r.MeasuredAt = r.MeasuredAt.UTC()
			readings[j] = r
		}
		a.Readings = readings
		if a.Evaluation != nil {
			ev := *a.Evaluation
			ev.Result = utcEvaluation(ev.Result)
			a.Evaluation = &ev
		}
		assignments[i] = a
	}
	s.Assignments = assignments
	alerts := make([]SnapshotAlert, len(s.Alerts))
	for i, a := range s.Alerts {
		a.EpisodeStart, a.EpisodeEnd, a.OpenedAt = a.EpisodeStart.UTC(), a.EpisodeEnd.UTC(), a.OpenedAt.UTC()
		alerts[i] = a
	}
	s.Alerts = alerts
	return s
}

func utcEvaluation(e rules.Evaluation) rules.Evaluation {
	e.WindowStart, e.WindowEnd = e.WindowStart.UTC(), e.WindowEnd.UTC()
	if e.Episodes != nil {
		episodes := make([]rules.Episode, len(e.Episodes))
		for i, ep := range e.Episodes {
			ep.Start, ep.End = ep.Start.UTC(), ep.End.UTC()
			episodes[i] = ep
		}
		e.Episodes = episodes
	}
	if e.Gaps != nil {
		gaps := make([]rules.Gap, len(e.Gaps))
		for i, g := range e.Gaps {
			g.From, g.To = g.From.UTC(), g.To.UTC()
			gaps[i] = g
		}
		e.Gaps = gaps
	}
	return e
}
