package rules

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A golden fixture: the input in minutes from the window start, and the
// expected evaluation as a minute-based view. Fixtures are written by hand
// from the rule catalog, never generated from the engine's output.
type fixture struct {
	Description string `json:"description"`
	Limits      struct {
		MinCMilli               int32  `json:"minCMilli"`
		MaxCMilli               int32  `json:"maxCMilli"`
		MaxExcursionMin         int32  `json:"maxExcursionMin"`
		MaxCumulativeMin        int32  `json:"maxCumulativeMin"`
		MKTLimitCMilli          *int32 `json:"mktLimitCMilli"`
		ActivationEnergyJPerMol int32  `json:"activationEnergyJPerMol"`
	} `json:"limits"`
	GapThresholdMin     int64     `json:"gapThresholdMin"`
	MaxGapSharePermille int32     `json:"maxGapSharePermille"`
	WindowStart         time.Time `json:"windowStart"`
	WindowMin           int64     `json:"windowMin"`
	Series              []struct {
		FromMin    int64 `json:"fromMin"`
		ToMin      int64 `json:"toMin"`
		EveryMin   int64 `json:"everyMin"`
		TempCMilli int32 `json:"tempCMilli"`
		FirstSeq   int64 `json:"firstSeq"`
		DoorOpen   bool  `json:"doorOpen"`
	} `json:"series"`
	Readings []struct {
		Seq        int64 `json:"seq"`
		AtMin      int64 `json:"atMin"`
		TempCMilli int32 `json:"tempCMilli"`
		DoorOpen   bool  `json:"doorOpen"`
	} `json:"readings"`
	Expect view `json:"expect"`
}

type view struct {
	Readings      int          `json:"readings"`
	Duplicates    int          `json:"duplicates"`
	OutsideWindow int          `json:"outsideWindow"`
	Episodes      []episodeV   `json:"episodes"`
	Gaps          []gapV       `json:"gaps"`
	Results       []resultView `json:"results"`
}

type episodeV struct {
	Direction        Direction `json:"direction"`
	StartMin         float64   `json:"startMin"`
	EndMin           float64   `json:"endMin"`
	DurationMin      float64   `json:"durationMin"`
	MaxPossibleMin   float64   `json:"maxPossibleMin"`
	Open             bool      `json:"open"`
	GapBefore        *int      `json:"gapBefore,omitempty"`
	GapAfter         *int      `json:"gapAfter,omitempty"`
	FirstSeq         int64     `json:"firstSeq"`
	LastSeq          int64     `json:"lastSeq"`
	Readings         int       `json:"readings"`
	PeakCMilli       int32     `json:"peakCMilli"`
	DoorOpenReadings int       `json:"doorOpenReadings"`
}

type gapV struct {
	Kind      GapKind `json:"kind"`
	FromMin   float64 `json:"fromMin"`
	ToMin     float64 `json:"toMin"`
	AfterSeq  *int64  `json:"afterSeq,omitempty"`
	BeforeSeq *int64  `json:"beforeSeq,omitempty"`
}

type resultView struct {
	RuleID             string   `json:"ruleId"`
	Result             Outcome  `json:"result"`
	Reason             Reason   `json:"reason,omitempty"`
	LimitMin           *float64 `json:"limitMin,omitempty"`
	ObservedMin        *float64 `json:"observedMin,omitempty"`
	GapMin             *float64 `json:"gapMin,omitempty"`
	OutOfRangeReadings *int     `json:"outOfRangeReadings,omitempty"`
	Episodes           []int    `json:"episodes,omitempty"`
	Gaps               []int    `json:"gaps,omitempty"`
	MKT                *mktV    `json:"mkt,omitempty"`
}

type mktV struct {
	LimitCMilli             int32   `json:"limitCMilli"`
	ValueCMilli             *int32  `json:"valueCMilli,omitempty"`
	ActivationEnergyJPerMol int32   `json:"activationEnergyJPerMol"`
	CoveredMin              float64 `json:"coveredMin"`
	GapMin                  float64 `json:"gapMin"`
	GapSharePermille        int32   `json:"gapSharePermille"`
	MaxGapSharePermille     int32   `json:"maxGapSharePermille"`
}

func (f fixture) input() Input {
	in := Input{
		Limits: Limits{
			MinCMilli: f.Limits.MinCMilli, MaxCMilli: f.Limits.MaxCMilli,
			MaxExcursionMin: f.Limits.MaxExcursionMin, MaxCumulativeMin: f.Limits.MaxCumulativeMin,
			MKTLimitCMilli: f.Limits.MKTLimitCMilli, ActivationEnergyJPerMol: f.Limits.ActivationEnergyJPerMol,
		},
		Params: Params{
			GapThreshold:        time.Duration(f.GapThresholdMin) * time.Minute,
			MaxGapSharePermille: f.MaxGapSharePermille,
		},
		WindowStart: f.WindowStart,
		WindowEnd:   f.WindowStart.Add(time.Duration(f.WindowMin) * time.Minute),
	}
	at := func(m int64) time.Time { return f.WindowStart.Add(time.Duration(m) * time.Minute) }
	for _, s := range f.Series {
		seq := s.FirstSeq
		for m := s.FromMin; m <= s.ToMin; m += s.EveryMin {
			in.Readings = append(in.Readings, Reading{Seq: seq, MeasuredAt: at(m), TempCMilli: s.TempCMilli, DoorOpen: s.DoorOpen})
			seq++
		}
	}
	for _, r := range f.Readings {
		in.Readings = append(in.Readings, Reading{Seq: r.Seq, MeasuredAt: at(r.AtMin), TempCMilli: r.TempCMilli, DoorOpen: r.DoorOpen})
	}
	return in
}

