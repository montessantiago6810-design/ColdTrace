package ingest

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// memSink is an idempotent in-memory Sink keyed like the database.
type memSink struct {
	mu      sync.Mutex
	rows    map[[3]any]Reading
	batches [][]Reading
	failN   int // fail this many calls first
	block   chan struct{}
}

func newMemSink() *memSink { return &memSink{rows: map[[3]any]Reading{}} }

func (s *memSink) WriteBatch(ctx context.Context, rs []Reading) (WriteResult, error) {
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return WriteResult{}, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failN > 0 {
		s.failN--
		return WriteResult{}, errors.New("database unavailable")
	}
	s.batches = append(s.batches, append([]Reading(nil), rs...))
	var res WriteResult
	for _, r := range rs {
		k := [3]any{r.DeviceID, r.Seq, r.MeasuredAt.UnixMicro()}
		if _, dup := s.rows[k]; dup {
			res.Duplicates++
			continue
		}
		s.rows[k] = r
		res.Inserted++
	}
	return res, nil
}

func (s *memSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.rows)
}

func reading(seq int64) Reading {
	return Reading{OrgID: orgID, DeviceID: deviceID, Seq: seq, MeasuredAt: received.Add(time.Duration(seq) * time.Minute), ReceivedAt: received, Source: SourceMQTT}
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met within 5s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func start(t *testing.T, sink Sink, opts Options) (*Ingestor, context.CancelFunc, <-chan error) {
	t.Helper()
	ing := New(sink, opts)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ing.Run(ctx) }()
	t.Cleanup(cancel)
	return ing, cancel, done
}

func TestFullBatchFlushesAndAcksAfterCommit(t *testing.T) {
	sink := newMemSink()
	ing, _, _ := start(t, sink, Options{BatchSize: 3, FlushInterval: time.Hour})
	var acked atomic.Int32
	for seq := range int64(6) {
		if err := ing.Submit(context.Background(), Message{Reading: reading(seq), Ack: func() { acked.Add(1) }}); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, func() bool { return acked.Load() == 6 })
	if len(sink.batches) != 2 || len(sink.batches[0]) != 3 {
		t.Fatalf("batches %d", len(sink.batches))
	}
}

func TestPartialBatchFlushesAfterInterval(t *testing.T) {
	sink := newMemSink()
	ing, _, _ := start(t, sink, Options{BatchSize: 100, FlushInterval: 20 * time.Millisecond})
	var acked atomic.Int32
	_ = ing.Submit(context.Background(), Message{Reading: reading(1), Ack: func() { acked.Add(1) }})
	eventually(t, func() bool { return acked.Load() == 1 })
}

// TestRedeliveredReadingsAreStoredOnce mimics QoS 1 redelivery: the same
// reading arrives again (in the same batch and in a later one).
func TestRedeliveredReadingsAreStoredOnce(t *testing.T) {
	sink := newMemSink()
	ing, cancel, done := start(t, sink, Options{BatchSize: 4, FlushInterval: 10 * time.Millisecond})
	for _, seq := range []int64{1, 2, 2, 3, 1, 3, 3, 4} {
		_ = ing.Submit(context.Background(), Message{Reading: reading(seq)})
	}
	eventually(t, func() bool { return ing.Stats().Inserted+ing.Stats().Duplicates == 8 })
	cancel()
	<-done
	s := ing.Stats()
	if sink.count() != 4 || s.Inserted != 4 || s.Duplicates != 4 || s.Received != 8 {
		t.Fatalf("rows %d stats %+v", sink.count(), s)
	}
}

// TestFailedWriteIsRetriedAndOnlyThenAcked: while the database fails,
// nothing is acknowledged; the batch is retried, never dropped.
func TestFailedWriteIsRetriedAndOnlyThenAcked(t *testing.T) {
	sink := newMemSink()
	sink.failN = 3
	ing, _, _ := start(t, sink, Options{BatchSize: 2, FlushInterval: time.Hour, RetryMin: time.Millisecond, RetryMax: 4 * time.Millisecond})
	var acked atomic.Int32
	for seq := range int64(2) {
		_ = ing.Submit(context.Background(), Message{Reading: reading(seq), Ack: func() { acked.Add(1) }})
	}
	eventually(t, func() bool { return acked.Load() == 2 })
	if s := ing.Stats(); s.WriteErrors != 3 || s.Inserted != 2 {
		t.Fatalf("stats %+v", s)
	}
}

// TestBackpressure: a stuck database fills the queue and Submit blocks
// instead of buffering without bound.
func TestBackpressure(t *testing.T) {
	sink := newMemSink()
	sink.block = make(chan struct{})
	ing, _, _ := start(t, sink, Options{BatchSize: 2, FlushInterval: time.Hour})

	accepted := 0
	for seq := range int64(20) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		err := ing.Submit(ctx, Message{Reading: reading(seq)})
		cancel()
		if errors.Is(err, ErrStopped) {
			break
		}
		accepted++
	}
	// One batch is being written, plus a queue of 2 × BatchSize.
	if accepted != 2+4 {
		t.Fatalf("accepted %d messages while the sink was blocked, want 6", accepted)
	}
	close(sink.block)
	eventually(t, func() bool { return sink.count() == accepted })
}

// TestShutdownFlushesQueuedReadings: readings collected before the stop
// are written; with a dead database they stay unacknowledged.
func TestShutdownFlushesQueuedReadings(t *testing.T) {
	sink := newMemSink()
	ing, cancel, done := start(t, sink, Options{BatchSize: 100, FlushInterval: time.Hour})
	var acked atomic.Int32
	for seq := range int64(5) {
		_ = ing.Submit(context.Background(), Message{Reading: reading(seq), Ack: func() { acked.Add(1) }})
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if acked.Load() != 5 || sink.count() != 5 {
		t.Fatalf("acked %d stored %d", acked.Load(), sink.count())
	}

	dead := newMemSink()
	dead.failN = 1 << 30
	ing2, cancel2, done2 := start(t, dead, Options{BatchSize: 100, FlushInterval: time.Hour, RetryMin: time.Millisecond, ShutdownTimeout: 50 * time.Millisecond})
	acked.Store(0)
	_ = ing2.Submit(context.Background(), Message{Reading: reading(1), Ack: func() { acked.Add(1) }})
	cancel2()
	<-done2
	if acked.Load() != 0 {
		t.Fatal("a reading that was never stored must not be acknowledged")
	}
}
