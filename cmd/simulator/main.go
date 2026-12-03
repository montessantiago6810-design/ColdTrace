// Command simulator drives a fake sensor fleet for local development.
//
//	simulator register -api http://127.0.0.1:8080 -email devi@nordic-pharma.example -org nordic-pharma -devices 20 -fleet .sim/fleet.json
//	simulator run -fleet .sim/fleet.json -mqtt tcp://127.0.0.1:1883 -ticks 60 -duplicates 0.05 -reorder 0.05
//	simulator run -fleet .sim/fleet.json -print        # JSON lines on stdout, no broker
//
// register signs in as a device admin (password from COLDTRACE_SIM_PASSWORD,
// else COLDTRACE_DEMO_PASSWORD), registers simulated devices through the
// API and writes their one-time broker credentials to the fleet file
// (mode 0600, git-ignored under .sim/). run publishes readings as those
// devices, with QoS 1, through the same broker ACLs as real sensors.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/montessantiago6810-design/coldtrace/internal/simulator"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	if err := run(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "coldtrace simulator:", err)
		os.Exit(1)
	}
}

func run(cmd string, args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch cmd {
	case "register":
		return register(ctx, args)
	case "run":
		return runFleet(ctx, args, os.Stdout)
	default:
		usage()
		return nil
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: simulator register|run [flags]  (simulator <command> -h for flags)")
	os.Exit(2)
}

func register(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("register", flag.ExitOnError)
	api := fs.String("api", "http://127.0.0.1:8080", "ColdTrace API base URL")
	email := fs.String("email", "devi@nordic-pharma.example", "device admin account")
	org := fs.String("org", "nordic-pharma", "organization slug")
	n := fs.Int("devices", 10, "number of devices to register")
	prefix := fs.String("prefix", "SIM", "serial prefix; serials are <prefix>-0001, …")
	fleetPath := fs.String("fleet", ".sim/fleet.json", "fleet file to write (0600)")
	_ = fs.Parse(args)

	password := os.Getenv("COLDTRACE_SIM_PASSWORD")
	if password == "" {
		password = os.Getenv("COLDTRACE_DEMO_PASSWORD")
	}
	if password == "" {
		return errors.New("set COLDTRACE_SIM_PASSWORD (or COLDTRACE_DEMO_PASSWORD) to the device admin's password")
	}
	if *n < 1 || *n > 1000 {
		return fmt.Errorf("-devices: must be 1–1000, got %d", *n)
	}
	fleet, err := simulator.RegisterFleet(ctx, simulator.RegisterOptions{
		APIURL: *api, Email: *email, Password: password, OrgSlug: *org, Devices: *n, SerialPrefix: *prefix,
	})
	if err != nil {
		return err
	}
	if err := simulator.WriteFleet(*fleetPath, fleet); err != nil {
		return err
	}
	fmt.Printf("registered %d devices in %s; credentials written to %s\n", len(fleet.Devices), *org, *fleetPath)
	return nil
}

func runFleet(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	fleetPath := fs.String("fleet", ".sim/fleet.json", "fleet file written by register")
	broker := fs.String("mqtt", "tcp://127.0.0.1:1883", "broker URL")
	print := fs.Bool("print", false, "write messages as JSON lines to stdout instead of publishing")
	seed := fs.Uint64("seed", 1, "random seed; the same seed and flags give the same stream")
	start := fs.String("start", "", "measuring start time (RFC 3339); default: now minus ticks × interval")
	interval := fs.Duration("interval", time.Minute, "measuring interval")
	ticks := fs.Int("ticks", 60, "readings per device")
	tickDelay := fs.Duration("tick-delay", 0, "real time between ticks (0 = as fast as possible)")
	dup := fs.Float64("duplicates", 0, "probability a reading is sent twice")
	gaps := fs.Float64("gaps", 0, "probability per device and tick that a gap starts")
	gapTicks := fs.Int("gap-ticks", 10, "length of a gap in ticks")
	reorder := fs.Float64("reorder", 0, "probability a reading is delayed")
	reorderDelay := fs.Int("reorder-max-delay", 3, "maximum delay of a reordered reading, in ticks")
	skewed := fs.Int("skewed-devices", 0, "devices whose clock runs ahead")
	skew := fs.Duration("skew", 3*time.Minute, "how far ahead skewed clocks run")
	door := fs.Float64("door-open", 0.01, "probability per device and tick that a door opens")
	_ = fs.Parse(args)

	fleet, err := simulator.ReadFleet(*fleetPath)
	if err != nil {
		return err
	}
	cfg := simulator.Config{
		Devices: len(fleet.Devices), Seed: *seed, Interval: *interval, Ticks: *ticks,
		Faults: simulator.Faults{
			DuplicateRate: *dup, GapRate: *gaps, GapTicks: *gapTicks, ReorderRate: *reorder, ReorderMaxDelay: *reorderDelay,
			SkewedDevices: *skewed, Skew: *skew, DoorOpenRate: *door,
		},
	}
	if *start == "" {
		cfg.Start = time.Now().UTC().Add(-time.Duration(*ticks) * *interval).Truncate(time.Second)
	} else if cfg.Start, err = time.Parse(time.RFC3339, *start); err != nil {
		return fmt.Errorf("-start: %w", err)
	}
	gen, err := simulator.New(cfg)
	if err != nil {
		return err
	}

	var pub publisher
	if *print {
		pub = &linePublisher{enc: json.NewEncoder(stdout), fleet: fleet}
	} else {
		mp, err := connectFleet(ctx, *broker, fleet)
		if err != nil {
			return err
		}
		defer mp.close()
		pub = mp
	}

	for !gen.Done() {
		_, msgs := gen.Tick()
		for _, m := range msgs {
			if err := pub.publish(m); err != nil {
				return err
			}
		}
		if err := pub.flush(); err != nil {
			return err
		}
		if *tickDelay > 0 {
			select {
			case <-time.After(*tickDelay):
			case <-ctx.Done():
				return ctx.Err()
			}
		} else if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	s := gen.Summary()
	fmt.Fprintf(os.Stderr, "measured %d readings: sent %d messages (%d duplicates, %d delayed), %d lost in gaps\n",
		s.Generated, s.Sent, s.Duplicates, s.Delayed, s.Lost)
	return nil
}

type publisher interface {
	publish(simulator.Message) error
	flush() error
}

type linePublisher struct {
	enc   *json.Encoder
	fleet simulator.Fleet
}

func (p *linePublisher) publish(m simulator.Message) error {
	return p.enc.Encode(struct {
		Topic   string         `json:"topic"`
		Kind    simulator.Kind `json:"kind"`
		Payload any            `json:"payload"`
	}{p.fleet.Devices[m.Device].ReadingsTopic, m.Kind, m.Payload})
}

func (p *linePublisher) flush() error { return nil }

type mqttPublisher struct {
	clients []mqtt.Client
	fleet   simulator.Fleet
	tokens  []mqtt.Token
}

// connectFleet opens one connection per device with its own credentials,
// exactly as a sensor would.
func connectFleet(ctx context.Context, url string, fleet simulator.Fleet) (*mqttPublisher, error) {
	p := &mqttPublisher{fleet: fleet}
	for _, d := range fleet.Devices {
		if ctx.Err() != nil {
			p.close()
			return nil, ctx.Err()
		}
		opts := mqtt.NewClientOptions().AddBroker(url).
			SetClientID(d.ClientID).SetUsername(d.Username).SetPassword(d.Password).
			SetCleanSession(true).SetConnectTimeout(10 * time.Second).SetAutoReconnect(true)
		c := mqtt.NewClient(opts)
		tok := c.Connect()
		if !tok.WaitTimeout(10*time.Second) || tok.Error() != nil {
			p.close()
			return nil, fmt.Errorf("connect device %s: %w", d.Serial, errors.Join(tok.Error(), errors.New("connect failed or timed out")))
		}
		p.clients = append(p.clients, c)
	}
	return p, nil
}

func (p *mqttPublisher) publish(m simulator.Message) error {
	body, err := json.Marshal(m.Payload)
	if err != nil {
		return err
	}
	p.tokens = append(p.tokens, p.clients[m.Device].Publish(p.fleet.Devices[m.Device].ReadingsTopic, 1, false, body))
	return nil
}

// flush waits for the broker's PUBACK of every message of the tick.
func (p *mqttPublisher) flush() error {
	for _, t := range p.tokens {
		if !t.WaitTimeout(30 * time.Second) {
			return errors.New("publish: no PUBACK within 30s")
		}
		if err := t.Error(); err != nil {
			return fmt.Errorf("publish: %w", err)
		}
	}
	p.tokens = p.tokens[:0]
	return nil
}

func (p *mqttPublisher) close() {
	for _, c := range p.clients {
		c.Disconnect(250)
	}
}
