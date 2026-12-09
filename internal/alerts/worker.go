package alerts

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"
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

// WorkerStats are the alerter's counters since start.
type WorkerStats struct {
	Passes, Escalations, Published, Errors int64
}

// Worker escalates alerts and relays notifications every interval.
type Worker struct {
	escalator Escalator
	relay     *Relay
	policy    EscalationPolicy
	interval  time.Duration
	batch     int
	now       func() time.Time
	logger    *slog.Logger

	passes, escalations, published, errs atomic.Int64
}

// NewWorker returns a worker. now nil means time.Now; logger nil discards.
func NewWorker(e Escalator, r *Relay, p EscalationPolicy, interval time.Duration, batch int, now func() time.Time, logger *slog.Logger) *Worker {
	if now == nil {
		now = time.Now
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Worker{escalator: e, relay: r, policy: p, interval: interval, batch: batch, now: now, logger: logger}
}

// RunOnce escalates what is due, then relays pending notifications, so an
// escalation is sent in the same pass.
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
	n, err := w.relay.RunOnce(ctx, w.batch, now)
	w.published.Add(int64(n))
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
	return WorkerStats{Passes: w.passes.Load(), Escalations: w.escalations.Load(), Published: w.published.Load(), Errors: w.errs.Load()}
}
