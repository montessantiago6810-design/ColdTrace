// Package jobs runs work that may fail from a Postgres-backed queue
// (store.JobStore): workers claim due jobs under a lease, retry failed
// attempts with exponential backoff and move jobs that used up their
// attempts, or failed permanently, to the dead-letter set.
//
// Handlers run at least once per job: a worker that dies after the work
// but before recording it leaves an expired lease, and the job is claimed
// again. Handlers must therefore be safe to repeat.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// Status of a job.
type Status string

// Job statuses.
const (
	StatusQueued    Status = "queued"
	StatusRunning   Status = "running"
	StatusSucceeded Status = "succeeded"
	StatusDead      Status = "dead"
)

// Job is one claimed attempt of a job.
type Job struct {
	ID      int64
	OrgID   uuid.UUID
	Kind    string
	Payload json.RawMessage
	// Attempt is the number of this attempt, starting at 1.
	Attempt     int
	MaxAttempts int
	CreatedAt   time.Time
}

// Handler does the work of one job kind.
type Handler func(ctx context.Context, j Job) error

// ClaimRequest asks for up to Limit due jobs of the given kinds.
type ClaimRequest struct {
	Kinds []string
	Owner string
	Now   time.Time
	Lease time.Duration
	Limit int
}

// Store is the queue (store.JobStore).
type Store interface {
	// Claim locks up to Limit jobs of Kinds that are queued and due, or
	// running under a lease that expired before Now (skipping rows another
	// worker holds), marks them running under Owner until Now+Lease and
	// counts the attempt. Expired leases of jobs on their last attempt are
	// moved to dead instead of being claimed.
	Claim(ctx context.Context, req ClaimRequest) ([]Job, error)
	// Succeed finishes the job. It returns ErrLeaseLost if owner no longer
	// holds it.
	Succeed(ctx context.Context, id int64, owner string, now time.Time) error
	// Fail records a failed attempt: back to queued until retryAt, or dead
	// when retryAt is nil. It returns ErrLeaseLost if owner no longer holds
	// the job.
	Fail(ctx context.Context, id int64, owner string, now time.Time, retryAt *time.Time, reason string) error
}

// ErrLeaseLost means another worker took the job over (the lease expired).
var ErrLeaseLost = errors.New("jobs: lease lost")

// ErrNotFound means no such job in the organization.
var ErrNotFound = errors.New("jobs: not found")

// ErrNotDead means a retry was asked for a job that is not dead.
var ErrNotDead = errors.New("jobs: job is not dead")

// ErrNoAttemptsLeft means a dead job already used MaxAttempts attempts.
var ErrNoAttemptsLeft = errors.New("jobs: no attempts left")

// MaxAttempts is the most attempts a job may ever have (the database
// checks it too).
const MaxAttempts = 100

type permanentError struct{ err error }

func (p permanentError) Error() string { return p.err.Error() }
func (p permanentError) Unwrap() error { return p.err }

// Permanent marks err as one that retrying will not fix (a payload that
// cannot be decoded, a row that no longer exists): the job goes to the
// dead-letter set at once.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err: err}
}

// IsPermanent reports whether err was marked with Permanent.
func IsPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}

// Backoff is the delay before attempt n+1 after attempt n failed:
// Base·2^(n-1), capped at Max.
type Backoff struct {
	Base, Max time.Duration
}

// DefaultBackoff waits 30 s, 1 min, 2 min, … up to 30 min.
var DefaultBackoff = Backoff{Base: 30 * time.Second, Max: 30 * time.Minute}

// Delay returns the wait after failed attempt n (n ≥ 1).
func (b Backoff) Delay(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	d := b.Base
	for i := 1; i < n && d < b.Max; i++ {
		d *= 2
	}
	return min(d, b.Max)
}

// MaxReasonLength bounds the stored error text.
const MaxReasonLength = 300

// Reason turns err into the single line stored as the job's last error:
// control characters become spaces and the text is cut to
// MaxReasonLength runes.
func Reason(err error) string {
	s := strings.Join(strings.FieldsFunc(err.Error(), func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r)
	}), " ")
	if s == "" {
		s = "error"
	}
	if r := []rune(s); len(r) > MaxReasonLength {
		s = string(r[:MaxReasonLength-1]) + "…"
	}
	return s
}

// Options configure a Runner.
type Options struct {
	// Owner names this worker in leases (host and process).
	Owner string
	// Lease is how long a claimed job is held (default 2 min). A handler
	// still running when it expires may see its job taken over.
	Lease time.Duration
	// Timeout bounds one handler call (default 1 min, less than Lease).
	Timeout time.Duration
	Backoff Backoff
	Logger  *slog.Logger
	// MeterProvider / TracerProvider default to the otel globals.
	MeterProvider  metric.MeterProvider
	TracerProvider trace.TracerProvider
}

// Result counts the outcomes of one pass.
type Result struct {
	Claimed, Succeeded, Retried, Dead int
}

// Runner claims and runs jobs.
type Runner struct {
	store    Store
	handlers map[string]Handler
	kinds    []string
	opts     Options

	tracer   trace.Tracer
	runs     metric.Int64Counter
	duration metric.Float64Histogram
}

