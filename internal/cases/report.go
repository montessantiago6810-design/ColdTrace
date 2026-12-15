package cases

import (
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/rules"
)

// ReportFormat names the layout of the shipment report CSV.
const ReportFormat = "coldtrace-shipment-report/1"

// DefaultReportGapThreshold is used for sensors whose snapshot has no
// stored evaluation: three missed one-minute readings, like the
// evaluator's default policy.
const DefaultReportGapThreshold = rules.DefaultGapFactor * time.Minute

// defaultActivationEnergy is ΔH for MKT when the profile has no MKT limit
// (and so possibly no activation energy): 83,144 J/mol, ΔH/R ≈ 10,000 K.
const defaultActivationEnergy = 83_144

// MKTNoLimit is the MKT outcome of a sensor whose profile has no MKT limit.
const MKTNoLimit = "no_limit"

// ReportSensor is the summary of one sensor period of the shipment.
type ReportSensor struct {
	Assignment SnapshotAssignment
	WindowFrom time.Time
	WindowTo   time.Time
	// GapThresholdMin is the stored evaluation's, else the default.
	GapThresholdMin int32
	Evaluated       bool
	Readings        int
	MinCMilli       *int32
	MaxCMilli       *int32
	AboveMs         int64
	BelowMs         int64
	// MaxPossibleOutMs adds the gaps next to each episode.
	MaxPossibleOutMs int64
	GapMs            int64
	MKTCMilli        *int32
	MKTResult        string
	// Results are the rule outcomes (R-MKT only with an MKT limit).
	Results []rules.Result
}

// OutOfRangeMs is the known time above plus below the limits.
func (s ReportSensor) OutOfRangeMs() int64 { return s.AboveMs + s.BelowMs }

// Report is a shipment report computed from a verified case snapshot.
type Report struct {
	Case          Case
	Snapshot      Snapshot
	Sensors       []ReportSensor
	Disposition   *Disposition
	GeneratedAt   time.Time
	EngineVersion string
}

// BuildReport re-runs the rule engine over the frozen readings of each
// sensor: the window is the assignment period up to the capture time, the
// gap threshold the one of the stored evaluation. Everything in the report
// therefore follows from the hashed snapshot alone. When the profile has
// no MKT limit the MKT is still computed and reported as "no_limit".
func BuildReport(d Detail, disp *Disposition, generatedAt time.Time) (Report, error) {
	if !d.Verified {
		return Report{}, ErrSnapshotUnverified
	}
	snap := d.Decoded
	r := Report{Case: d.Case, Snapshot: snap, Disposition: disp, GeneratedAt: generatedAt.UTC(), EngineVersion: rules.EngineVersion}
	p := snap.Profile
	limits := rules.Limits{
		MinCMilli: p.MinCMilli, MaxCMilli: p.MaxCMilli, MaxExcursionMin: p.MaxExcursionMin,
		MaxCumulativeMin: p.MaxCumulativeMin, MKTLimitCMilli: p.MKTLimitCMilli, ActivationEnergyJPerMol: p.ActivationEnergyJPerMol,
	}
	noLimit := limits.MKTLimitCMilli == nil
	if noLimit {
		limits.MKTLimitCMilli = &limits.MaxCMilli
		if limits.ActivationEnergyJPerMol == 0 {
			limits.ActivationEnergyJPerMol = defaultActivationEnergy
		}
	}
	for _, a := range snap.Assignments {
		s := ReportSensor{Assignment: a, WindowFrom: a.From.UTC(), WindowTo: snap.CapturedAt.UTC(), MKTResult: string(rules.Indeterminate)}
		if a.To != nil && a.To.Before(s.WindowTo) {
			s.WindowTo = a.To.UTC()
		}
		threshold := DefaultReportGapThreshold
		if a.Evaluation != nil && a.Evaluation.GapThresholdMin > 0 {
			threshold = time.Duration(a.Evaluation.GapThresholdMin) * time.Minute
		}
		s.GapThresholdMin = int32(threshold / time.Minute) //nolint:gosec // bounded by the engine's limit
		if s.WindowTo.After(s.WindowFrom) {
			readings := make([]rules.Reading, len(a.Readings))
			for i, x := range a.Readings {
				readings[i] = rules.Reading{Seq: x.Seq, MeasuredAt: x.MeasuredAt, TempCMilli: x.TempCMilli, DoorOpen: x.DoorOpen != nil && *x.DoorOpen}
			}
			ev, err := rules.Evaluate(rules.Input{
				Limits: limits, Params: rules.Params{GapThreshold: threshold, MaxGapSharePermille: rules.DefaultMaxGapSharePermille},
				WindowStart: s.WindowFrom, WindowEnd: s.WindowTo, Readings: readings,
			})
			if err != nil {
				return Report{}, fmt.Errorf("cases: report for sensor %s: %w", a.DeviceSerial, err)
			}
			s.Evaluated = true
			s.fill(ev, a, noLimit)
		}
		r.Sensors = append(r.Sensors, s)
	}
	return r, nil
}

