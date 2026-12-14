package ingest

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// WriteResult counts what happened to the readings of one batch.
type WriteResult struct {
	// Inserted readings are new.
	Inserted int
	// Duplicates were already stored (or repeated within the batch).
	Duplicates int
	// UnknownDevice readings name a device that does not exist in that
	// organization or has been revoked. They are dropped.
	UnknownDevice int
}

// Sink stores a batch in one transaction. It must be idempotent: writing
// the same readings again changes nothing.
type Sink interface {
	WriteBatch(ctx context.Context, readings []Reading) (WriteResult, error)
}

// Message is a decoded reading plus the acknowledgement of the transport
// message it came from. Ack is called only after the reading is committed.
type Message struct {
	Reading Reading
	Ack     func()
}

// Options tune batching and retries.
type Options struct {
	// BatchSize flushes when this many readings are waiting (default 500).
	BatchSize int
	// FlushInterval flushes a partial batch this long after its first
	// reading arrived (default 250ms).
	FlushInterval time.Duration
	// RetryMin / RetryMax bound the backoff after a failed write
	// (defaults 100ms and 5s). A failed batch is retried, never dropped.
	RetryMin, RetryMax time.Duration
	// ShutdownTimeout bounds the last flush after Run's context ends
	// (default 5s). Unflushed messages stay unacknowledged and the broker
	// delivers them again.
	ShutdownTimeout time.Duration
	Logger          *slog.Logger
	// MeterProvider / TracerProvider default to the otel globals.
	MeterProvider  metric.MeterProvider
	TracerProvider trace.TracerProvider
	// Now is the clock used for the ingest lag (default time.Now).
	Now func() time.Time
}

