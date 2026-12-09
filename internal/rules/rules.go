// Package rules is the ColdTrace rule engine: pure functions that turn one
// sensor's readings in a time window, a product profile's limits and a few
// evaluation parameters into excursion episodes, data gaps and rule
// results. It has no clock, no I/O and no randomness, so replaying the
// same input always gives the same evaluation. Semantics are documented in
// docs/rules/catalog.md; changing them bumps EngineVersion.
package rules

import (
	"time"
)

// EngineVersion identifies the rule semantics. Every evaluation carries it.
const EngineVersion = "rules-1.0.0"

// Outcome is the result of one rule.
type Outcome string

// Outcomes.
const (
	WithinLimit   Outcome = "within_limit"
	Breached      Outcome = "breached"
	Indeterminate Outcome = "indeterminate"
)

// Rule is the kind of a rule; the rule ID adds the limit where it matters.
type Rule string

// Rules, in the order they appear in an evaluation.
const (
	RuleThreshold  Rule = "threshold"
	RuleDuration   Rule = "excursion_duration"
	RuleCumulative Rule = "cumulative_duration"
	RuleGap        Rule = "data_gap"
	RuleMKT        Rule = "mean_kinetic_temperature"
)

// Reason says why a rule is breached or indeterminate. Within-limit
// results have no reason.
type Reason string

// Reasons.
const (
	ReasonOutOfRange         Reason = "reading_out_of_range"
	ReasonDataGap            Reason = "data_gap"
	ReasonEpisodeOverLimit   Reason = "episode_over_limit"
	ReasonGapAtBoundary      Reason = "gap_at_episode_boundary"
	ReasonGapLongerThanLimit Reason = "gap_longer_than_limit"
	ReasonTotalOverLimit     Reason = "total_over_limit"
	ReasonGapsCouldExceed    Reason = "gaps_could_exceed_limit"
	ReasonGapOverThreshold   Reason = "gap_over_threshold"
	ReasonMKTOverLimit       Reason = "mkt_over_limit"
	ReasonGapShareOverLimit  Reason = "gap_share_over_limit"
	ReasonNoCoverage         Reason = "no_coverage"
)

// Direction of an excursion.
type Direction string

// Directions.
const (
	High Direction = "high"
	Low  Direction = "low"
)

// GapKind tells where a gap lies in the window.
type GapKind string

// Gap kinds.
const (
	GapLeading     GapKind = "leading"
	GapBetween     GapKind = "between"
	GapTrailing    GapKind = "trailing"
	GapWholeWindow GapKind = "whole_window"
)

// Reading is one sensor reading. Readings are identified by (Seq,
// MeasuredAt), like in the readings table.
type Reading struct {
	Seq        int64
	MeasuredAt time.Time
	TempCMilli int32
	DoorOpen   bool
}

// Limits are the rule inputs of a product profile version.
type Limits struct {
	MinCMilli        int32
	MaxCMilli        int32
	MaxExcursionMin  int32
	MaxCumulativeMin int32
	// MKTLimitCMilli nil means the profile has no MKT limit and R-MKT is
	// not evaluated.
	MKTLimitCMilli          *int32
	ActivationEnergyJPerMol int32
}

// Params are evaluation settings that are not part of the profile.
type Params struct {
	// GapThreshold: consecutive readings further apart than this leave a
	// gap. Whole minutes; usually the expected interval times k.
	GapThreshold time.Duration
	// MaxGapSharePermille is the share of the window (‰) that may be gap
	// before R-MKT becomes indeterminate.
	MaxGapSharePermille int32
}

// Defaults for Params.
const (
	DefaultGapFactor           = 3
	DefaultMaxGapSharePermille = 100
)

// DefaultParams returns the parameters for a sensor reporting every
// expectedInterval: a gap is more than three missed intervals, and MKT
// tolerates 10 % gap time.
func DefaultParams(expectedInterval time.Duration) Params {
	return Params{
		GapThreshold:        DefaultGapFactor * expectedInterval,
		MaxGapSharePermille: DefaultMaxGapSharePermille,
	}
}

// Input is everything one evaluation depends on. The window is half-open:
// [Start, End).
type Input struct {
	Limits      Limits
	Params      Params
	WindowStart time.Time
	WindowEnd   time.Time
	Readings    []Reading
}