func minutes(msVal int64) float64 { return float64(msVal) / 60000 }

func minPtr(msVal *int64) *float64 {
	if msVal == nil {
		return nil
	}
	v := minutes(*msVal)
	return &v
}

func toView(ev Evaluation) view {
	since := func(t time.Time) float64 { return t.Sub(ev.WindowStart).Minutes() }
	v := view{Readings: ev.Readings, Duplicates: ev.Duplicates, OutsideWindow: ev.OutsideWindow,
		Episodes: []episodeV{}, Gaps: []gapV{}}
	for _, e := range ev.Episodes {
		v.Episodes = append(v.Episodes, episodeV{
			Direction: e.Direction, StartMin: since(e.Start), EndMin: since(e.End),
			DurationMin: minutes(e.DurationMs), MaxPossibleMin: minutes(e.MaxPossibleMs), Open: e.Open,
			GapBefore: e.GapBefore, GapAfter: e.GapAfter, FirstSeq: e.FirstSeq, LastSeq: e.LastSeq,
			Readings: e.Readings, PeakCMilli: e.PeakCMilli, DoorOpenReadings: e.DoorOpenReadings,
		})
	}
	for _, g := range ev.Gaps {
		v.Gaps = append(v.Gaps, gapV{Kind: g.Kind, FromMin: since(g.From), ToMin: since(g.To),
			AfterSeq: g.AfterSeq, BeforeSeq: g.BeforeSeq})
	}
	for _, r := range ev.Results {
		rv := resultView{RuleID: r.RuleID, Result: r.Result, Reason: r.Reason,
			LimitMin: minPtr(r.LimitMs), ObservedMin: minPtr(r.ObservedMs), GapMin: minPtr(r.GapMs),
			OutOfRangeReadings: r.OutOfRangeReadings, Episodes: r.Episodes, Gaps: r.Gaps}
		if m := r.MKT; m != nil {
			rv.MKT = &mktV{LimitCMilli: m.LimitCMilli, ValueCMilli: m.ValueCMilli,
				ActivationEnergyJPerMol: m.ActivationEnergyJPerMol, CoveredMin: minutes(m.CoveredMs),
				GapMin: minutes(m.GapMs), GapSharePermille: m.GapSharePermille, MaxGapSharePermille: m.MaxGapSharePermille}
		}
		v.Results = append(v.Results, rv)
	}
	return v
}

func loadFixtures(t *testing.T) map[string]fixture {
	t.Helper()
	paths, err := filepath.Glob("testdata/golden/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no golden fixtures (%v)", err)
	}
	out := make(map[string]fixture, len(paths))
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		var f fixture
		if err := dec.Decode(&f); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		out[filepath.Base(p)] = f
	}
	return out
}

func TestGoldenFixtures(t *testing.T) {
	for name, f := range loadFixtures(t) {
		t.Run(name, func(t *testing.T) {
			ev, err := Evaluate(f.input())
			if err != nil {
				t.Fatal(err)
			}
			got, _ := json.MarshalIndent(toView(ev), "", "  ")
			want, _ := json.MarshalIndent(f.Expect, "", "  ")
			if !bytes.Equal(got, want) {
				t.Errorf("%s\n got: %s\nwant: %s", f.Description, got, want)
			}
		})
	}
}

// Replaying a fixture, shuffled and with every reading delivered twice,
// gives a byte-identical evaluation apart from the duplicate count.
func TestGoldenReplayIsIdentical(t *testing.T) {
	for name, f := range loadFixtures(t) {
		t.Run(name, func(t *testing.T) {
			in := f.input()
			first, err := Evaluate(in)
			if err != nil {
				t.Fatal(err)
			}
			replay := in
			replay.Readings = nil
			for i := len(in.Readings) - 1; i >= 0; i-- {
				replay.Readings = append(replay.Readings, in.Readings[i], in.Readings[i])
			}
			second, err := Evaluate(replay)
			if err != nil {
				t.Fatal(err)
			}
			if second.Duplicates != first.Duplicates+len(in.Readings)-first.OutsideWindow {
				t.Errorf("duplicates %d, want %d", second.Duplicates, first.Duplicates+len(in.Readings)-first.OutsideWindow)
			}
			second.Duplicates = first.Duplicates
			second.OutsideWindow = first.OutsideWindow
			a, _ := json.Marshal(first)
			b, _ := json.Marshal(second)
			if !bytes.Equal(a, b) {
				t.Errorf("replay differs\nfirst:  %s\nsecond: %s", a, b)
			}
		})
	}
}
