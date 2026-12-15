// Package ai drafts incident summaries for case files from computed facts
// only. The pipeline is: a verified case snapshot → a facts envelope with
// stable fact IDs (BuildEnvelope) → a Summarizer (mock or an
// OpenAI-compatible HTTP endpoint) → a deterministic validator that checks
// every fact ID, number and timestamp against the envelope (Validate) →
// a stored draft that a quality reviewer accepts or dismisses. A draft that
// fails validation is stored as rejected with issue codes only, and the
// reviewer writes the summary by hand. The model never sees raw readings
// or any free text typed by people (titles, notes, device and profile
// names), and it never decides anything about the product.
package ai

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/cases"
	"github.com/montessantiago6810-design/coldtrace/internal/rules"
)

// EnvelopeFormat names the envelope layout and the fact ID scheme.
const EnvelopeFormat = "coldtrace-case-facts/1"

// Fact kinds.
const (
	KindCase    = "case"
	KindProfile = "profile"
	KindSensor  = "sensor"
	KindEpisode = "episode"
	KindGap     = "gap"
	KindRule    = "rule_result"
	KindAlert   = "alert"
)

// Value units.
const (
	UnitCelsius = "°C"
	UnitMinutes = "min"
	UnitCount   = "count"
	UnitPercent = "%"
	UnitUTC     = "utc"
	UnitNumber  = "number"
)

// Envelope is everything a summarizer may use, as facts with stable IDs.
// Fact IDs depend only on the snapshot: CASE, PROFILE, S1… per sensor in
// snapshot order, S1-E1… episodes, S1-G1… gaps, S1-R1… rule results in
// engine order, A1… alerts in snapshot order.
type Envelope struct {
	Format         string    `json:"format"`
	CaseID         uuid.UUID `json:"caseId"`
	CaseReference  string    `json:"caseReference"`
	SnapshotSHA256 string    `json:"snapshotSha256"`
	Facts          []Fact    `json:"facts"`
}

// Fact is one computed statement: a sentence generated from its values
// (no free text) and the values themselves.
type Fact struct {
	ID     string  `json:"id"`
	Kind   string  `json:"kind"`
	Text   string  `json:"text"`
	Values []Value `json:"values"`
}

// Value is one number or UTC timestamp of a fact. Display is how it is
// written in fact texts; a draft may write a number with fewer decimals
// as long as it equals the exact value rounded half away from zero.
type Value struct {
	Name    string `json:"name"`
	Unit    string `json:"unit"`
	Display string `json:"display"`

	// Exact value: num/den for numbers, at for UnitUTC.
	num, den int64
	at       time.Time
}

// Fact returns the fact with id.
func (e Envelope) Fact(id string) (Fact, bool) {
	for _, f := range e.Facts {
		if f.ID == id {
			return f, true
		}
	}
	return Fact{}, false
}

// Encode returns the canonical JSON of the envelope (what the model gets)
// and its SHA-256 in lower-case hex.
func (e Envelope) Encode() ([]byte, string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(e); err != nil {
		return nil, "", fmt.Errorf("ai: encode envelope: %w", err)
	}
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:]), nil
}

// BuildEnvelope turns a verified snapshot into facts. snapshotSHA256 is
// the stored hash of the snapshot bytes.
func BuildEnvelope(s cases.Snapshot, snapshotSHA256 string) Envelope {
	e := Envelope{Format: EnvelopeFormat, CaseID: s.CaseID, CaseReference: s.Reference, SnapshotSHA256: snapshotSHA256}
	sensorOf := map[uuid.UUID]string{}
	for i, a := range s.Assignments {
		sensorOf[a.ID] = "S" + strconv.Itoa(i+1)
	}

	e.Facts = append(e.Facts, caseFact(s))
	e.Facts = append(e.Facts, profileFact(s.Profile))
	for i, a := range s.Assignments {
		e.Facts = append(e.Facts, sensorFacts("S"+strconv.Itoa(i+1), a)...)
	}
	for i, a := range s.Alerts {
		e.Facts = append(e.Facts, alertFact("A"+strconv.Itoa(i+1), a, sensorOf[a.AssignmentID]))
	}
	return e
}

func caseFact(s cases.Snapshot) Fact {
	sensors, readings, alerts := count("sensors", len(s.Assignments)), count("readings", s.ReadingCount()), count("alerts", len(s.Alerts))
	captured := utc("captured_at", s.CapturedAt)
	return Fact{
		ID: "CASE", Kind: KindCase,
		Text: fmt.Sprintf("Evidence captured at %s: %s sensor(s), %s reading(s), %s alert(s) on the shipment.",
			captured.Display, sensors.Display, readings.Display, alerts.Display),
		Values: []Value{captured, sensors, readings, alerts},
	}
}

