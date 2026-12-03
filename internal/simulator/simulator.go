// Package simulator generates a deterministic stream of sensor readings
// for a fleet of devices, with the faults real fleets produce: duplicate
// deliveries, gaps, clocks running ahead and readings arriving out of
// order. The same Config and seed always produce the same stream.
package simulator

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
)

// Faults are injected per device and tick. Rates are probabilities in [0, 1].
type Faults struct {
	// DuplicateRate: a reading is sent a second time, 0–2 ticks later.
	DuplicateRate float64
	// GapRate: the device goes silent for GapTicks ticks. Readings in a gap
	// are lost (their seq numbers are skipped), as when a sensor fails.
	GapRate  float64
	GapTicks int
	// ReorderRate: a reading is held back 1–ReorderMaxDelay ticks, so later
	// readings of the same device arrive first.
	ReorderRate     float64
	ReorderMaxDelay int
	// SkewedDevices run their clock Skew ahead of real time (the first
	// SkewedDevices devices of the fleet).
	SkewedDevices int
	Skew          time.Duration
	// DoorOpenRate: a door opens for 2–6 ticks and the temperature climbs.
	DoorOpenRate float64
}

// Config describes a run.
type Config struct {
	Devices  int
	Seed     uint64
	Start    time.Time
	Interval time.Duration
	Ticks    int
	Faults   Faults
}

// Validate reports every invalid setting.
func (c Config) Validate() error {
	var errs []error
	if c.Devices < 1 || c.Devices > 10_000 {
		errs = append(errs, fmt.Errorf("devices: must be 1–10000, got %d", c.Devices))
	}
	if c.Interval < time.Second || c.Interval > time.Hour {
		errs = append(errs, fmt.Errorf("interval: must be 1s–1h, got %s", c.Interval))
	}
	if c.Ticks < 1 || c.Ticks > 1_000_000 {
		errs = append(errs, fmt.Errorf("ticks: must be 1–1000000, got %d", c.Ticks))
	}
	f := c.Faults
	rates := []struct {
		name string
		r    float64
	}{{"duplicate rate", f.DuplicateRate}, {"gap rate", f.GapRate}, {"reorder rate", f.ReorderRate}, {"door open rate", f.DoorOpenRate}}
	for _, x := range rates {
		if x.r < 0 || x.r > 1 {
			errs = append(errs, fmt.Errorf("%s: must be in [0, 1], got %g", x.name, x.r))
		}
	}
	if f.GapRate > 0 && f.GapTicks < 1 {
		errs = append(errs, errors.New("gap ticks: must be at least 1 when gaps are enabled"))
	}
	if f.ReorderRate > 0 && f.ReorderMaxDelay < 1 {
		errs = append(errs, errors.New("reorder max delay: must be at least 1 when reordering is enabled"))
	}
	if f.SkewedDevices < 0 || f.SkewedDevices > c.Devices {
		errs = append(errs, fmt.Errorf("skewed devices: must be 0–%d, got %d", c.Devices, f.SkewedDevices))
	}
	if f.Skew < 0 || f.Skew >= ingest.MaxFutureSkew {
		errs = append(errs, fmt.Errorf("skew: must be in [0, %s), got %s", ingest.MaxFutureSkew, f.Skew))
	}
	return errors.Join(errs...)
}

// Kind says why a message was emitted.
type Kind string

// Message kinds.
const (
	KindOnTime    Kind = "on_time"
	KindDelayed   Kind = "delayed"
	KindDuplicate Kind = "duplicate"
)

// Message is one publish: the device index in the fleet and its payload.
type Message struct {
	Device  int
	Kind    Kind
	Payload ingest.Payload
}

// Summary counts a finished run.
type Summary struct {
	Generated  int // distinct readings measured
	Lost       int // readings skipped by gaps (never sent)
	Sent       int // messages emitted, duplicates included
	Duplicates int
	Delayed    int
}

type device struct {
	seq          int64
	tempCMilli   int32
	baseline     int32
	battery      int16
	gapLeft      int
	doorLeft     int
	clockOffset  time.Duration
	batteryDrain float64
}