// NewRunner returns a runner for the given handlers (kind → handler).
func NewRunner(s Store, handlers map[string]Handler, opts Options) (*Runner, error) {
	if len(handlers) == 0 {
		return nil, errors.New("jobs: no handlers")
	}
	if opts.Owner == "" {
		return nil, errors.New("jobs: owner required")
	}
	if opts.Lease <= 0 {
		opts.Lease = 2 * time.Minute
	}
	if opts.Timeout <= 0 {
		opts.Timeout = time.Minute
	}
	if opts.Timeout >= opts.Lease {
		return nil, fmt.Errorf("jobs: timeout %s must be shorter than the lease %s", opts.Timeout, opts.Lease)
	}
	if opts.Backoff.Base <= 0 || opts.Backoff.Max < opts.Backoff.Base {
		opts.Backoff = DefaultBackoff
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.MeterProvider == nil {
		opts.MeterProvider = otel.GetMeterProvider()
	}
	if opts.TracerProvider == nil {
		opts.TracerProvider = otel.GetTracerProvider()
	}
	r := &Runner{store: s, handlers: handlers, opts: opts, tracer: opts.TracerProvider.Tracer(instrumentation)}
	for k := range handlers {
		r.kinds = append(r.kinds, k)
	}
	meter := opts.MeterProvider.Meter(instrumentation)
	var err error
	if r.runs, err = meter.Int64Counter("coldtrace.jobs.attempts",
		metric.WithDescription("Job attempts by kind and outcome (succeeded, retry, dead)."),
		metric.WithUnit("{attempt}")); err != nil {
		return nil, err
	}
	if r.duration, err = meter.Float64Histogram("coldtrace.jobs.duration",
		metric.WithDescription("Time one job attempt took."), metric.WithUnit("s")); err != nil {
		return nil, err
	}
	return r, nil
}

const instrumentation = "github.com/montessantiago6810-design/coldtrace/internal/jobs"

// RunOnce claims up to limit due jobs and runs them one after another.
// Errors of single jobs are not returned: they are recorded on the job.
// The error is about the queue itself (claiming, recording).
func (r *Runner) RunOnce(ctx context.Context, now time.Time, limit int) (Result, error) {
	var res Result
	claimed, err := r.store.Claim(ctx, ClaimRequest{Kinds: r.kinds, Owner: r.opts.Owner, Now: now, Lease: r.opts.Lease, Limit: limit})
	if err != nil {
		return res, fmt.Errorf("claim jobs: %w", err)
	}
	res.Claimed = len(claimed)
	var errs []error
	for _, j := range claimed {
		if ctx.Err() != nil {
			// Unstarted claims stay running until their lease expires
			// and are then taken over.
			break
		}
		outcome, err := r.run(ctx, j, now)
		switch outcome {
		case "succeeded":
			res.Succeeded++
		case "retry":
			res.Retried++
		case "dead":
			res.Dead++
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return res, errors.Join(errs...)
}

func (r *Runner) run(ctx context.Context, j Job, now time.Time) (string, error) {
	ctx, span := r.tracer.Start(ctx, "job "+j.Kind, trace.WithAttributes(
		attribute.Int64("coldtrace.job.id", j.ID), attribute.String("coldtrace.job.kind", j.Kind),
		attribute.Int("coldtrace.job.attempt", j.Attempt)))
	defer span.End()

	start := time.Now()
	herr := r.call(ctx, j)
	took := time.Since(start)
	at := now.Add(took)

	log := r.opts.Logger.With(slog.Int64("job_id", j.ID), slog.String("kind", j.Kind), slog.Int("attempt", j.Attempt),
		slog.Int("max_attempts", j.MaxAttempts))
	// Record the outcome even when a shutdown canceled the handler.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var outcome string
	var err error
	switch {
	case herr == nil:
		outcome = "succeeded"
		err = r.store.Succeed(rctx, j.ID, r.opts.Owner, at)
	case IsPermanent(herr) || j.Attempt >= j.MaxAttempts:
		outcome = "dead"
		span.SetStatus(codes.Error, "dead")
		span.RecordError(herr)
		log.Warn("job dead-lettered", slog.Bool("permanent", IsPermanent(herr)), slog.String("error", Reason(herr)))
		err = r.store.Fail(rctx, j.ID, r.opts.Owner, at, nil, Reason(herr))
	default:
		outcome = "retry"
		retryAt := at.Add(r.opts.Backoff.Delay(j.Attempt))
		span.SetStatus(codes.Error, "retry")
		span.RecordError(herr)
		log.Info("job failed; will retry", slog.Time("retry_at", retryAt), slog.String("error", Reason(herr)))
		err = r.store.Fail(rctx, j.ID, r.opts.Owner, at, &retryAt, Reason(herr))
	}
	attrs := metric.WithAttributes(attribute.String("kind", j.Kind), attribute.String("outcome", outcome))
	r.runs.Add(ctx, 1, attrs)
	r.duration.Record(ctx, took.Seconds(), attrs)
	if errors.Is(err, ErrLeaseLost) {
		log.Warn("job lease lost before its outcome was recorded; another worker has it")
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("job %d: record %s: %w", j.ID, outcome, err)
	}
	return outcome, nil
}

// call runs the handler with the timeout and turns a panic into an error.
func (r *Runner) call(ctx context.Context, j Job) (err error) {
	h, ok := r.handlers[j.Kind]
	if !ok {
		return Permanent(fmt.Errorf("no handler for kind %q", j.Kind))
	}
	ctx, cancel := context.WithTimeout(ctx, r.opts.Timeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("handler panicked: %v", p)
		}
	}()
	return h(ctx, j)
}