func (o *Options) defaults() {
	if o.BatchSize <= 0 {
		o.BatchSize = 500
	}
	if o.FlushInterval <= 0 {
		o.FlushInterval = 250 * time.Millisecond
	}
	if o.RetryMin <= 0 {
		o.RetryMin = 100 * time.Millisecond
	}
	if o.RetryMax < o.RetryMin {
		o.RetryMax = max(5*time.Second, o.RetryMin)
	}
	if o.ShutdownTimeout <= 0 {
		o.ShutdownTimeout = 5 * time.Second
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.MeterProvider == nil {
		o.MeterProvider = otel.GetMeterProvider()
	}
	if o.TracerProvider == nil {
		o.TracerProvider = otel.GetTracerProvider()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

// Stats are cumulative counters.
type Stats struct {
	Received, Inserted, Duplicates, UnknownDevice, Rejected, Batches, WriteErrors int64
}

// Ingestor batches messages into a Sink.
type Ingestor struct {
	sink Sink
	opts Options
	in   chan Message

	received, inserted, duplicates, unknown, rejected, batches, writeErrors atomic.Int64

	tracer        trace.Tracer
	readings      metric.Int64Counter
	lag           metric.Float64Histogram
	batchDuration metric.Float64Histogram
}

const instrumentation = "github.com/montessantiago6810-design/coldtrace/internal/ingest"

var (
	outcomeInserted  = metric.WithAttributes(attribute.String("outcome", "inserted"))
	outcomeDuplicate = metric.WithAttributes(attribute.String("outcome", "duplicate"))
	outcomeDropped   = metric.WithAttributes(attribute.String("outcome", "dropped"))
	outcomeRejected  = metric.WithAttributes(attribute.String("outcome", "rejected"))
)

// New returns an Ingestor. Call Run to start it.
func New(sink Sink, opts Options) *Ingestor {
	opts.defaults()
	i := &Ingestor{sink: sink, opts: opts, in: make(chan Message, 2*opts.BatchSize)}
	meter := opts.MeterProvider.Meter(instrumentation)
	// Instrument creation only fails for invalid names, which are constants.
	i.readings, _ = meter.Int64Counter("coldtrace.ingest.readings",
		metric.WithDescription("Readings by outcome: inserted, duplicate, dropped (unknown or revoked device), rejected (invalid message)."),
		metric.WithUnit("{reading}"))
	i.lag, _ = meter.Float64Histogram("coldtrace.ingest.lag",
		metric.WithDescription("Time from a reading's measurement to its commit."), metric.WithUnit("s"))
	i.batchDuration, _ = meter.Float64Histogram("coldtrace.ingest.batch.duration",
		metric.WithDescription("Time to store one batch, retries included."), metric.WithUnit("s"))
	i.tracer = opts.TracerProvider.Tracer(instrumentation)
	return i
}

// ErrStopped is returned by Submit once the ingestor no longer accepts work.
var ErrStopped = errors.New("ingest: stopped")

// Submit queues a message. It blocks while the queue is full, which is how
// a slow database pushes back on the broker connection. It returns
// ErrStopped (without acking) when ctx ends first.
func (i *Ingestor) Submit(ctx context.Context, m Message) error {
	select {
	case i.in <- m:
		i.received.Add(1)
		return nil
	case <-ctx.Done():
		return ErrStopped
	}
}

// Reject records a message that failed validation. The caller acks it:
// redelivering a malformed payload would never succeed.
func (i *Ingestor) Reject() {
	i.rejected.Add(1)
	i.readings.Add(context.Background(), 1, outcomeRejected)
}

// Stats returns the counters.
func (i *Ingestor) Stats() Stats {
	return Stats{
		Received: i.received.Load(), Inserted: i.inserted.Load(), Duplicates: i.duplicates.Load(),
		UnknownDevice: i.unknown.Load(), Rejected: i.rejected.Load(), Batches: i.batches.Load(),
		WriteErrors: i.writeErrors.Load(),
	}
}

// Run collects and flushes batches until ctx ends, then flushes what is
// already queued (bounded by ShutdownTimeout) and returns.
func (i *Ingestor) Run(ctx context.Context) error {
	batch := make([]Message, 0, i.opts.BatchSize)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()

	flush := func(fctx context.Context) error {
		if len(batch) == 0 {
			return nil
		}
		if err := i.flush(fctx, batch); err != nil {
			return err // keep the batch for drain
		}
		batch = batch[:0]
		timer.Stop()
		return nil
	}

	for {
		select {
		case m := <-i.in:
			if len(batch) == 0 {
				timer.Reset(i.opts.FlushInterval)
			}
			batch = append(batch, m)
			if len(batch) >= i.opts.BatchSize {
				if err := flush(ctx); err != nil {
					return i.drain(batch, err)
				}
			}
		case <-timer.C:
			if err := flush(ctx); err != nil {
				return i.drain(batch, err)
			}
		case <-ctx.Done():
			return i.drain(batch, nil)
		}
	}
}

// drain makes a last attempt to store what has been collected or queued.
func (i *Ingestor) drain(batch []Message, cause error) error {
	sctx, cancel := context.WithTimeout(context.Background(), i.opts.ShutdownTimeout)
	defer cancel()
	for queued := true; queued; {
		select {
		case m := <-i.in:
			batch = append(batch, m)
		default:
			queued = false
		}
	}
	for len(batch) > 0 {
		n := min(len(batch), i.opts.BatchSize)
		if err := i.flush(sctx, batch[:n]); err != nil {
			i.opts.Logger.Warn("readings left unacknowledged at shutdown; the broker will redeliver them",
				slog.Int("readings", len(batch)))
			break
		}
		batch = batch[n:]
	}
	if cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	return nil
}

// flush writes one batch, retrying with backoff until it succeeds or ctx
// ends, then acks every message in it.
func (i *Ingestor) flush(ctx context.Context, batch []Message) error {
	readings := make([]Reading, len(batch))
	for k, m := range batch {
		readings[k] = m.Reading
	}
	ctx, span := i.tracer.Start(ctx, "ingest batch", trace.WithAttributes(attribute.Int("coldtrace.readings", len(readings))))
	defer span.End()
	began := time.Now()
	wait := i.opts.RetryMin
	for {
		start := time.Now()
		res, err := i.sink.WriteBatch(ctx, readings)
		if err == nil {
			i.observe(ctx, readings, res, time.Since(began))
			for _, m := range batch {
				if m.Ack != nil {
					m.Ack()
				}
			}
			i.batches.Add(1)
			i.inserted.Add(int64(res.Inserted))
			i.duplicates.Add(int64(res.Duplicates))
			i.unknown.Add(int64(res.UnknownDevice))
			i.opts.Logger.Debug("batch stored",
				slog.Int("readings", len(readings)), slog.Int("inserted", res.Inserted),
				slog.Int("duplicates", res.Duplicates), slog.Int("unknown_device", res.UnknownDevice),
				slog.Duration("took", time.Since(start)))
			return nil
		}
		i.writeErrors.Add(1)
		span.AddEvent("write failed")
		if ctx.Err() != nil {
			span.SetStatus(codes.Error, "not stored")
			return ctx.Err()
		}
		i.opts.Logger.Warn("write batch failed; retrying",
			slog.Int("readings", len(readings)), slog.Duration("retry_in", wait), slog.Any("error", err))
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
		wait = min(2*wait, i.opts.RetryMax)
	}
}

// observe records the metrics of a stored batch. The lag is measured for
// every reading of the batch that is new; duplicates and dropped readings
// say nothing about how late fresh data is.
func (i *Ingestor) observe(ctx context.Context, readings []Reading, res WriteResult, took time.Duration) {
	i.readings.Add(ctx, int64(res.Inserted), outcomeInserted)
	i.readings.Add(ctx, int64(res.Duplicates), outcomeDuplicate)
	i.readings.Add(ctx, int64(res.UnknownDevice), outcomeDropped)
	i.batchDuration.Record(ctx, took.Seconds())
	if res.Inserted == 0 {
		return
	}
	now := i.opts.Now()
	// The sink does not say which readings were new; with no duplicates or
	// drops all of them were, otherwise the lag is not attributable.
	if res.Inserted != len(readings) {
		return
	}
	for _, r := range readings {
		i.lag.Record(ctx, max(0, now.Sub(r.MeasuredAt).Seconds()))
	}
}
