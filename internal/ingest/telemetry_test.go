package ingest

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace/noop"
)

func TestIngestMetrics(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	sink := newMemSink()
	// Commit happens 90 s after the reading of seq 0 was measured.
	commit := received.Add(90 * time.Second)
	ing, _, _ := start(t, sink, Options{
		BatchSize: 3, FlushInterval: time.Hour, Now: func() time.Time { return commit },
		MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), TracerProvider: noop.NewTracerProvider(),
	})
	var acked atomic.Int32
	submit := func(seq int64) {
		if err := ing.Submit(context.Background(), Message{Reading: reading(seq), Ack: func() { acked.Add(1) }}); err != nil {
			t.Fatal(err)
		}
	}
	// Batch 1: three new readings (lag 90 s, 30 s, -30 s → 0).
	for seq := range int64(3) {
		submit(seq)
	}
	eventually(t, func() bool { return acked.Load() == 3 })
	// Batch 2: one duplicate and two new: lag not attributable, skipped.
	submit(2)
	submit(3)
	submit(4)
	eventually(t, func() bool { return acked.Load() == 6 })
	ing.Reject()

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	outcomes := map[string]int64{}
	var lag metricdata.HistogramDataPoint[float64]
	var batches uint64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch m.Name {
			case "coldtrace.ingest.readings":
				for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
					v, _ := dp.Attributes.Value("outcome")
					outcomes[v.AsString()] += dp.Value
				}
			case "coldtrace.ingest.lag":
				lag = m.Data.(metricdata.Histogram[float64]).DataPoints[0]
			case "coldtrace.ingest.batch.duration":
				batches = m.Data.(metricdata.Histogram[float64]).DataPoints[0].Count
			}
		}
	}
	if outcomes["inserted"] != 5 || outcomes["duplicate"] != 1 || outcomes["dropped"] != 0 || outcomes["rejected"] != 1 {
		t.Fatalf("outcomes %v", outcomes)
	}
	if lag.Count != 3 || lag.Sum != 120 {
		t.Fatalf("lag count %d sum %v", lag.Count, lag.Sum)
	}
	if batches != 2 {
		t.Fatalf("batch durations %d", batches)
	}
}
