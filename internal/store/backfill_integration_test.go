//go:build integration

package store_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/devices"
	"github.com/montessantiago6810-design/coldtrace/internal/devices/devicetest"
	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

// TestBackfillStoreOnPostgres runs the backfill path against the real
// schema: the gateway's key is the stored credential hash, ownership comes
// from the devices table, and a resent batch changes nothing.
func TestBackfillStoreOnPostgres(t *testing.T) {
	f := readingSetup(t)
	ctx := context.Background()
	devi, _ := db.New(f.pool).GetUserByEmail(ctx, "devi@nordic-pharma.example")
	svc := newDeviceService(f.pool, devicetest.NewBroker())
	gw, creds, err := svc.Register(ctx, f.nordic.ID, devi.ID, devices.NewDevice{Serial: "GW-0001", Kind: "gateway", DisplayName: "Truck T-17", CalibrationDueOn: "2027-06-30"})
	if err != nil {
		t.Fatal(err)
	}
	bs := store.NewBackfillStore(f.pool)

	got, found, err := bs.Gateway(ctx, gw.ID)
	if err != nil || !found || !got.Active || !got.IsGateway || got.OrgID != f.nordic.ID || got.Key != ingest.SigningKey(creds.Password) {
		t.Fatalf("gateway %+v found=%v err=%v", got, found, err)
	}
	if s, found, err := bs.Gateway(ctx, f.sensor.ID); err != nil || !found || s.IsGateway {
		t.Fatalf("sensor as gateway %+v %v %v", s, found, err)
	}
	if _, found, err := bs.Gateway(ctx, uuid.New()); err != nil || found {
		t.Fatalf("unknown device found=%v err=%v", found, err)
	}
	if g, _, _ := bs.Gateway(ctx, f.gone.ID); g.Active {
		t.Fatal("revoked device reported active")
	}

	active, err := bs.ActiveDevices(ctx, f.nordic.ID, []uuid.UUID{f.sensor.ID, f.gone.ID, f.other.ID, gw.ID, uuid.New()})
	if err != nil || len(active) != 2 || !active[f.sensor.ID] || !active[gw.ID] {
		t.Fatalf("active %v %v", active, err)
	}

	now := t0.Add(time.Hour)
	var items []string
	for seq := 30; seq >= 1; seq-- {
		items = append(items, fmt.Sprintf(`{"deviceId":%q,"seq":%d,"measuredAt":%q,"tempCMilli":%d}`,
			f.sensor.ID, seq, t0.Add(time.Duration(seq)*time.Minute).Format(time.RFC3339), 4000+seq))
	}
	items = append(items, fmt.Sprintf(`{"deviceId":%q,"seq":1,"measuredAt":%q,"tempCMilli":1}`, f.other.ID, t0.Format(time.RFC3339)))
	body := []byte(`{"readings":[` + strings.Join(items, ",") + `]}`)

	run := func() ingest.BackfillResult {
		rs, idx, rej, err := ingest.ParseBackfill(got.OrgID, body, now)
		if err != nil {
			t.Fatal(err)
		}
		res, err := ingest.StoreBackfill(ctx, bs, got.OrgID, len(rs)+len(rej), rs, idx, rej)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := run()
	if first.Inserted != 30 || len(first.Rejected) != 1 || first.Rejected[0].Index != 30 || first.Rejected[0].Code != ingest.CodeUnknownDevice {
		t.Fatalf("first %+v", first)
	}
	if again := run(); again.Inserted != 0 || again.Duplicates != 30 {
		t.Fatalf("resend %+v", again)
	}
	var n int
	if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM readings WHERE device_id = $1 AND source = 'backfill'", f.sensor.ID).Scan(&n); err != nil || n != 30 {
		t.Fatalf("stored %d backfill readings, %v", n, err)
	}
}

// BenchmarkWriteBatch measures the idempotent batch write (COPY into
// staging, INSERT … ON CONFLICT DO NOTHING) with fresh readings, 500 per
// batch, the ingestor's default batch size. See docs/ingestion.md.
func BenchmarkWriteBatch(b *testing.B) {
	f := readingSetup(b)
	ctx := context.Background()
	rs := store.NewReadingStore(f.pool)
	const size = 500
	seq := int64(0)
	for b.Loop() {
		batch := make([]ingest.Reading, size)
		for i := range batch {
			seq++
			batch[i] = rd(f.sensor, seq, 4000)
		}
		if res, err := rs.WriteBatch(ctx, batch); err != nil || res.Inserted != size {
			b.Fatalf("%+v %v", res, err)
		}
	}
	b.ReportMetric(float64(b.N*size)/b.Elapsed().Seconds(), "readings/s")
}
