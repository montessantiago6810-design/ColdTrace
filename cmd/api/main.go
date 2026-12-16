// Command api serves the ColdTrace HTTP API.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/ai"
	"github.com/montessantiago6810-design/coldtrace/internal/alerts"
	"github.com/montessantiago6810-design/coldtrace/internal/api"
	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/broker"
	"github.com/montessantiago6810-design/coldtrace/internal/cases"
	"github.com/montessantiago6810-design/coldtrace/internal/devices"
	"github.com/montessantiago6810-design/coldtrace/internal/live"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/config"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/logging"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/telemetry"
	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
)

// version is set at build time: go build -ldflags "-X main.version=v0.1.0".
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "coldtrace api:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := logging.New(os.Stdout, cfg.LogFormat, cfg.LogLevel, "api").With(slog.String("env", cfg.Env))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTelemetry, err := telemetry.Setup(ctx, telemetry.Config{Exporter: cfg.Telemetry, Service: "api", Env: cfg.Env})
	if err != nil {
		return err
	}
	defer shutdownTelemetry.Close(logger)

	// Closed when shutdown starts, so open SSE streams end instead of
	// keeping http.Server.Shutdown waiting.
	streamsDone := make(chan struct{})
	opts := api.Options{Logger: logger, Version: version, StreamsDone: streamsDone}
	opts.RateLimits = api.RateLimits{PerUser: noLimitIfZero(cfg.RateLimitPerUser), WritesPerUser: noLimitIfZero(cfg.RateLimitWritesPerUser)}
	if cfg.DatabaseURL == "" {
		logger.Warn("COLDTRACE_DATABASE_URL not set: serving the health check only")
	} else {
		pool, err := store.OpenPool(ctx, cfg.DatabaseURL)
		if err != nil {
			return err
		}
		defer pool.Close()

		prov, closeBroker := connectBroker(ctx, cfg, logger)
		defer closeBroker()

		authStore := store.NewAuthStore(pool)
		opts.Auth = auth.NewService(authStore, auth.Policy{
			MaxAge: cfg.SessionMaxAge, IdleTimeout: cfg.SessionIdleTimeout, TouchInterval: time.Minute,
		}, auth.DefaultPasswordParams, nil)
		opts.Cookie = auth.CookieConfig{Secure: cfg.CookieSecure}
		opts.Members = authStore
		opts.Devices = devices.NewService(store.NewDeviceStore(pool), prov, nil, logger)
		opts.Shipments = shipments.NewService(store.NewShipmentStore(pool), nil)
		opts.Backfill = store.NewBackfillStore(pool)
		opts.Alerts = alerts.NewService(store.NewAlertStore(pool), nil)
		caseStore := store.NewCaseStore(pool)
		opts.Cases = cases.NewService(caseStore, nil).WithDispositions(caseStore)
		opts.Drafts = ai.NewDraftService(opts.Cases, store.NewDraftStore(pool), ai.Settings{
			Model: summarizer(cfg), Timeout: cfg.AITimeout, DailyLimit: cfg.AIDailyDrafts, Logger: logger,
		})
		var parser ai.FilterParser
		if m, ok := summarizer(cfg).(ai.FilterParser); ok {
			parser = m
		}
		opts.Filters = ai.NewFilterService(ai.FilterSettings{Model: parser, Timeout: cfg.AITimeout, Logger: logger})
		logger.Info("AI summary drafts", slog.String("provider", cfg.AIProvider), slog.String("model", cfg.AIModel))
		opts.Board = store.NewBoardStore(pool)
		opts.Pipeline = store.NewPipelineStore(pool)

		hub := live.NewHub(0)
		opts.Live = hub
		listener := store.NewLiveListener(pool, hub, logger)
		go func() { _ = listener.Run(ctx) }()
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           api.NewHandler(opts),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
		// No WriteTimeout: the SSE stream is long-lived. Handlers set their
		// own deadlines through http.ResponseController.
	}
	srv.RegisterOnShutdown(func() { close(streamsDone) })

	serveErr := make(chan error, 1)
	go func() {
		logger.Info("listening", slog.String("addr", cfg.HTTPAddr), slog.String("version", version))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
		close(serveErr)
	}()

	select {
	case err := <-serveErr:
		if err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	case <-ctx.Done():
	}

	logger.Info("shutting down", slog.Duration("timeout", cfg.ShutdownTimeout))
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	logger.Info("stopped")
	return nil
}

// connectBroker returns the device credential provisioner. Without a
// configured or reachable broker, registration and revocation answer 503
// instead of leaving the registry and the broker out of step.
func connectBroker(ctx context.Context, cfg config.Config, logger *slog.Logger) (broker.Provisioner, func()) {
	if cfg.MQTTURL == "" {
		logger.Warn("COLDTRACE_MQTT_URL not set: device registration is disabled")
		return broker.Disabled{}, func() {}
	}
	t, err := broker.DialMQTT(broker.MQTTConfig{
		URL: cfg.MQTTURL, Username: cfg.MQTTAdminUsername, Password: cfg.MQTTAdminPassword,
	})
	if err != nil {
		logger.Error("connect to MQTT broker: device registration is disabled", slog.Any("error", err))
		return broker.Disabled{}, func() {}
	}
	ds := broker.NewDynSec(t)
	if err := ds.EnsureBaseline(ctx); err != nil {
		logger.Error("apply broker default-deny ACLs", slog.Any("error", err))
	}
	logger.Info("connected to MQTT broker", slog.String("url", cfg.MQTTURL))
	return ds, t.Close
}

// summarizer returns the configured model adapter, or nil when drafting
// is off.
func summarizer(cfg config.Config) ai.Summarizer {
	switch cfg.AIProvider {
	case "mock":
		return ai.Mock{}
	case "hosted", "local":
		return &ai.HTTP{Kind: cfg.AIProvider, BaseURL: cfg.AIBaseURL, Model: cfg.AIModel, APIKey: cfg.AIAPIKey}
	default:
		return nil
	}
}

// noLimitIfZero maps the configuration's 0 (no limit) to the API's
// negative value (limit off); api.RateLimits treats 0 as "use the default".
func noLimitIfZero(n int) int {
	if n == 0 {
		return -1
	}
	return n
}
