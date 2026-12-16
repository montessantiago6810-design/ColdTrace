package ingest

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"testing"
	"time"
)

// Process chaos (D74) for the ingest path: the ingestor is killed again
// and again while the database fails at random, and a QoS 1 broker
// redelivers whatever was not acknowledged. The guarantees in
// docs/ingestion.md must hold throughout:
//
//   - a message is acknowledged only after its reading is committed;
//   - every distinct reading is stored exactly once in the end;
//   - nothing is lost, whatever the timing of the kills.

// chaosSink is an idempotent sink that fails at random and remembers
// which readings were committed.
type chaosSink struct {
	*memSink
	rngMu    sync.Mutex
	rng      *rand.Rand
	failRate float64
}

func (s *chaosSink) WriteBatch(ctx context.Context, rs []Reading) (WriteResult, error) {
	s.rngMu.Lock()
	fail := s.rng.Float64() < s.failRate
	s.rngMu.Unlock()
	if fail {
		return WriteResult{}, errors.New("connection reset by peer")
	}
	return s.memSink.WriteBatch(ctx, rs)
}

func (s *chaosSink) stored(r Reading) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.rows[[3]any{r.DeviceID, r.Seq, r.MeasuredAt.UnixMicro()}]
	return ok
}

// fakeBroker keeps every published message until it is acknowledged and
// delivers unacknowledged ones again to the next subscriber.
type fakeBroker struct {
	mu      sync.Mutex
	pending map[int]Reading // message id → reading
	acks    map[int]int
}

func TestIngestSurvivesRepeatedCrashes(t *testing.T) {
	for seed := range uint64(8) {
		t.Run("", func(t *testing.T) { runCrashRounds(t, seed) })
	}
}

func runCrashRounds(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x5eed))
	sink := &chaosSink{memSink: newMemSink(), rng: rand.New(rand.NewPCG(seed, 1)), failRate: 0.3}
	b := &fakeBroker{pending: map[int]Reading{}, acks: map[int]int{}}

	// 400 messages from 4 devices; about one in ten is a device resend
	// (same reading, new message), as after a lost PUBACK on the device.
	distinct := map[[3]any]bool{}
	for id := range 400 {
		r := reading(int64(id))
		r.DeviceID[15] = byte(id % 4)
		if id > 0 && rng.IntN(10) == 0 {
			r = b.pending[id-1]
		}
		b.pending[id] = r
		distinct[[3]any{r.DeviceID, r.Seq, r.MeasuredAt.UnixMicro()}] = true
	}

	var violations []string
	var vmu sync.Mutex
	for round := 0; ; round++ {
		b.mu.Lock()
		queue := make([]int, 0, len(b.pending))
		for id := range b.pending {
			queue = append(queue, id)
		}
		b.mu.Unlock()
		if len(queue) == 0 {
			break
		}
		if round > 200 {
			t.Fatalf("seed %d: %d messages still unacknowledged after 200 restarts", seed, len(queue))
		}
		rng.Shuffle(len(queue), func(i, j int) { queue[i], queue[j] = queue[j], queue[i] })

		ing := New(sink, Options{
			BatchSize: 1 + rng.IntN(40), FlushInterval: time.Millisecond,
			RetryMin: 100 * time.Microsecond, RetryMax: time.Millisecond,
			ShutdownTimeout: time.Duration(rng.IntN(3)) * time.Millisecond,
		})
		ctx, kill := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- ing.Run(ctx) }()

		// Kill the process after a random share of the deliveries.
		killAfter := rng.IntN(len(queue) + 1)
		for k, id := range queue {
			if k == killAfter {
				break
			}
			b.mu.Lock()
			r := b.pending[id]
			b.mu.Unlock()
			ack := func() {
				// Acknowledged means committed.
				if !sink.stored(r) {
					vmu.Lock()
					violations = append(violations, "acked before commit")
					vmu.Unlock()
				}
				b.mu.Lock()
				b.acks[id]++
				delete(b.pending, id)
				b.mu.Unlock()
			}
			if err := ing.Submit(ctx, Message{Reading: r, Ack: ack}); err != nil {
				break
			}
		}
		if rng.IntN(2) == 0 {
			time.Sleep(time.Duration(rng.IntN(3)) * time.Millisecond)
		}
		kill()
		if err := <-done; err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("seed %d round %d: run: %v", seed, round, err)
		}
	}

	if len(violations) > 0 {
		t.Fatalf("seed %d: %d violations, first: %s", seed, len(violations), violations[0])
	}
	if got := sink.count(); got != len(distinct) {
		t.Fatalf("seed %d: stored %d readings, want %d distinct", seed, got, len(distinct))
	}
	for id, n := range b.acks {
		if n != 1 {
			t.Fatalf("seed %d: message %d acknowledged %d times", seed, id, n)
		}
	}
}