func profileFact(p cases.SnapshotProfile) Fact {
	lo, hi := celsius("min_c", int64(p.MinCMilli)), celsius("max_c", int64(p.MaxCMilli))
	exc, cum := minutes("max_excursion_min", int64(p.MaxExcursionMin)*60_000), minutes("max_cumulative_min", int64(p.MaxCumulativeMin)*60_000)
	ver := number("profile_version", int64(p.Version))
	values := []Value{ver, lo, hi, exc, cum}
	text := fmt.Sprintf("Product profile version %s allows %s °C to %s °C, at most %s min per excursion and %s min out of range in total",
		ver.Display, lo.Display, hi.Display, exc.Display, cum.Display)
	if p.MKTLimitCMilli != nil {
		mkt := celsius("mkt_limit_c", int64(*p.MKTLimitCMilli))
		values = append(values, mkt)
		text += fmt.Sprintf("; mean kinetic temperature limit %s °C", mkt.Display)
	}
	return Fact{ID: "PROFILE", Kind: KindProfile, Text: text + ".", Values: values}
}

func sensorFacts(id string, a cases.SnapshotAssignment) []Fact {
	from := utc("assigned_from", a.From)
	values := []Value{from}
	text := "Sensor " + id + " assigned from " + from.Display
	if a.To != nil {
		to := utc("assigned_to", *a.To)
		values = append(values, to)
		text += " to " + to.Display
	} else {
		text += " (still assigned)"
	}
	n := count("readings", len(a.Readings))
	doors := 0
	for _, r := range a.Readings {
		if r.DoorOpen != nil && *r.DoorOpen {
			doors++
		}
	}
	d := count("door_open_readings", doors)
	values = append(values, n, d)
	text += fmt.Sprintf(": %s reading(s), %s with the door open", n.Display, d.Display)
	if a.Evaluation == nil {
		return []Fact{{ID: id, Kind: KindSensor, Text: text + "; not evaluated yet.", Values: values}}
	}
	ev := a.Evaluation.Result
	ws, we, gt := utc("window_start", ev.WindowStart), utc("window_end", ev.WindowEnd), minutes("gap_threshold_min", int64(a.Evaluation.GapThresholdMin)*60_000)
	values = append(values, ws, we, gt)
	text += fmt.Sprintf("; evaluated from %s to %s with a %s min gap threshold.", ws.Display, we.Display, gt.Display)
	facts := []Fact{{ID: id, Kind: KindSensor, Text: text, Values: values}}

	for i, ep := range ev.Episodes {
		facts = append(facts, episodeFact(fmt.Sprintf("%s-E%d", id, i+1), id, ep))
	}
	for i, g := range ev.Gaps {
		gf, gt, gd := utc("from", g.From), utc("to", g.To), minutes("duration_min", g.DurationMs)
		facts = append(facts, Fact{
			ID: fmt.Sprintf("%s-G%d", id, i+1), Kind: KindGap,
			Text: fmt.Sprintf("Sensor %s has no data (%s gap) from %s to %s, %s min; that time is unknown, not in range.",
				id, g.Kind, gf.Display, gt.Display, gd.Display),
			Values: []Value{gf, gt, gd},
		})
	}
	for i, r := range ev.Results {
		facts = append(facts, ruleFact(fmt.Sprintf("%s-R%d", id, i+1), id, r))
	}
	return facts
}

func episodeFact(id, sensor string, ep rules.Episode) Fact {
	st, en := utc("start", ep.Start), utc("end", ep.End)
	dur, maxp := minutes("duration_min", ep.DurationMs), minutes("max_possible_min", ep.MaxPossibleMs)
	peak, n, doors := celsius("peak_c", int64(ep.PeakCMilli)), count("readings", ep.Readings), count("door_open_readings", ep.DoorOpenReadings)
	word := "above the upper limit"
	if ep.Direction == rules.Low {
		word = "below the lower limit"
	}
	end := "until " + en.Display
	if ep.Open {
		end = "still going at the window end " + en.Display
	}
	text := fmt.Sprintf("Sensor %s was %s from %s %s: %s min known", sensor, word, st.Display, end, dur.Display)
	if ep.MaxPossibleMs != ep.DurationMs {
		text += fmt.Sprintf(", at most %s min including adjacent gaps", maxp.Display)
	}
	text += fmt.Sprintf("; peak %s °C over %s reading(s), %s with the door open.", peak.Display, n.Display, doors.Display)
	return Fact{ID: id, Kind: KindEpisode, Text: text, Values: []Value{st, en, dur, maxp, peak, n, doors}}
}

