package alerts

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/jobs"
)

// Escalator moves alerts nobody acknowledged up their escalation levels
// (store.AlertStore).
type Escalator interface {
	// Escalate locks up to limit open alerts whose next level is due
	// (skipping rows another worker holds) and raises each to the level
	// the policy says it should be at, writing one history entry and one
	// alert.escalated outbox event per level reached. A level is reached
	// at most once per alert. It returns the number of levels raised.
	Escalate(ctx context.Context, p EscalationPolicy, now time.Time, limit int) (int, error)
}

// OutboxQueuer moves unpublished outbox events into jobs
// (store.JobStore.QueueOutbox).
type OutboxQueuer interface {
	QueueOutbox(ctx context.Context, kind string, limit, maxAttempts int, now time.Time) (int, error)
}

// JobRunner runs due jobs (jobs.Runner).
type JobRunner interface {
	RunOnce(ctx context.Context, now time.Time, limit int) (jobs.Result, error)
}

// WorkerStats are the alerter's counters since start.
type WorkerStats struct {
	Passes, Escalations, Queued, Delivered, Retried, Dead, Errors int64
}

// Worker escalates alerts, moves outbox events into notify jobs and runs
// the due jobs every interval.
type Worker struct {
	escalator   Escalator
	outbox      OutboxQueuer
	runner      JobRunner
	policy      EscalationPolicy
	maxAttempts int
	interval    time.Duration
	batch       int
	now         func() time.Time
	logger      *slog.Logger

	passes, escalations, queued, delivered, retried, dead, errs atomic.Int64
}

// WorkerOptions configure a Worker.
type WorkerOptions struct {
	Policy EscalationPolicy
	// MaxAttempts is the number of delivery attempts of a notification
	// before it is dead-lettered (default 8).
	MaxAttempts int
	Interval    time.Duration
	Batch       int
	// Now defaults to time.Now; Logger nil discards.
	Now    func() time.Time
	Logger *slog.Logger
}

// NewWorker returns a worker.
func NewWorker(e Escalator, q OutboxQueuer, r JobRunner, opts WorkerOptions) *Worker {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = 8
	}
	return &Worker{escalator: e, outbox: q, runner: r, policy: opts.Policy, maxAttempts: opts.MaxAttempts,
		interval: opts.Interval, batch: opts.Batch, now: opts.Now, logger: opts.Logger}
}

// RunOnce escalates what is due, moves pending outbox events into notify
// jobs and runs the due jobs, so an escalation is sent in the same pass.
func (w *Worker) RunOnce(ctx context.Context) error {
	w.passes.Add(1)
	now := w.now().UTC()
	var errs []error
	if len(w.policy.After) > 0 {
		n, err := w.escalator.Escalate(ctx, w.policy, now, w.batch)
		w.escalations.Add(int64(n))
		if err != nil {
			errs = append(errs, err)
		} else if n > 0 {
			w.logger.Info("alerts escalated", slog.Int("levels", n))
		}
	}
	n, err := w.outbox.QueueOutbox(ctx, JobKindNotify, w.batch, w.maxAttempts, now)
	w.queued.Add(int64(n))
	if err != nil {
		errs = append(errs, err)
	}
	res, err := w.runner.RunOnce(ctx, now, w.batch)
	w.delivered.Add(int64(res.Succeeded))
	w.retried.Add(int64(res.Retried))
	w.dead.Add(int64(res.Dead))
	if err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		w.errs.Add(1)
	}
	return errors.Join(errs...)
}

// Run makes a pass every interval until ctx ends.
func (w *Worker) Run(ctx context.Context) error {
	t := time.NewTicker(w.interval)
	defer t.Stop()
	for {
		if err := w.RunOnce(ctx); err != nil && ctx.Err() == nil {
			w.logger.Warn("alert pass had errors", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Stats returns the counters.
func (w *Worker) Stats() WorkerStats {
	return WorkerStats{Passes: w.passes.Load(), Escalations: w.escalations.Load(), Queued: w.queued.Load(),
		Delivered: w.delivered.Load(), Retried: w.retried.Load(), Dead: w.dead.Load(), Errors: w.errs.Load()}
}
