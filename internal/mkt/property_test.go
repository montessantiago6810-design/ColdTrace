package mkt

import (
	"math"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// Tolerance for float comparisons: far below one milli-degree.
const tol = 1e-9

func genSamples(t *rapid.T) []Sample {
	sample := rapid.Custom(func(t *rapid.T) Sample {
		return Sample{
			TempCMilli: int32(rapid.IntRange(MinTempCMilli, MaxTempCMilli).Draw(t, "temp")),
			Weight:     time.Duration(rapid.Int64Range(0, 30*24*3600).Draw(t, "weightSec")) * time.Second,
		}
	})
	s := rapid.SliceOfN(sample, 1, 40).Draw(t, "samples")
	// At least one sample covers time.
	s[0].Weight += time.Second
	return s
}

func genEnergy(t *rapid.T) int32 {
	return int32(rapid.IntRange(MinActivationEnergyJMol, MaxActivationEnergyJMol).Draw(t, "activationEnergy"))
}

func mustCelsius(t *rapid.T, s []Sample, e int32) float64 {
	v, err := Celsius(s, e)
	if err != nil {
		t.Fatalf("Celsius: %v", err)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		t.Fatalf("Celsius = %v", v)
	}
	return v
}

// MKT lies between the coldest and warmest covering sample and is never
// below the time-weighted arithmetic mean (heat counts more than cold).
func TestPropertyBoundedByRangeAndAboveMean(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s, e := genSamples(t), genEnergy(t)
		v := mustCelsius(t, s, e)
		lo, hi := math.Inf(1), math.Inf(-1)
		var weighted, total float64
		for _, x := range s {
			if x.Weight == 0 {
				continue
			}
			c := float64(x.TempCMilli) / 1000
			lo, hi = math.Min(lo, c), math.Max(hi, c)
			weighted += c * float64(x.Weight)
			total += float64(x.Weight)
		}
		if v < lo-tol || v > hi+tol {
			t.Fatalf("MKT %v outside [%v, %v]", v, lo, hi)
		}
		if mean := weighted / total; v < mean-1e-6 {
			t.Fatalf("MKT %v below the arithmetic mean %v", v, mean)
		}
		if r := RoundMilli(v); r < int32(math.Round(lo*1000)) || r > int32(math.Round(hi*1000)) {
			t.Fatalf("rounded MKT %d outside the sample range", r)
		}
	})
}

// A constant series has that temperature as its MKT, whatever the weights.
func TestPropertyConstantSeries(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s, e := genSamples(t), genEnergy(t)
		c := s[0].TempCMilli
		for i := range s {
			s[i].TempCMilli = c
		}
		if got := RoundMilli(mustCelsius(t, s, e)); got != c {
			t.Fatalf("constant %d m°C gives MKT %d", c, got)
		}
	})
}

// Only the shares of time matter: scaling every weight by the same factor
// gives the same MKT, and so does adding zero-weight samples.
func TestPropertyOnlyTimeSharesMatter(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s, e := genSamples(t), genEnergy(t)
		// 40 samples × 30 days × 50 stays below the int64 nanosecond limit.
		k := time.Duration(rapid.IntRange(2, 50).Draw(t, "factor"))
		scaled := make([]Sample, 0, len(s)+1)
		for _, x := range s {
			scaled = append(scaled, Sample{TempCMilli: x.TempCMilli, Weight: x.Weight * k})
		}
		scaled = append(scaled, Sample{TempCMilli: int32(rapid.IntRange(MinTempCMilli, MaxTempCMilli).Draw(t, "ignored"))})
		a, b := mustCelsius(t, s, e), mustCelsius(t, scaled, e)
		if math.Abs(a-b) > tol {
			t.Fatalf("scaling weights by %d changed MKT %v → %v", k, a, b)
		}
	})
}

// Warming one sample never lowers the MKT.
func TestPropertyMonotoneInTemperature(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s, e := genSamples(t), genEnergy(t)
		i := rapid.IntRange(0, len(s)-1).Draw(t, "index")
		warmer := append([]Sample(nil), s...)
		warmer[i].TempCMilli = int32(rapid.IntRange(int(s[i].TempCMilli), MaxTempCMilli).Draw(t, "warmer"))
		if a, b := mustCelsius(t, s, e), mustCelsius(t, warmer, e); b < a-tol {
			t.Fatalf("warming sample %d lowered MKT %v → %v", i, a, b)
		}
	})
}

// Weights that add up past the int64 nanosecond range are refused instead
// of wrapping around into a negative total (which gave NaN).
func TestTotalWeightOverflow(t *testing.T) {
	s := []Sample{{TempCMilli: 5000, Weight: math.MaxInt64 - 10}, {TempCMilli: 6000, Weight: 11}}
	if v, err := Celsius(s, 83144); err == nil {
		t.Fatalf("Celsius = %v, want an overflow error", v)
	}
	s[1].Weight = 10
	if _, err := Celsius(s, 83144); err != nil {
		t.Fatalf("total exactly MaxInt64: %v", err)
	}
}
