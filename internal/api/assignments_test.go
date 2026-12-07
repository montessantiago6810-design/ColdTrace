package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/shipments/shipmentstest"
)

func TestDeviceAssignmentsAPI(t *testing.T) {
	e := newEnv(t, false)
	quinn, dana, ari, fran := e.login(t, "quinn@nordic.test"), e.login(t, "dana@nordic.test"), e.login(t, "ari@nordic.test"), e.login(t, "fran@fresh.test")
	prof := e.createProfile(t, quinn, "nordic", "VAX")
	a := e.createShipment(t, dana, "nordic", "NOR-1", prof.ID.String())
	b := e.createShipment(t, dana, "nordic", "NOR-2", prof.ID.String())
	if len(a.Assignments) != 0 || !a.CanAssign {
		t.Fatalf("new shipment: %+v", a)
	}
	sensor := e.ships.AddDevice(shipmentstest.Device{OrgID: e.orgID("nordic"), Serial: "S-1", Name: "Pallet 1", Sensor: true})
	theirs := e.ships.AddDevice(shipmentstest.Device{OrgID: e.orgID("fresh"), Serial: "S-1", Name: "Fresh sensor", Sensor: true})

	base := "/api/v1/orgs/nordic/shipments/"
	now := time.Now().UTC()
	in := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	body := map[string]string{"deviceId": sensor.String(), "from": in(time.Hour), "to": in(3 * time.Hour)}

	want(t, e.do(t, ari, http.MethodPost, base+a.ID.String()+"/assignments", body), http.StatusForbidden, "forbidden")
	want(t, e.do(t, quinn, http.MethodPost, base+a.ID.String()+"/assignments", body), http.StatusForbidden, "forbidden")
	want(t, e.do(t, fran, http.MethodPost, base+a.ID.String()+"/assignments", body), http.StatusNotFound, "not_found")
	want(t, e.do(t, dana, http.MethodPost, base+"nope/assignments", body), http.StatusNotFound, "not_found")
	rr := e.do(t, dana, http.MethodPost, base+a.ID.String()+"/assignments", map[string]string{"deviceId": theirs.String()})
	want(t, rr, http.StatusUnprocessableEntity, "validation_failed")

	rr = e.do(t, dana, http.MethodPost, base+a.ID.String()+"/assignments", body)
	want(t, rr, http.StatusCreated, "")
	first := decode[AssignmentJSON](t, rr)
	if first.DeviceSerial != "S-1" || first.To == nil || first.Status != "active" || first.ShipmentReference != "NOR-1" {
		t.Fatalf("%+v", first)
	}

	// The same sensor cannot be on NOR-2 during an overlapping period; the
	// answer names the assignment in the way.
	rr = e.do(t, dana, http.MethodPost, base+b.ID.String()+"/assignments",
		map[string]string{"deviceId": sensor.String(), "from": in(2 * time.Hour)})
	want(t, rr, http.StatusConflict, "assignment_overlap")
	ov := decode[struct {
		Conflicts []AssignmentJSON `json:"conflicts"`
	}](t, rr)
	if len(ov.Conflicts) != 1 || ov.Conflicts[0].ID != first.ID || ov.Conflicts[0].ShipmentReference != "NOR-1" {
		t.Fatalf("%s", rr.Body)
	}
	// Back to back is fine.
	rr = e.do(t, dana, http.MethodPost, base+b.ID.String()+"/assignments",
		map[string]string{"deviceId": sensor.String(), "from": in(3 * time.Hour)})
	want(t, rr, http.StatusCreated, "")
	second := decode[AssignmentJSON](t, rr)

	rr = e.do(t, ari, http.MethodGet, base+a.ID.String(), nil)
	want(t, rr, http.StatusOK, "")
	if d := decode[ShipmentDetailJSON](t, rr); len(d.Assignments) != 1 || d.Assignments[0].ID != first.ID {
		t.Fatalf("detail: %s", rr.Body)
	}

	// Ending a period that has not started withdraws it.
	end := base + b.ID.String() + "/assignments/" + second.ID.String() + "/end"
	want(t, e.do(t, ari, http.MethodPost, end, nil), http.StatusForbidden, "forbidden")
	want(t, e.do(t, dana, http.MethodPost, base+a.ID.String()+"/assignments/"+second.ID.String()+"/end", nil), http.StatusNotFound, "not_found")
	want(t, e.do(t, dana, http.MethodPost, base+b.ID.String()+"/assignments/bad/end", nil), http.StatusNotFound, "not_found")
	rr = e.do(t, dana, http.MethodPost, end, nil)
	want(t, rr, http.StatusOK, "")
	if w := decode[AssignmentJSON](t, rr); w.Status != "withdrawn" || w.EndedAt == nil {
		t.Fatalf("%s", rr.Body)
	}
	want(t, e.do(t, dana, http.MethodPost, end, nil), http.StatusConflict, "assignment_ended")

	// Canceled shipments take no assignments.
	want(t, e.do(t, dana, http.MethodPost, base+b.ID.String()+"/cancel", map[string]any{"version": 1, "reason": "order withdrawn"}), http.StatusOK, "")
	want(t, e.do(t, dana, http.MethodPost, base+b.ID.String()+"/assignments", map[string]string{"deviceId": sensor.String(), "from": in(5 * time.Hour)}),
		http.StatusConflict, "shipment_not_assignable")
}

