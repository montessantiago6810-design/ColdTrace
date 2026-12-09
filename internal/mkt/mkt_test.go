package mkt

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"testing"
	"time"
)

type referenceFile struct {
	Cases []struct {
		Name             string  `json:"name"`
		ActivationEnergy int32   `json:"activationEnergyJPerMol"`
		ExactCMilli      float64 `json:"exactCMilli"`
		ExpectedCMilli   int32   `json:"expectedCMilli"`
		Samples          []struct {
			TempCMilli    int32 `json:"tempCMilli"`
			WeightSeconds int64 `json:"weightSeconds"`
		} `json:"samples"`
	} `json:"cases"`
}

func TestReferenceValues(t *testing.T) {
	raw, err := os.ReadFile("testdata/reference.json")
	if err != nil {
		t.Fatal(err)
	}
	var ref referenceFile
	if err := json.Unmarshal(raw, &ref); err != nil {
		t.Fatal(err)
	}
	if len(ref.Cases) == 0 {
		t.Fatal("no reference cases")
	}
	for _, c := range ref.Cases {
		t.Run(c.Name, func(t *testing.T) {
			samples := make([]Sample, len(c.Samples))
			for i, s := range c.Samples {
				samples[i] = Sample{TempCMilli: s.TempCMilli, Weight: time.Duration(s.WeightSeconds) * time.Second}
			}
			got, err := Celsius(samples, c.ActivationEnergy)
			if err != nil {
				t.Fatal(err)
			}
			if diff := math.Abs(got*1000 - c.ExactCMilli); diff > 1e-6 {
				t.Errorf("MKT = %.6f m°C, want %.6f (diff %g)", got*1000, c.ExactCMilli, diff)
			}
			if r := RoundMilli(got); r != c.ExpectedCMilli {
				t.Errorf("RoundMilli = %d, want %d", r, c.ExpectedCMilli)
			}
		})
	}
}

func TestWeightsAreRelative(t *testing.T) {
	a := []Sample{{TempCMilli: 2000, Weight: 3 * time.Hour}, {TempCMilli: 25000, Weight: time.Hour}}
	b := []Sample{{TempCMilli: 2000, Weight: 3 * time.Minute}, {TempCMilli: 25000, Weight: time.Minute}}
	split := []Sample{
		{TempCMilli: 2000, Weight: time.Hour}, {TempCMilli: 25000, Weight: time.Hour},
		{TempCMilli: 2000, Weight: 2 * time.Hour},
	}
	va, _ := Celsius(a, 83144)
	vb, _ := Celsius(b, 83144)
	vs, _ := Celsius(split, 83144)
	if RoundMilli(va) != RoundMilli(vb) || RoundMilli(va) != RoundMilli(vs) {
		t.Fatalf("scaled or split weights changed the MKT: %f %f %f", va, vb, vs)
	}
}

func TestBoundedByExtremes(t *testing.T) {
	s := []Sample{{TempCMilli: -5000, Weight: time.Hour}, {TempCMilli: 8000, Weight: 10 * time.Minute}, {TempCMilli: 3000, Weight: time.Minute}}
	v, err := Celsius(s, 83144)
	if err != nil {
		t.Fatal(err)
	}
	mean := (-5.0*60 + 8.0*10 + 3.0*1) / 71
	if v < -5 || v > 8 || v < mean {
		t.Fatalf("MKT %f outside [min, max] or below the arithmetic mean %f", v, mean)
	}
}

func TestExtremeTemperaturesStayFinite(t *testing.T) {
	s := []Sample{{TempCMilli: MinTempCMilli, Weight: time.Hour}, {TempCMilli: MaxTempCMilli, Weight: time.Second}}
	v, err := Celsius(s, MaxActivationEnergyJMol)
	if err != nil {
		t.Fatal(err)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) || v < -100 || v > 100 {
		t.Fatalf("MKT = %f", v)
	}
}

func TestErrors(t *testing.T) {
	ok := []Sample{{TempCMilli: 5000, Weight: time.Minute}}
	if _, err := Celsius(nil, 83144); !errors.Is(err, ErrNoWeight) {
		t.Errorf("no samples: %v", err)
	}
	if _, err := Celsius([]Sample{{TempCMilli: 5000}}, 83144); !errors.Is(err, ErrNoWeight) {
		t.Errorf("zero weights: %v", err)
	}
	if _, err := Celsius([]Sample{{TempCMilli: 5000, Weight: -time.Second}}, 83144); err == nil {
		t.Error("negative weight accepted")
	}
	if _, err := Celsius([]Sample{{TempCMilli: MaxTempCMilli + 1, Weight: time.Minute}}, 83144); err == nil {
		t.Error("out-of-bounds temperature accepted")
	}
	for _, e := range []int32{0, MinActivationEnergyJMol - 1, MaxActivationEnergyJMol + 1} {
		if _, err := Celsius(ok, e); err == nil {
			t.Errorf("activation energy %d accepted", e)
		}
	}
}

func TestRoundMilli(t *testing.T) {
	cases := map[float64]int32{8.0: 8000, 7.9995: 8000, -0.0005: -1, 4.4424: 4442, -18.6671: -18667}
	for in, want := range cases {
		if got := RoundMilli(in); got != want {
			t.Errorf("RoundMilli(%v) = %d, want %d", in, got, want)
		}
	}
}
