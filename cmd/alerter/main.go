// Command alerter escalates alerts nobody acknowledged and relays outbox
// events as notifications.
//
// Every COLDTRACE_ALERT_INTERVAL it raises open alerts to the escalation
// level COLDTRACE_ALERT_ESCALATE_AFTER says they should be at, then sends
// the pending outbox events through the notification adapter
// (COLDTRACE_NOTIFY: log, or mailbox = email sandbox files in
// COLDTRACE_NOTIFY_MAILBOX_DIR). Several alerters may run at once: alerts
// and outbox rows are locked with SKIP LOCKED and each escalation level is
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
	"github.com/montessantiago6810-design/coldtrace/internal/platform/config"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/logging"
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

	pool, err := store.OpenPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	s := store.NewAlertStore(pool)
	w := alerts.NewWorker(s, alerts.NewRelay(s, notifier, logger), policy, cfg.AlertInterval, cfg.AlertBatch, nil, logger)
	logger.Info("alerting", slog.Duration("interval", cfg.AlertInterval), slog.Any("escalate_after", cfg.AlertEscalateAfter),
		slog.String("notify", cfg.Notify), slog.Bool("once", *once))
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
		slog.Int64("published", s.Published), slog.Int64("errors", s.Errors))
}
