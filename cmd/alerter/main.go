// Command alerter escalates alerts nobody acknowledged and delivers
// notifications through the job queue.
//
// Every COLDTRACE_ALERT_INTERVAL it raises open alerts to the escalation
// level COLDTRACE_ALERT_ESCALATE_AFTER says they should be at, moves the
// pending outbox events into "notify" jobs (one per event) and runs the due
// jobs through the notification adapter (COLDTRACE_NOTIFY: log, or mailbox
// = email sandbox files in COLDTRACE_NOTIFY_MAILBOX_DIR). A failed delivery
// is retried with exponential backoff; after COLDTRACE_NOTIFY_MAX_ATTEMPTS
// attempts the job is dead-lettered and shown on the pipeline page. Several
// alerters may run at once: alerts, outbox rows and jobs are locked with
// SKIP LOCKED, jobs are held under a lease, and each escalation level is
// reached once per alert. Use -once to make a single pass and exit.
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

	"github.com/montessantiago6810-design/coldtrace/internal/alerts"
	"github.com/montessantiago6810-design/coldtrace/internal/jobs"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/config"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/logging"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/telemetry"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "coldtrace alerter:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("alerter", flag.ContinueOnError)
	once := fs.Bool("once", false, "make one escalation and relay pass and exit")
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
	policy := alerts.EscalationPolicy{After: cfg.AlertEscalateAfter}
	if err := policy.Validate(); err != nil {
		return fmt.Errorf("COLDTRACE_ALERT_ESCALATE_AFTER: %w", err)
	}
	logger := logging.New(os.Stdout, cfg.LogFormat, cfg.LogLevel, "alerter").With(slog.String("env", cfg.Env))
	slog.SetDefault(logger)

	var notifier alerts.Notifier = alerts.LogNotifier{Logger: logger}
	if cfg.Notify == "mailbox" {
		mb, err := alerts.NewMailbox(cfg.NotifyMailboxDir)
		if err != nil {
			return err
		}
		notifier = mb
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTelemetry, err := telemetry.Setup(ctx, telemetry.Config{Exporter: cfg.Telemetry, Service: "alerter", Env: cfg.Env})
	if err != nil {
		return err
	}
	defer shutdownTelemetry.Close(logger)

	pool, err := store.OpenPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	s := store.NewAlertStore(pool)
	js := store.NewJobStore(pool)
	host, _ := os.Hostname()
	runner, err := jobs.NewRunner(js, map[string]jobs.Handler{alerts.JobKindNotify: alerts.NewRelay(s, notifier, logger).Handler()},
		jobs.Options{Owner: fmt.Sprintf("alerter@%s/%d", host, os.Getpid()), Logger: logger})
	if err != nil {
		return err
	}
	w := alerts.NewWorker(s, js, runner, alerts.WorkerOptions{
		Policy: policy, MaxAttempts: cfg.NotifyMaxAttempts, Interval: cfg.AlertInterval, Batch: cfg.AlertBatch, Logger: logger,
	})
	logger.Info("alerting", slog.Duration("interval", cfg.AlertInterval), slog.Any("escalate_after", cfg.AlertEscalateAfter),
		slog.String("notify", cfg.Notify), slog.Int("notify_max_attempts", cfg.NotifyMaxAttempts), slog.Bool("once", *once))
	if *once {
		err = w.RunOnce(ctx)
	} else {
		go logStats(ctx, w, logger)
		err = w.Run(ctx)
	}
	logStatsOnce(w, logger)
	return err
}

func logStats(ctx context.Context, w *alerts.Worker, logger *slog.Logger) {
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

func logStatsOnce(w *alerts.Worker, logger *slog.Logger) {
	s := w.Stats()
	logger.Info("alerter stats", slog.Int64("passes", s.Passes), slog.Int64("escalations", s.Escalations),
		slog.Int64("queued", s.Queued), slog.Int64("delivered", s.Delivered), slog.Int64("retried", s.Retried),
		slog.Int64("dead", s.Dead), slog.Int64("errors", s.Errors))
}
