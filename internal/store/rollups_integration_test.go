//go:build integration

package store_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

// rawBuckets groups the shipment's raw readings directly: the reference the
// rollup-backed query must match bucket for bucket.
const rawBuckets = `SELECT r.device_id,
		date_bin(make_interval(secs => $5), r.measured_at, TIMESTAMPTZ '2000-01-01 00:00:00+00') AS bucket,
		min(r.temp_c_milli), max(r.temp_c_milli), round(avg(r.temp_c_milli))::integer,
		count(*)::integer, (count(*) FILTER (WHERE r.door_open))::integer
	FROM device_assignments a
	JOIN readings r ON r.org_id = a.org_id AND r.device_id = a.device_id
	WHERE a.org_id = $1 AND a.shipment_id = $2 AND a.status = 'active'
	  AND r.measured_at >= $3 AND r.measured_at < $4
	  AND r.measured_at <@ a.valid_during
	GROUP BY r.device_id, bucket
	ORDER BY bucket, r.device_id`

// TestRollupReadingsMatchRawReadings checks that buckets served from the
// rollups (continuous aggregates with TimescaleDB, views without) equal
// grouping the raw readings, for windows and assignment periods that start
// and end inside buckets, back-to-back periods of one sensor, readings
// outside every period and another organization's sensor.
func TestRollupReadingsMatchRawReadings(t *testing.T) {
	f := readingSetup(t)
	ctx := context.Background()
	q := db.New(f.pool)
	quinn, _ := q.GetUserByEmail(ctx, "quinn@nordic-pharma.example")
	dana, _ := q.GetUserByEmail(ctx, "dana@nordic-pharma.example")
	org := f.nordic.ID
	clock := t0.Add(-time.Hour)
	svc := shipments.NewService(store.NewShipmentStore(f.pool), func() time.Time { return clock })
	at := t0.Add

	p, err := svc.CreateProfile(ctx, org, quinn.ID, shipments.NewProfile{Code: "VAX", Name: "Vaccines", Limits: limits(30)})
	if err != nil {
		t.Fatal(err)
	}
	ship, err := svc.CreateShipment(ctx, org, dana.ID, shipments.NewShipment{Reference: "R-1", ProfileID: p.Profile.ID.String(), Legs: route()})
	if err != nil {
		t.Fatal(err)
	}
	// Two back-to-back periods meeting at 02:03:10, both bounds mid-bucket.
	for _, period := range [][2]time.Duration{
		{7*time.Minute + 20*time.Second, 2*time.Hour + 3*time.Minute + 10*time.Second},
		{2*time.Hour + 3*time.Minute + 10*time.Second, 3*time.Hour + 40*time.Minute + 30*time.Second},
	} {
		if _, err := svc.Assign(ctx, org, ship.Shipment.ID, dana.ID, shipments.NewAssignment{
			DeviceID: f.sensor.ID.String(), From: at(period[0]).Format(time.RFC3339), To: at(period[1]).Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// A reading every 37 s for over four hours (before, during and after
	// the periods), with varying temperatures and door states, plus the
	// other organization's sensor at the same times.
	var batch []ingest.Reading
	for seq := int64(0); seq < 420; seq++ {
		temp := int32(2000 + (seq*7919)%6001) // 2.000 to 8.000 °C
		var door *bool
		if seq%5 != 0 {
			open := seq%3 == 0
			door = &open
		}
		when := t0.Add(time.Duration(seq) * 37 * time.Second)
		batch = append(batch, ingest.Reading{
			OrgID: f.sensor.OrgID, DeviceID: f.sensor.ID, Seq: seq, MeasuredAt: when, ReceivedAt: when.Add(time.Second),
			TempCMilli: temp, DoorOpen: door, Source: ingest.SourceMQTT,
		}, ingest.Reading{
			OrgID: f.other.OrgID, DeviceID: f.other.ID, Seq: seq, MeasuredAt: when, ReceivedAt: when.Add(time.Second),
			TempCMilli: 9000, Source: ingest.SourceMQTT,
		})
	}
	if _, err := store.NewReadingStore(f.pool).WriteBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}

	st := store.NewShipmentStore(f.pool)
	windows := [][2]time.Duration{
		{-30 * time.Minute, 5 * time.Hour},                                           // whole shipment
		{15 * time.Minute, 3 * time.Hour},                                            // aligned to both widths
		{10*time.Minute + 13*time.Second, time.Hour + 1*time.Minute + 1*time.Second}, // unaligned
		{20*time.Minute + 5*time.Second, 20*time.Minute + 50*time.Second},            // inside one bucket
		{2 * time.Hour, 2*time.Hour + 10*time.Minute},                                // across the handover
		{3*time.Hour + 41*time.Minute, 5 * time.Hour},                                // after the last period
	}
	for _, width := range []time.Duration{time.Minute, 15 * time.Minute} {
		for _, w := range windows {
			from, to := at(w[0]), at(w[1])
			got, err := st.ShipmentReadings(ctx, shipments.ReadingsParams{
				OrgID: org, ShipmentID: ship.Shipment.ID, From: from, To: to, Bucket: width, MaxRows: 10000,
			})
			if err != nil {
				t.Fatalf("%s %v: %v", width, w, err)
			}
			rows, err := f.pool.Query(ctx, rawBuckets, org, ship.Shipment.ID, from, to, width.Seconds())
			if err != nil {
				t.Fatal(err)
			}
			want := []shipments.ReadingPoint{}
			for rows.Next() {
				var pt shipments.ReadingPoint
				if err := rows.Scan(&pt.DeviceID, &pt.At, &pt.MinMilli, &pt.MaxMilli, &pt.AvgMilli, &pt.N, &pt.DoorOpen); err != nil {
					t.Fatal(err)
				}
				pt.At = pt.At.UTC()
				want = append(want, pt)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s window %v:\n got %+v\nwant %+v", width, w, got, want)
			}
			if w[0] < 3*time.Hour && len(want) == 0 {
				t.Fatalf("%s window %v: no buckets, the case tests nothing", width, w)
			}
			for _, pt := range got {
				if pt.DeviceID != f.sensor.ID {
					t.Fatalf("foreign device in %+v", pt)
				}
			}
		}
	}

	// The first period starts at 00:07:20: the first quarter-hour bucket
	// only counts the readings from then on (seq 12 at 00:07:24 to seq 24 at
	// 00:14:48), not seq 0 to 11 taken before the sensor was assigned.
	got, err := st.ShipmentReadings(ctx, shipments.ReadingsParams{
		OrgID: org, ShipmentID: ship.Shipment.ID, From: t0, To: at(15 * time.Minute), Bucket: 15 * time.Minute, MaxRows: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].N != 13 || !got[0].At.Equal(t0) {
		t.Fatalf("partial first bucket: %+v", got)
	}
}
