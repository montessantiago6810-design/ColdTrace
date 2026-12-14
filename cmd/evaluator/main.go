// Command evaluator runs the rule engine over the readings of moving
// shipments and opens alerts.
//
// Every COLDTRACE_EVAL_INTERVAL it evaluates each due device assignment up
// to its watermark (internal/evaluator). Several evaluators may run at
// once: each assignment is handled under a row lock, and alerts are
// deduplicated per episode, so restarts and replays never open an alert
// twice. Use -once to make a single pass and exit.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/evaluator"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/config"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/logging"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/telemetry"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "coldtrace evaluator:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("evaluator", flag.ContinueOnError)
	once := fs.Bool("once", false, "make one pass over the due assignments and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if err := cfg.RequireDatabase(); err != nil {
		return err
	}
	policy := evaluator.Policy{
		Interval: cfg.EvalInterval, AllowedLateness: cfg.EvalAllowedLateness, IdleTimeout: cfg.EvalIdleTimeout,
		ExpectedInterval: cfg.EvalExpectedInterval, Batch: cfg.EvalBatch,
	}
	if err := policy.Validate(); err != nil {
		return fmt.Errorf("evaluator settings: %w", err)
	}
	logger := logging.New(os.Stdout, cfg.LogFormat, cfg.LogLevel, "evaluator").With(slog.String("env", cfg.Env))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTelemetry, err := telemetry.Setup(ctx, telemetry.Config{Exporter: cfg.Telemetry, Service: "evaluator", Env: cfg.Env})
	if err != nil {
		return err
	}
	defer shutdownTelemetry.Close(logger)

	pool, err := store.OpenPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	w := evaluator.New(store.NewEvaluationStore(pool), policy, nil, logger)
	logger.Info("evaluating", slog.Duration("interval", policy.Interval), slog.Duration("allowed_lateness", policy.AllowedLateness),
		slog.Duration("idle_timeout", policy.IdleTimeout), slog.Duration("expected_interval", policy.ExpectedInterval),
		slog.Bool("once", *once))
	if *once {
		err = w.RunOnce(ctx)
	} else {
		go logStats(ctx, w, logger)
		err = w.Run(ctx)
	}
	logStatsOnce(w, logger)
	return err
}

func logStats(ctx context.Context, w *evaluator.Worker, logger *slog.Logger) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			logStatsOnce(w, logger)
		}
	}
}

func logStatsOnce(w *evaluator.Worker, logger *slog.Logger) {
	s := w.Stats()
	logger.Info("evaluator stats", slog.Int64("passes", s.Passes), slog.Int64("steps", s.Steps),
		slog.Int64("evaluations", s.Evaluations), slog.Int64("late_readings", s.LateReadings),
		slog.Int64("alerts_opened", s.AlertsOpened), slog.Int64("finalized", s.Finalized),
		slog.Int64("post_close_readings", s.PostCloseReadings), slog.Int64("errors", s.Errors))
}
