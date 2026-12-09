package rules

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2027, 3, 4, 0, 0, 0, 0, time.UTC)

func baseInput() Input {
	mktLimit := int32(8000)
	return Input{
		Limits: Limits{MinCMilli: 2000, MaxCMilli: 8000, MaxExcursionMin: 30, MaxCumulativeMin: 60,
			MKTLimitCMilli: &mktLimit, ActivationEnergyJPerMol: 83144},
		Params:      DefaultParams(5 * time.Minute),
		WindowStart: t0,
		WindowEnd:   t0.Add(time.Hour),
		Readings: []Reading{
			{Seq: 2, MeasuredAt: t0.Add(5 * time.Minute), TempCMilli: 9000},
			{Seq: 1, MeasuredAt: t0, TempCMilli: 5000},
		},
	}
}

func TestDefaultParams(t *testing.T) {
	p := DefaultParams(5 * time.Minute)
	if p.GapThreshold != 15*time.Minute || p.MaxGapSharePermille != 100 {
		t.Fatalf("DefaultParams = %+v", p)
	}
}

func TestInvalidInput(t *testing.T) {
	cases := map[string]func(*Input){
		"empty window":           func(in *Input) { in.WindowEnd = in.WindowStart },
		"reversed window":        func(in *Input) { in.WindowEnd = in.WindowStart.Add(-time.Minute) },
		"window too long":        func(in *Input) { in.WindowEnd = in.WindowStart.Add(MaxWindow + time.Minute) },
		"min above max":          func(in *Input) { in.Limits.MinCMilli = 9000 },
		"limit out of bounds":    func(in *Input) { in.Limits.MaxCMilli = MaxTempCMilli + 1 },
		"negative excursion":     func(in *Input) { in.Limits.MaxExcursionMin = -1 },
		"negative cumulative":    func(in *Input) { in.Limits.MaxCumulativeMin = -1 },
		"zero gap threshold":     func(in *Input) { in.Params.GapThreshold = 0 },
		"partial-minute gap":     func(in *Input) { in.Params.GapThreshold = 90 * time.Second },
		"gap share over 1000":    func(in *Input) { in.Params.MaxGapSharePermille = 1001 },
		"activation energy zero": func(in *Input) { in.Limits.ActivationEnergyJPerMol = 0 },
		"MKT limit out of bounds": func(in *Input) {
			v := int32(MinTempCMilli - 1)
			in.Limits.MKTLimitCMilli = &v
		},
		"reading out of bounds": func(in *Input) { in.Readings[0].TempCMilli = MaxTempCMilli + 1 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			in := baseInput()
			mutate(&in)
			if _, err := Evaluate(in); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("err = %v, want ErrInvalidInput", err)
			}
		})
	}
}

func TestActivationEnergyIgnoredWithoutMKTLimit(t *testing.T) {
	in := baseInput()
	in.Limits.MKTLimitCMilli = nil
	in.Limits.ActivationEnergyJPerMol = 0
	ev, err := Evaluate(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range ev.Results {
		if r.Rule == RuleMKT {
			t.Fatal("R-MKT evaluated without an MKT limit")
		}
	}
}

func TestInputNotModified(t *testing.T) {
	in := baseInput()
	before := slices.Clone(in.Readings)
	if _, err := Evaluate(in); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before, in.Readings) {
		t.Fatal("Evaluate reordered the caller's readings")
	}
}

func TestEvaluationJSON(t *testing.T) {
	in := baseInput()
	in.WindowStart = t0.In(time.FixedZone("UTC-5", -5*3600))
	ev, err := Evaluate(in)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{`"engineVersion":"rules-1.0.0"`, `"windowStart":"2027-03-04T00:00:00Z"`,
		`"ruleId":"R-EXC-DUR-30"`, `"rule":"excursion_duration"`, `"ruleId":"R-GAP-15"`} {
		if !strings.Contains(s, want) {
			t.Errorf("JSON lacks %s: %s", want, s)
		}
	}
}

// Readings that share a timestamp but not a seq are distinct; the later
// seq holds the temperature from then on.
func TestSameTimestampDifferentSeq(t *testing.T) {
	in := baseInput()
	in.Readings = []Reading{
		{Seq: 1, MeasuredAt: t0, TempCMilli: 5000},
		{Seq: 3, MeasuredAt: t0.Add(10 * time.Minute), TempCMilli: 5000},
		{Seq: 2, MeasuredAt: t0.Add(10 * time.Minute), TempCMilli: 9000},
		{Seq: 4, MeasuredAt: t0.Add(20 * time.Minute), TempCMilli: 5000},
	}
	ev, err := Evaluate(in)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Readings != 4 || ev.Duplicates != 0 {
		t.Fatalf("readings %d duplicates %d", ev.Readings, ev.Duplicates)
	}
	if len(ev.Episodes) != 1 || ev.Episodes[0].DurationMs != 0 || ev.Episodes[0].FirstSeq != 2 {
		t.Fatalf("episodes = %+v", ev.Episodes)
	}
}