func (s *ReportSensor) fill(ev rules.Evaluation, a SnapshotAssignment, noLimit bool) {
	s.Readings = ev.Readings
	for _, x := range a.Readings {
		if x.MeasuredAt.Before(s.WindowFrom) || !x.MeasuredAt.Before(s.WindowTo) {
			continue
		}
		t := x.TempCMilli
		if s.MinCMilli == nil || t < *s.MinCMilli {
			s.MinCMilli = &t
		}
		if s.MaxCMilli == nil || t > *s.MaxCMilli {
			v := t
			s.MaxCMilli = &v
		}
	}
	for _, ep := range ev.Episodes {
		if ep.Direction == rules.High {
			s.AboveMs += ep.DurationMs
		} else {
			s.BelowMs += ep.DurationMs
		}
		s.MaxPossibleOutMs += ep.MaxPossibleMs
	}
	for _, g := range ev.Gaps {
		s.GapMs += g.DurationMs
	}
	for _, res := range ev.Results {
		if res.Rule != rules.RuleMKT {
			s.Results = append(s.Results, res)
			continue
		}
		if res.MKT != nil {
			s.MKTCMilli = res.MKT.ValueCMilli
		}
		if noLimit {
			s.MKTResult = MKTNoLimit
			continue
		}
		s.MKTResult = string(res.Result)
		s.Results = append(s.Results, res)
	}
}

