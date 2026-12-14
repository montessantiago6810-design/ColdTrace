// Command ingestor stores device readings from the MQTT broker.
//
// At start it makes sure its own broker account exists (subscribe-only,
// through the dynamic security admin connection), then connects with that
// account, subscribes to every device's readings topic with QoS 1 and
// writes the readings in batches. A message is acknowledged only after its
// batch is committed, so nothing acknowledged is ever lost, and duplicates
// are dropped by the database's unique key.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/broker"
	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/config"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/logging"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/telemetry"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "coldtrace ingestor:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if err := cfg.RequireIngest(); err != nil {
		return err
	}
	logger := logging.New(os.Stdout, cfg.LogFormat, cfg.LogLevel, "ingestor").With(slog.String("env", cfg.Env))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTelemetry, err := telemetry.Setup(ctx, telemetry.Config{Exporter: cfg.Telemetry, Service: "ingestor", Env: cfg.Env})
	if err != nil {
		return err
	}
	defer shutdownTelemetry.Close(logger)

	pool, err := store.OpenPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	if err := ensureAccount(ctx, cfg); err != nil {
		return err
	}

	ing := ingest.New(store.NewReadingStore(pool), ingest.Options{
		BatchSize: cfg.IngestBatchSize, FlushInterval: cfg.IngestFlushInterval,
		ShutdownTimeout: cfg.ShutdownTimeout, Logger: logger,
	})
	runDone := make(chan error, 1)
	go func() { runDone <- ing.Run(ctx) }()

	sub, err := ingest.Subscribe(ctx, ingest.SubscriberConfig{URL: cfg.MQTTURL, Password: cfg.IngestMQTTPassword}, ing, logger)
	if err != nil {
		stop()
		return errors.Join(err, <-runDone)
	}
	logger.Info("ingesting", slog.Int("batch_size", cfg.IngestBatchSize), slog.Duration("flush_interval", cfg.IngestFlushInterval))

	go logStats(ctx, ing, logger)

	<-ctx.Done()
	logger.Info("shutting down: flushing the current batch")
	err = <-runDone
	// Disconnect after the last flush so its acknowledgements go out.
	sub.Close()
	logStatsOnce(ing, logger)
	return err
}

// ensureAccount creates or updates the ingestor's broker account with the
// admin connection, which is closed again right away.
func ensureAccount(ctx context.Context, cfg config.Config) error {
	t, err := broker.DialMQTT(broker.MQTTConfig{URL: cfg.MQTTURL, Username: cfg.MQTTAdminUsername, Password: cfg.MQTTAdminPassword})
	if err != nil {
		return fmt.Errorf("connect to broker as admin: %w", err)
	}
	defer t.Close()
	ds := broker.NewDynSec(t)
	if err := ds.EnsureBaseline(ctx); err != nil {
		return fmt.Errorf("apply broker default-deny ACLs: %w", err)
	}
	if err := ds.EnsureIngestor(ctx, cfg.IngestMQTTPassword); err != nil {
		return fmt.Errorf("provision ingestor account: %w", err)
	}
	return nil
}

func logStats(ctx context.Context, ing *ingest.Ingestor, logger *slog.Logger) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			logStatsOnce(ing, logger)
		}
	}
}

func logStatsOnce(ing *ingest.Ingestor, logger *slog.Logger) {
	s := ing.Stats()
	logger.Info("ingest stats",
		slog.Int64("received", s.Received), slog.Int64("inserted", s.Inserted), slog.Int64("duplicates", s.Duplicates),
		slog.Int64("unknown_device", s.UnknownDevice), slog.Int64("rejected", s.Rejected),
		slog.Int64("batches", s.Batches), slog.Int64("write_errors", s.WriteErrors))
}