func ruleFact(id, sensor string, r rules.Result) Fact {
	text := fmt.Sprintf("Rule %s on sensor %s: %s", r.RuleID, sensor, strings.ReplaceAll(string(r.Result), "_", " "))
	if r.Reason != "" {
		text += " (" + strings.ReplaceAll(string(r.Reason), "_", " ") + ")"
	}
	var values []Value
	var parts []string
	if r.ObservedMs != nil {
		v := minutes("observed_min", *r.ObservedMs)
		values = append(values, v)
		parts = append(parts, "observed "+v.Display+" min")
	}
	if r.LimitMs != nil {
		v := minutes("limit_min", *r.LimitMs)
		values = append(values, v)
		parts = append(parts, "limit "+v.Display+" min")
	}
	if r.GapMs != nil {
		v := minutes("gap_min", *r.GapMs)
		values = append(values, v)
		parts = append(parts, "gaps "+v.Display+" min")
	}
	if r.OutOfRangeReadings != nil {
		v := count("out_of_range_readings", *r.OutOfRangeReadings)
		values = append(values, v)
		parts = append(parts, v.Display+" reading(s) out of range")
	}
	if m := r.MKT; m != nil {
		if m.ValueCMilli != nil {
			v := celsius("mkt_c", int64(*m.ValueCMilli))
			values = append(values, v)
			parts = append(parts, "MKT "+v.Display+" °C")
		}
		lim, share, maxShare := celsius("mkt_limit_c", int64(m.LimitCMilli)),
			ratio("gap_share_percent", int64(m.GapSharePermille), 10), ratio("max_gap_share_percent", int64(m.MaxGapSharePermille), 10)
		values = append(values, lim, share, maxShare)
		parts = append(parts, "MKT limit "+lim.Display+" °C", fmt.Sprintf("gap share %s %% of %s %% allowed", share.Display, maxShare.Display))
	}
	if len(parts) > 0 {
		text += ": " + strings.Join(parts, ", ")
	}
	return Fact{ID: id, Kind: KindRule, Text: text + ".", Values: values}
}

func alertFact(id string, a cases.SnapshotAlert, sensor string) Fact {
	st, en, opened := utc("episode_start", a.EpisodeStart), utc("episode_end", a.EpisodeEnd), utc("opened_at", a.OpenedAt)
	level := number("escalation_level", int64(a.EscalationLevel))
	values := []Value{st, en, opened, level}
	on := ""
	if sensor != "" {
		on = " on sensor " + sensor
	}
	text := fmt.Sprintf("Alert %s for rule %s%s covers %s to %s, opened at %s, status %s, escalation level %s",
		id, a.RuleID, on, st.Display, en.Display, opened.Display, a.Status, level.Display)
	if a.ObservedMs != nil && a.LimitMs != nil {
		obs, lim := minutes("observed_min", *a.ObservedMs), minutes("limit_min", *a.LimitMs)
		values = append(values, obs, lim)
		text += fmt.Sprintf(", observed %s min against a %s min limit", obs.Display, lim.Display)
	}
	if a.MKTCMilli != nil {
		v := celsius("mkt_c", int64(*a.MKTCMilli))
		values = append(values, v)
		text += fmt.Sprintf(", MKT %s °C", v.Display)
	}
	return Fact{ID: id, Kind: KindAlert, Text: text + ".", Values: values}
}

// Value constructors. Display decimals: temperatures one, minutes none
// when whole else one, percentages one, counts none.

func celsius(name string, milli int64) Value {
	return Value{Name: name, Unit: UnitCelsius, Display: formatRat(milli, 1000, 1, true), num: milli, den: 1000}
}

func minutes(name string, ms int64) Value {
	decimals := 1
	if ms%60_000 == 0 {
		decimals = 0
	}
	return Value{Name: name, Unit: UnitMinutes, Display: formatRat(ms, 60_000, decimals, true), num: ms, den: 60_000}
}

func ratio(name string, num, den int64) Value {
	return Value{Name: name, Unit: UnitPercent, Display: formatRat(num, den, 1, true), num: num, den: den}
}

func count(name string, n int) Value {
	return Value{Name: name, Unit: UnitCount, Display: strconv.Itoa(n), num: int64(n), den: 1}
}

func number(name string, n int64) Value {
	return Value{Name: name, Unit: UnitNumber, Display: strconv.FormatInt(n, 10), num: n, den: 1}
}

func utc(name string, t time.Time) Value {
	t = t.UTC().Truncate(time.Second)
	return Value{Name: name, Unit: UnitUTC, Display: t.Format(time.RFC3339), at: t}
}

// roundRat returns num/den × 10^decimals rounded half away from zero.
func roundRat(num, den int64, decimals int) int64 {
	for range decimals {
		num *= 10
	}
	neg := (num < 0) != (den < 0)
	if num < 0 {
		num = -num
	}
	if den < 0 {
		den = -den
	}
	q, r := num/den, num%den
	if 2*r >= den {
		q++
	}
	if neg {
		return -q
	}
	return q
}

// formatRat writes num/den with the given decimals. keep false drops a
// fractional part of zero.
func formatRat(num, den int64, decimals int, keep bool) string {
	v := roundRat(num, den, decimals)
	sign := ""
	if v < 0 {
		sign, v = "-", -v
	}
	if decimals == 0 {
		return sign + strconv.FormatInt(v, 10)
	}
	scale := int64(1)
	for range decimals {
		scale *= 10
	}
	frac := v % scale
	if frac == 0 && !keep {
		return sign + strconv.FormatInt(v/scale, 10)
	}
	return fmt.Sprintf("%s%d.%0*d", sign, v/scale, decimals, frac)
}