// Evaluation is the output of Evaluate.
type Evaluation struct {
	EngineVersion string    `json:"engineVersion"`
	WindowStart   time.Time `json:"windowStart"`
	WindowEnd     time.Time `json:"windowEnd"`
	// Readings counts the distinct readings inside the window.
	Readings int `json:"readings"`
	// Duplicates counts readings dropped because their (seq, measuredAt)
	// was already present.
	Duplicates int `json:"duplicates"`
	// OutsideWindow counts readings dropped because they are not in
	// [WindowStart, WindowEnd).
	OutsideWindow int       `json:"outsideWindow"`
	Episodes      []Episode `json:"episodes"`
	Gaps          []Gap     `json:"gaps"`
	Results       []Result  `json:"results"`
}

// Episode is a run of consecutive readings out of range in the same
// direction with no gap between them. It starts at the first reading of
// the run and ends at the next reading (back in range, or the other
// direction); at the window end if the run is still going; or at its last
// reading if a gap follows.
type Episode struct {
	Direction  Direction `json:"direction"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	DurationMs int64     `json:"durationMs"`
	// MaxPossibleMs adds the gaps on either side: the longest the
	// episode may really have lasted.
	MaxPossibleMs int64 `json:"maxPossibleMs"`
	// Open means the episode runs to the window end.
	Open bool `json:"open"`
	// GapBefore and GapAfter index Evaluation.Gaps when a gap touches the
	// episode's start or end, making that boundary uncertain.
	GapBefore        *int  `json:"gapBefore,omitempty"`
	GapAfter         *int  `json:"gapAfter,omitempty"`
	FirstSeq         int64 `json:"firstSeq"`
	LastSeq          int64 `json:"lastSeq"`
	Readings         int   `json:"readings"`
	PeakCMilli       int32 `json:"peakCMilli"`
	DoorOpenReadings int   `json:"doorOpenReadings"`
}

// Gap is a stretch longer than the gap threshold without readings. Its
// time is unknown, never in range.
type Gap struct {
	Kind       GapKind   `json:"kind"`
	From       time.Time `json:"from"`
	To         time.Time `json:"to"`
	DurationMs int64     `json:"durationMs"`
	AfterSeq   *int64    `json:"afterSeq,omitempty"`
	BeforeSeq  *int64    `json:"beforeSeq,omitempty"`
}

// Result is one rule's outcome with its evidence. Episodes and Gaps index
// Evaluation.Episodes and Evaluation.Gaps.
type Result struct {
	RuleID string  `json:"ruleId"`
	Rule   Rule    `json:"rule"`
	Result Outcome `json:"result"`
	Reason Reason  `json:"reason,omitempty"`
	// LimitMs is the duration limit (R-EXC-DUR, R-EXC-CUM) or the gap
	// threshold (R-GAP).
	LimitMs *int64 `json:"limitMs,omitempty"`
	// ObservedMs is the longest known episode (R-EXC-DUR), the known
	// total out of range (R-EXC-CUM) or the longest gap (R-GAP).
	ObservedMs *int64 `json:"observedMs,omitempty"`
	// GapMs is the total gap time (R-EXC-CUM).
	GapMs              *int64       `json:"gapMs,omitempty"`
	OutOfRangeReadings *int         `json:"outOfRangeReadings,omitempty"`
	Episodes           []int        `json:"episodes,omitempty"`
	Gaps               []int        `json:"gaps,omitempty"`
	MKT                *MKTEvidence `json:"mkt,omitempty"`
}

// MKTEvidence is the evidence of R-MKT. ValueCMilli is nil when no reading
// covers any time.
type MKTEvidence struct {
	LimitCMilli             int32  `json:"limitCMilli"`
	ValueCMilli             *int32 `json:"valueCMilli,omitempty"`
	ActivationEnergyJPerMol int32  `json:"activationEnergyJPerMol"`
	CoveredMs               int64  `json:"coveredMs"`
	GapMs                   int64  `json:"gapMs"`
	GapSharePermille        int32  `json:"gapSharePermille"`
	MaxGapSharePermille     int32  `json:"maxGapSharePermille"`
}