// Generator yields the messages of each tick in a fixed order.
type Generator struct {
	cfg     Config
	rng     *rand.Rand
	devices []device
	tick    int
	pending map[int][]Message
	summary Summary
}

// New returns a Generator for cfg.
func New(cfg Config) (*Generator, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	g := &Generator{
		cfg:     cfg,
		rng:     rand.New(rand.NewPCG(cfg.Seed, cfg.Seed^0x9e3779b97f4a7c15)), //nolint:gosec // deterministic test data, not secrets
		devices: make([]device, cfg.Devices),
		pending: map[int][]Message{},
	}
	for i := range g.devices {
		base := 3000 + g.rng.Int32N(3001) // 3.0–6.0 °C
		g.devices[i] = device{
			seq: int64(g.rng.IntN(1000)), tempCMilli: base, baseline: base,
			battery:      int16(60 + g.rng.IntN(41)), //nolint:gosec // 60–100 fits int16
			batteryDrain: 0.002 + g.rng.Float64()*0.004,
		}
		if i < cfg.Faults.SkewedDevices {
			g.devices[i].clockOffset = cfg.Faults.Skew
		}
	}
	return g, nil
}

// Done reports whether every tick has been generated and every delayed
// message emitted.
func (g *Generator) Done() bool { return g.tick >= g.cfg.Ticks && len(g.pending) == 0 }

// Tick returns the real time of the current tick and the messages to send
// at it, then advances. Ticks after the last measuring tick only release
// delayed messages.
func (g *Generator) Tick() (time.Time, []Message) {
	at := g.cfg.Start.Add(time.Duration(g.tick) * g.cfg.Interval)
	if g.tick < g.cfg.Ticks {
		for i := range g.devices {
			g.measure(i, at)
		}
	}
	out := g.pending[g.tick]
	delete(g.pending, g.tick)
	g.tick++
	g.summary.Sent += len(out)
	return at, out
}

// Summary returns the counts so far.
func (g *Generator) Summary() Summary { return g.summary }

func (g *Generator) measure(i int, at time.Time) {
	d := &g.devices[i]
	f := g.cfg.Faults
	d.seq++

	// Physics first, so a gap does not change the rest of the stream.
	if d.doorLeft == 0 && g.chance(f.DoorOpenRate) {
		d.doorLeft = 2 + g.rng.IntN(5)
	}
	door := d.doorLeft > 0
	if door {
		d.doorLeft--
		d.tempCMilli += 250 + g.rng.Int32N(250)
	} else {
		d.tempCMilli += (d.baseline - d.tempCMilli) / 4 // reefer pulls back to baseline
		d.tempCMilli += g.rng.Int32N(201) - 100
	}
	d.tempCMilli = min(max(d.tempCMilli, ingest.MinTempCMilli), ingest.MaxTempCMilli)
	if g.rng.Float64() < d.batteryDrain && d.battery > 0 {
		d.battery--
	}

	if d.gapLeft == 0 && g.chance(f.GapRate) {
		d.gapLeft = f.GapTicks
	}
	if d.gapLeft > 0 {
		d.gapLeft--
		g.summary.Generated++
		g.summary.Lost++
		return
	}

	seq, temp, battery := d.seq, d.tempCMilli, d.battery
	measured := at.Add(d.clockOffset).UTC().Format(time.RFC3339Nano)
	p := ingest.Payload{Seq: &seq, MeasuredAt: &measured, TempCMilli: &temp, DoorOpen: &door, BatteryPct: &battery}
	g.summary.Generated++

	emitAt, kind := g.tick, KindOnTime
	if g.chance(f.ReorderRate) {
		emitAt += 1 + g.rng.IntN(f.ReorderMaxDelay)
		kind = KindDelayed
		g.summary.Delayed++
	}
	g.pending[emitAt] = append(g.pending[emitAt], Message{Device: i, Kind: kind, Payload: p})
	if g.chance(f.DuplicateRate) {
		dupAt := emitAt + g.rng.IntN(3)
		g.pending[dupAt] = append(g.pending[dupAt], Message{Device: i, Kind: KindDuplicate, Payload: p})
		g.summary.Duplicates++
	}
}

func (g *Generator) chance(p float64) bool {
	return p > 0 && g.rng.Float64() < p
}