func TestShipmentReadingsAPI(t *testing.T) {
	e := newEnv(t, false)
	quinn, dana, devi, fran := e.login(t, "quinn@nordic.test"), e.login(t, "dana@nordic.test"), e.login(t, "devi@nordic.test"), e.login(t, "fran@fresh.test")
	prof := e.createProfile(t, quinn, "nordic", "VAX")
	a := e.createShipment(t, dana, "nordic", "NOR-1", prof.ID.String())
	sensor := e.ships.AddDevice(shipmentstest.Device{OrgID: e.orgID("nordic"), Serial: "S-1", Name: "Pallet 1", Sensor: true})
	rr := e.do(t, dana, http.MethodPost, "/api/v1/orgs/nordic/shipments/"+a.ID.String()+"/assignments", map[string]string{"deviceId": sensor.String()})
	want(t, rr, http.StatusCreated, "")
	asg := decode[AssignmentJSON](t, rr)
	for i := range 20 {
		e.ships.AddReading(shipmentstest.Reading{OrgID: e.orgID("nordic"), DeviceID: sensor, MeasuredAt: asg.From.Add(time.Duration(i) * time.Minute), TempMilli: 5000 + int32(i)})
	}

	path := "/api/v1/orgs/nordic/shipments/" + a.ID.String() + "/readings"
	q := "?from=" + asg.From.Format(time.RFC3339) + "&to=" + asg.From.Add(20*time.Minute).Format(time.RFC3339)
	want(t, e.do(t, devi, http.MethodGet, path+q, nil), http.StatusForbidden, "forbidden")
	want(t, e.do(t, fran, http.MethodGet, path+q, nil), http.StatusNotFound, "not_found")
	want(t, e.do(t, quinn, http.MethodGet, path+q+"&resolution=hourly", nil), http.StatusUnprocessableEntity, "validation_failed")

	rr = e.do(t, quinn, http.MethodGet, path+q, nil)
	want(t, rr, http.StatusOK, "")
	raw := decode[ShipmentReadingsJSON](t, rr)
	if raw.Resolution != "raw" || raw.Limits.MaxCMilli != 8000 || len(raw.Series) != 1 || len(raw.Series[0].Points) != 20 || raw.Series[0].DeviceSerial != "S-1" {
		t.Fatalf("%s", rr.Body)
	}
	rr = e.do(t, quinn, http.MethodGet, path+q+"&resolution=15m", nil)
	want(t, rr, http.StatusOK, "")
	agg := decode[ShipmentReadingsJSON](t, rr)
	n := int32(0)
	for _, p := range agg.Series[0].Points {
		n += p.N
		if p.MinMilli > p.AvgMilli || p.AvgMilli > p.MaxMilli {
			t.Fatalf("bucket %+v", p)
		}
	}
	// 20 minutes touch two or three 15-minute buckets, depending on the clock.
	if agg.Resolution != "15m" || n != 20 || len(agg.Series[0].Points) > 3 {
		t.Fatalf("%s", rr.Body)
	}
}
