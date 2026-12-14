// Package telemetry installs the OpenTelemetry meter and tracer providers
// of a ColdTrace binary.
//
// With COLDTRACE_OTEL=none (the default) the otel globals stay no-ops and
// instruments cost next to nothing. With otlp, metrics (every 15 s) and
// traces are exported over OTLP/HTTP to the collector named by the
// standard OTEL_EXPORTER_OTLP_ENDPOINT / _HEADERS variables.
//
// Instruments created by the packages (all prefixed coldtrace.):
//
//	ingest.readings      counter    readings by outcome (inserted, duplicate, dropped, rejected)
//	ingest.lag           histogram  seconds from measured_at to commit, per stored reading
//	ingest.batch.duration histogram seconds per batch write (incl. retries)
//	evaluator.lag        histogram  seconds from the evaluator watermark to now, per step
//	evaluator.steps      counter    assignment steps by outcome (ok, error)
//	jobs.attempts        counter    job attempts by kind and outcome (succeeded, retry, dead)
//	jobs.duration        histogram  seconds per job attempt
//
// Spans: "ingest batch", "evaluator step", "job <kind>".
//
// Attributes never carry organization, device or user identifiers: the
// health page per organization comes from the database
// (store.PipelineStore), telemetry is for operating the shared pipeline.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
)

// Config selects the exporter.
type Config struct {
	// Exporter is "none" or "otlp".
	Exporter string
	// Service is the binary (api, ingestor, evaluator, alerter).
	Service string
	// Env is the deployment environment (local, staging, …).
	Env string
	// MetricInterval defaults to 15 s.
	MetricInterval time.Duration
}

// Shutdown flushes and stops the providers.
type Shutdown func(context.Context) error

// Setup installs the global providers for cfg and returns their shutdown.
func Setup(ctx context.Context, cfg Config) (Shutdown, error) {
	switch cfg.Exporter {
	case "", "none":
		return func(context.Context) error { return nil }, nil
	case "otlp":
	default:
		return nil, fmt.Errorf("telemetry: unknown exporter %q", cfg.Exporter)
	}
	if cfg.MetricInterval <= 0 {
		cfg.MetricInterval = 15 * time.Second
	}
	res, err := resource.Merge(resource.Default(), resource.NewWithAttributes(semconv.SchemaURL,
		semconv.ServiceName("coldtrace-"+cfg.Service),
		semconv.ServiceNamespace("coldtrace"),
		semconv.DeploymentEnvironmentNameKey.String(cfg.Env),
	))
	if err != nil {
		return nil, fmt.Errorf("telemetry: resource: %w", err)
	}
	mexp, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("telemetry: metric exporter: %w", err)
	}
	texp, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("telemetry: trace exporter: %w", err), mexp.Shutdown(ctx))
	}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(mexp, sdkmetric.WithInterval(cfg.MetricInterval))),
		sdkmetric.WithView(Views()...))
	tp := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(texp),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(0.1))))
	otel.SetMeterProvider(mp)
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	return func(ctx context.Context) error {
		return errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx))
	}, nil
}

// Close flushes with a bounded wait and logs (does not return) a failure:
// losing the last metrics must not fail a clean shutdown.
func (s Shutdown) Close(logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s(ctx); err != nil {
		logger.Warn("telemetry shutdown", slog.Any("error", err))
	}
}

// LagBuckets are the histogram bounds (seconds) of the lag instruments:
// from a second up to a day, since backfilled readings can be days late.
var LagBuckets = []float64{0.5, 1, 2, 5, 10, 30, 60, 120, 300, 600, 1800, 3600, 4 * 3600, 24 * 3600}

// Views gives the lag histograms buckets that fit their range.
func Views() []sdkmetric.View {
	lag := sdkmetric.Stream{Aggregation: sdkmetric.AggregationExplicitBucketHistogram{Boundaries: LagBuckets}}
	return []sdkmetric.View{
		sdkmetric.NewView(sdkmetric.Instrument{Name: "coldtrace.ingest.lag"}, lag),
		sdkmetric.NewView(sdkmetric.Instrument{Name: "coldtrace.evaluator.lag"}, lag),
	}
}