// WriteReportCSV writes the report as CSV in four blocks separated by an
// empty line, each with its own header row: summary (section, field,
// value), sensors, rule results and readings. Temperatures are °C and
// durations seconds, both with exactly three decimals; times are RFC 3339
// UTC. Free text (names, titles, the rationale) is prefixed with ' when it
// starts like a spreadsheet formula.
func WriteReportCSV(w io.Writer, r Report) error {
	cw := csv.NewWriter(w)
	rows := [][]string{{"section", "field", "value"}}
	add := func(section, field, value string) { rows = append(rows, []string{section, field, value}) }
	snap, p := r.Snapshot, r.Snapshot.Profile
	add("report", "format", ReportFormat)
	add("report", "generated_at", ts(r.GeneratedAt))
	add("report", "engine_version", r.EngineVersion)
	add("report", "source", "recomputed from the case snapshot readings")
	add("case", "reference", r.Case.Reference())
	add("case", "title", text(r.Case.Title))
	add("case", "snapshot_sha256", r.Case.SnapshotSHA256)
	add("case", "captured_at", ts(snap.CapturedAt))
	add("shipment", "reference", text(snap.Shipment.Reference))
	add("shipment", "status_at_capture", snap.Shipment.Status)
	add("shipment", "planned_start", ts(snap.Shipment.PlannedStart))
	add("shipment", "planned_end", ts(snap.Shipment.PlannedEnd))
	add("shipment", "actual_start", tsPtr(snap.Shipment.ActualStart))
	add("shipment", "actual_end", tsPtr(snap.Shipment.ActualEnd))
	add("profile", "code", text(p.Code))
	add("profile", "name", text(p.Name))
	add("profile", "version", strconv.Itoa(int(p.Version)))
	add("profile", "min_c", milli(int64(p.MinCMilli)))
	add("profile", "max_c", milli(int64(p.MaxCMilli)))
	add("profile", "max_excursion_min", strconv.Itoa(int(p.MaxExcursionMin)))
	add("profile", "max_cumulative_min", strconv.Itoa(int(p.MaxCumulativeMin)))
	if p.MKTLimitCMilli != nil {
		add("profile", "mkt_limit_c", milli(int64(*p.MKTLimitCMilli)))
	} else {
		add("profile", "mkt_limit_c", "")
	}
	if d := r.Disposition; d != nil {
		add("disposition", "decision", string(d.Decision))
		add("disposition", "rationale", text(d.Rationale))
		add("disposition", "decided_by", text(d.DecidedByName))
		add("disposition", "decided_at", ts(d.DecidedAt))
		add("disposition", "reauthenticated_at", ts(d.ReauthenticatedAt))
		add("disposition", "record_sha256", d.RecordSHA256)
		add("disposition", "record_intact", strconv.FormatBool(d.Intact()))
	} else {
		add("disposition", "decision", "pending")
	}

	rows = append(rows, nil, []string{"sensor_serial", "sensor_name", "from", "to", "gap_threshold_min", "readings",
		"min_c", "max_c", "time_above_s", "time_below_s", "time_out_of_range_s", "max_possible_out_of_range_s",
		"gap_s", "mkt_c", "mkt_result"})
	for _, s := range r.Sensors {
		rows = append(rows, []string{text(s.Assignment.DeviceSerial), text(s.Assignment.DeviceName), ts(s.WindowFrom), ts(s.WindowTo),
			strconv.Itoa(int(s.GapThresholdMin)), strconv.Itoa(s.Readings), milliPtr(s.MinCMilli), milliPtr(s.MaxCMilli),
			milli(s.AboveMs), milli(s.BelowMs), milli(s.OutOfRangeMs()), milli(s.MaxPossibleOutMs), milli(s.GapMs),
			milliPtr(s.MKTCMilli), s.MKTResult})
	}

	rows = append(rows, nil, []string{"sensor_serial", "rule_id", "result", "reason"})
	for _, s := range r.Sensors {
		for _, res := range s.Results {
			rows = append(rows, []string{text(s.Assignment.DeviceSerial), res.RuleID, string(res.Result), string(res.Reason)})
		}
	}

	rows = append(rows, nil, []string{"sensor_serial", "measured_at", "seq", "temp_c", "door_open", "range"})
	for _, s := range r.Sensors {
		for _, x := range s.Assignment.Readings {
			door := ""
			if x.DoorOpen != nil {
				door = strconv.FormatBool(*x.DoorOpen)
			}
			rng := "in"
			switch {
			case x.TempCMilli > p.MaxCMilli:
				rng = "high"
			case x.TempCMilli < p.MinCMilli:
				rng = "low"
			}
			rows = append(rows, []string{text(s.Assignment.DeviceSerial), ts(x.MeasuredAt), strconv.FormatInt(x.Seq, 10),
				milli(int64(x.TempCMilli)), door, rng})
		}
	}
	for _, row := range rows {
		if row == nil {
			// A blank line between blocks (csv.Writer would write "" for an
			// empty record, which is not blank).
			cw.Flush()
			if _, err := io.WriteString(w, "\n"); err != nil {
				return err
			}
			continue
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// milli formats thousandths with exactly three decimals: -2500 → "-2.500".
func milli(v int64) string {
	sign := ""
	u := uint64(v) //nolint:gosec // sign handled below
	if v < 0 {
		sign, u = "-", uint64(-v) //nolint:gosec // |MinInt64| fits in uint64
	}
	return fmt.Sprintf("%s%d.%03d", sign, u/1000, u%1000)
}

func milliPtr(v *int32) string {
	if v == nil {
		return ""
	}
	return milli(int64(*v))
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func tsPtr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return ts(*t)
}

// text neutralizes cells a spreadsheet would run as a formula.
func text(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
