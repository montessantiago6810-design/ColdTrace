package evaluator

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// StepResult is what one assignment step did.
type StepResult struct {
	// Evaluated: a new evaluation was recorded (with this trigger).
	Evaluated bool
	Trigger   Trigger
	// LateReadings arrived after the previous evaluation inside its window.
	LateReadings int
	// AlertsOpened / AlertsUpdated count alerts created and widened.
	AlertsOpened  int
	AlertsUpdated int
	// Finalized: the evaluation after the shipment's close was made.
	Finalized bool
	// PostCloseReadings newly counted after the close.
	PostCloseReadings int
}

// Store is the evaluator's database (store.EvaluationStore).
type Store interface {
	// Due lists the assignments to look at, least recently checked first.
	Due(ctx context.Context, now time.Time, limit int) ([]uuid.UUID, error)
	// Step evaluates one assignment in one transaction that holds its
	// evaluation state row, so concurrent evaluators never interleave on
	// it. Steps are idempotent: repeating one with no new readings and the
	// same clock changes nothing.
	Step(ctx context.Context, assignmentID uuid.UUID, now time.Time, p Policy) (StepResult, error)
}

// Stats are the evaluator's counters since start.
type Stats struct {
	Passes, Steps, Evaluations, LateReadings, AlertsOpened, Finalized, PostCloseReadings, Errors int64
}

// Worker runs passes over the due assignments.
type Worker struct {
	store  Store
	policy Policy
	now    func() time.Time
	logger *slog.Logger

	passes, steps, evaluations, late, opened, finalized, postClose, errs atomic.Int64
}

// New returns a worker. now nil means time.Now; logger nil discards.
func New(s Store, p Policy, now func() time.Time, logger *slog.Logger) *Worker {
	if now == nil {
		now = time.Now
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Worker{store: s, policy: p, now: now, logger: logger}
}

// RunOnce makes one pass: every due assignment is stepped once. A failing
// assignment is logged and skipped so that it cannot stall the others; the
// joined errors are returned.
func (w *Worker) RunOnce(ctx context.Context) error {
	w.passes.Add(1)
	now := w.now().UTC()
	ids, err := w.store.Due(ctx, now, w.policy.Batch)
	if err != nil {
		w.errs.Add(1)
		return err
	}
	var errs []error
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		res, err := w.store.Step(ctx, id, now, w.policy)
		w.steps.Add(1)
		if err != nil {
			w.errs.Add(1)
			w.logger.Error("evaluation failed", slog.String("assignment_id", id.String()), slog.Any("error", err))
			errs = append(errs, err)
			continue
		}
		w.record(id, res)
	}
	return errors.Join(errs...)
}

func (w *Worker) record(id uuid.UUID, res StepResult) {
	if res.Evaluated {
		w.evaluations.Add(1)
	}
	w.late.Add(int64(res.LateReadings))
	w.opened.Add(int64(res.AlertsOpened))
	w.postClose.Add(int64(res.PostCloseReadings))
	if res.Finalized {
		w.finalized.Add(1)
	}
	if res.Evaluated || res.PostCloseReadings > 0 {
		w.logger.Info("assignment evaluated", slog.String("assignment_id", id.String()),
			slog.Bool("evaluated", res.Evaluated), slog.String("trigger", string(res.Trigger)),
			slog.Int("late_readings", res.LateReadings), slog.Int("alerts_opened", res.AlertsOpened),
			slog.Int("alerts_updated", res.AlertsUpdated), slog.Bool("finalized", res.Finalized),
			slog.Int("post_close_readings", res.PostCloseReadings))
	}
}

// Run makes a pass every policy interval until ctx ends. Pass errors are
// logged and the loop goes on; the current pass finishes its assignment
// before Run returns.
func (w *Worker) Run(ctx context.Context) error {
	t := time.NewTicker(w.policy.Interval)
	defer t.Stop()
	for {
		if err := w.RunOnce(ctx); err != nil && ctx.Err() == nil {
			w.logger.Warn("evaluation pass had errors", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Stats returns the counters.
func (w *Worker) Stats() Stats {
	return Stats{
		Passes: w.passes.Load(), Steps: w.steps.Load(), Evaluations: w.evaluations.Load(),
		LateReadings: w.late.Load(), AlertsOpened: w.opened.Load(), Finalized: w.finalized.Load(),
		PostCloseReadings: w.postClose.Load(), Errors: w.errs.Load(),
	}
}
