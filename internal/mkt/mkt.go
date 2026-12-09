// Package mkt computes the time-weighted mean kinetic temperature (MKT)
// of a temperature series:
//
//	T_mk = (ΔH/R) / −ln( Σ wᵢ · e^(−ΔH / (R·Tᵢ)) )
//
// with Tᵢ in kelvin and wᵢ the share of the total time each sample
// covers. The package is pure: no clock, no I/O and a fixed summation
// order, so the same samples always give the same value.
package mkt

import (
	"errors"
	"fmt"
	"math"
	"time"
)

// GasConstant is R in J/(mol·K) (CODATA 2018, exact).
const GasConstant = 8.314462618

// KelvinOffset converts °C to K.
const KelvinOffset = 273.15

// Bounds of the inputs, matching the profile and reading limits.
const (
	MinTempCMilli           = -100_000
	MaxTempCMilli           = 100_000
	MinActivationEnergyJMol = 20_000
	MaxActivationEnergyJMol = 300_000
)

// ErrNoWeight means no sample covers any time, so there is nothing to
// average.
var ErrNoWeight = errors.New("mkt: no sample has a positive weight")

// Sample is one temperature held for Weight.
type Sample struct {
	TempCMilli int32
	Weight     time.Duration
}

// Celsius returns the MKT of the samples in °C. Samples with a zero
// weight are ignored; negative weights, a total weight beyond
// math.MaxInt64 (about 292 years), temperatures or activation energies
// outside the bounds are errors.
func Celsius(samples []Sample, activationEnergyJPerMol int32) (float64, error) {
	if activationEnergyJPerMol < MinActivationEnergyJMol || activationEnergyJPerMol > MaxActivationEnergyJMol {
		return 0, fmt.Errorf("mkt: activation energy %d J/mol outside [%d, %d]",
			activationEnergyJPerMol, MinActivationEnergyJMol, MaxActivationEnergyJMol)
	}
	var total int64
	for i, s := range samples {
		if s.Weight < 0 {
			return 0, fmt.Errorf("mkt: sample %d has a negative weight", i)
		}
		if s.TempCMilli < MinTempCMilli || s.TempCMilli > MaxTempCMilli {
			return 0, fmt.Errorf("mkt: sample %d temperature %d m°C out of bounds", i, s.TempCMilli)
		}
		if int64(s.Weight) > math.MaxInt64-total {
			return 0, fmt.Errorf("mkt: total weight overflows at sample %d", i)
		}
		total += int64(s.Weight)
	}
	if total == 0 {
		return 0, ErrNoWeight
	}

	ratio := float64(activationEnergyJPerMol) / GasConstant // ΔH/R in K

	// ln Σ wᵢ·e^(xᵢ) with xᵢ = −(ΔH/R)/Tᵢ, computed as m + ln Σ wᵢ·e^(xᵢ−m)
	// (m = max xᵢ) so the terms never underflow. The explicit float64()
	// conversions keep the compiler from fusing multiply-adds, which
	// would change the last bits on some architectures.
	exponents := make([]float64, len(samples))
	m := math.Inf(-1)
	for i, s := range samples {
		if s.Weight == 0 {
			continue
		}
		kelvin := float64(float64(s.TempCMilli)/1000) + KelvinOffset
		exponents[i] = -ratio / kelvin
		m = math.Max(m, exponents[i])
	}
	var sum float64
	for i, s := range samples {
		if s.Weight == 0 {
			continue
		}
		w := float64(s.Weight) / float64(total)
		sum = float64(sum + float64(w*math.Exp(exponents[i]-m)))
	}
	lnSum := m + math.Log(sum)
	return ratio/-lnSum - KelvinOffset, nil
}

// RoundMilli rounds a temperature in °C to whole milli-degrees, halves
// away from zero. Rule results compare the rounded value, so a series
// sitting exactly on a limit does not breach it through float noise.
func RoundMilli(c float64) int32 {
	return int32(math.Round(c * 1000))
}
