//go:build integration

package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/devices"
	"github.com/montessantiago6810-design/coldtrace/internal/devices/devicetest"
	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

type readingFixture struct {
	pool                *pgxpool.Pool
	nordic, fresh       db.Organization
	sensor, other, gone devices.Device
}

// readingSetup registers two nordic sensors (one revoked) and one fresh-fleet sensor.
func readingSetup(t testing.TB) readingFixture {
	t.Helper()
	pool := seeded(t)
	ctx := context.Background()
	q := db.New(pool)
	f := readingFixture{pool: pool}
	f.nordic, _ = q.GetOrganizationBySlug(ctx, "nordic-pharma")
	f.fresh, _ = q.GetOrganizationBySlug(ctx, "fresh-fleet")
	devi, _ := q.GetUserByEmail(ctx, "devi@nordic-pharma.example")
	felix, _ := q.GetUserByEmail(ctx, "felix@fresh-fleet.example")
	svc := newDeviceService(pool, devicetest.NewBroker())
	reg := func(org uuid.UUID, by uuid.UUID, serial string) devices.Device {
		d, _, err := svc.Register(ctx, org, by, devices.NewDevice{Serial: serial, Kind: "sensor", DisplayName: serial, CalibrationDueOn: "2027-06-30"})
		if err != nil {
			t.Fatalf("register %s: %v", serial, err)
		}
		return d
	}
	f.sensor = reg(f.nordic.ID, devi.ID, "RD-0001")
	f.gone = reg(f.nordic.ID, devi.ID, "RD-0002")
	f.other = reg(f.fresh.ID, felix.ID, "RD-0003")
	if _, err := svc.Revoke(ctx, f.nordic.ID, f.gone.ID, devi.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	return f
}

var t0 = time.Date(2027, 3, 4, 14, 0, 0, 0, time.UTC)

func rd(d devices.Device, seq int64, temp int32) ingest.Reading {
	door, battery := seq%2 == 0, int16(80)
	return ingest.Reading{
		OrgID: d.OrgID, DeviceID: d.ID, Seq: seq, MeasuredAt: t0.Add(time.Duration(seq) * time.Minute),
		ReceivedAt: t0.Add(time.Duration(seq)*time.Minute + 2*time.Second), TempCMilli: temp,
		DoorOpen: &door, BatteryPct: &battery, Source: ingest.SourceMQTT,
	}
}

func TestWriteBatchIsIdempotent(t *testing.T) {
	f := readingSetup(t)
	ctx := context.Background()
	rs := store.NewReadingStore(f.pool)

	batch := []ingest.Reading{rd(f.sensor, 1, 4100), rd(f.sensor, 2, 4200), rd(f.sensor, 2, 4200), rd(f.sensor, 3, 4300)}
	res, err := rs.WriteBatch(ctx, batch)
	if err != nil {
		t.Fatal(err)
	}
	if res != (ingest.WriteResult{Inserted: 3, Duplicates: 1}) {
		t.Fatalf("first write %+v", res)
	}
	// QoS 1 redelivery of the whole batch, reordered, plus one new reading.
	again := []ingest.Reading{batch[3], batch[0], rd(f.sensor, 4, 4400), batch[1]}
	res, err = rs.WriteBatch(ctx, again)
	if err != nil || res != (ingest.WriteResult{Inserted: 1, Duplicates: 3}) {
		t.Fatalf("redelivery %+v, %v", res, err)
	}

	q := db.New(f.pool)
	got, err := q.ListDeviceReadings(ctx, db.ListDeviceReadingsParams{
		OrgID: f.nordic.ID, DeviceID: f.sensor.ID, FromTime: t0, ToTime: t0.Add(time.Hour), MaxRows: 100,
	})
	if err != nil || len(got) != 4 {
		t.Fatalf("stored %d, %v", len(got), err)
	}
	for i, r := range got {
		want := rd(f.sensor, int64(i+1), int32(4100+100*i))
		if r.Seq != want.Seq || !r.MeasuredAt.Equal(want.MeasuredAt) || !r.ReceivedAt.Equal(want.ReceivedAt) ||
			r.TempCMilli != want.TempCMilli || r.DoorOpen.Bool != *want.DoorOpen || r.BatteryPct.Int16 != 80 || r.Source != "mqtt" {
			t.Fatalf("row %d = %+v", i, r)
		}
	}
	// Same seq at a different time (device clock reset) is a new reading.
	reset := rd(f.sensor, 1, 4100)
	reset.MeasuredAt = reset.MeasuredAt.Add(24 * time.Hour)
	if res, err := rs.WriteBatch(ctx, []ingest.Reading{reset}); err != nil || res.Inserted != 1 {
		t.Fatalf("seq reuse after reset %+v, %v", res, err)
	}
}

// TestWriteBatchDropsForeignAndRevokedDevices: a reading is stored only for
// an active device of the organization named on its topic.
func TestWriteBatchDropsForeignAndRevokedDevices(t *testing.T) {
	f := readingSetup(t)
	ctx := context.Background()
	rs := store.NewReadingStore(f.pool)

	spoofed := rd(f.other, 1, 4000)
	spoofed.OrgID = f.nordic.ID // fresh-fleet device claimed under nordic
	unknown := rd(f.sensor, 1, 4000)
	unknown.DeviceID = uuid.New()
	res, err := rs.WriteBatch(ctx, []ingest.Reading{rd(f.sensor, 1, 4000), rd(f.gone, 1, 4000), spoofed, unknown, rd(f.other, 1, 3900)})
	if err != nil {
		t.Fatal(err)
	}
	if res != (ingest.WriteResult{Inserted: 2, UnknownDevice: 3}) {
		t.Fatalf("result %+v", res)
	}
	var n int
	_ = f.pool.QueryRow(ctx, "SELECT count(*) FROM readings WHERE device_id = $1", f.gone.ID).Scan(&n)
	if n != 0 {
		t.Fatal("revoked device's reading stored")
	}
	if c, _ := db.New(f.pool).CountDeviceReadings(ctx, db.CountDeviceReadingsParams{OrgID: f.nordic.ID, DeviceID: f.other.ID}); c != 0 {
		t.Fatal("a fresh-fleet reading is visible under nordic-pharma")
	}
}

func TestConcurrentRedeliveriesStoreOnce(t *testing.T) {
	f := readingSetup(t)
	ctx := context.Background()
	rs := store.NewReadingStore(f.pool)
	batch := make([]ingest.Reading, 200)
	for i := range batch {
		batch[i] = rd(f.sensor, int64(i), int32(4000+i))
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	inserted := 0
	for range 8 {
		wg.Go(func() {
			res, err := rs.WriteBatch(ctx, batch)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			inserted += res.Inserted
			mu.Unlock()
		})
	}
	wg.Wait()
	c, _ := db.New(f.pool).CountDeviceReadings(ctx, db.CountDeviceReadingsParams{OrgID: f.nordic.ID, DeviceID: f.sensor.ID})
	if inserted != 200 || c != 200 {
		t.Fatalf("inserted %d stored %d, want 200", inserted, c)
	}
}

func TestReadingConstraints(t *testing.T) {
	f := readingSetup(t)
	ctx := context.Background()
	insert := func(org, dev uuid.UUID, seq int64, temp int32, battery int16, source string) error {
		_, err := f.pool.Exec(ctx, `INSERT INTO readings (org_id, device_id, seq, measured_at, received_at, temp_c_milli, battery_pct, source)
VALUES ($1, $2, $3, $4, $4, $5, $6, $7)`, org, dev, seq, t0, temp, battery, source)
		return err
	}
	n, s := f.nordic.ID, f.sensor.ID
	wantConstraint(t, insert(n, s, -1, 0, 50, "mqtt"), "readings_seq_non_negative")
	wantConstraint(t, insert(n, s, 1, 100001, 50, "mqtt"), "readings_temp_range")
	wantConstraint(t, insert(n, s, 1, 0, 101, "mqtt"), "readings_battery_range")
	wantConstraint(t, insert(n, s, 1, 0, 50, "csv"), "readings_source_known")
	wantConstraint(t, insert(f.fresh.ID, s, 1, 0, 50, "mqtt"), "readings_device_fk")
	if err := insert(n, s, 1, 0, 50, "backfill"); err != nil {
		t.Fatal(err)
	}
	wantConstraint(t, insert(n, s, 1, 5, 60, "mqtt"), "readings_device_seq_time_key")
}
