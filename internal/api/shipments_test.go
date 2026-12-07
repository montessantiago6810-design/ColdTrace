package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func decode[T any](t *testing.T, rr *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %s: %v", rr.Body, err)
	}
	return v
}

func want(t *testing.T, rr *httptest.ResponseRecorder, status int, wantCode string) {
	t.Helper()
	if rr.Code != status || (wantCode != "" && code(t, rr) != wantCode) {
		t.Fatalf("%d %s, want %d %s", rr.Code, rr.Body, status, wantCode)
	}
}

func profileBody(code string) map[string]any {
	return map[string]any{
		"code": code, "name": "Vaccines 2–8 °C",
		"limits": map[string]any{"minCMilli": 2000, "maxCMilli": 8000, "maxExcursionMin": 30, "maxCumulativeMin": 120, "mktLimitCMilli": 8000},
	}
}

func shipmentBody(ref, profileID string) map[string]any {
	return map[string]any{
		"reference": ref, "profileId": profileID,
		"legs": []map[string]string{
			{"origin": "Oslo DC", "destination": "Gardermoen", "mode": "road", "plannedDeparture": "2026-12-08T06:00:00+01:00", "plannedArrival": "2026-12-08T07:30:00+01:00"},
			{"origin": "Gardermoen", "destination": "Madrid Hub", "mode": "air", "plannedDeparture": "2026-12-08T09:00:00+01:00", "plannedArrival": "2026-12-08T13:10:00+01:00"},
		},
	}
}

func (e *env) createProfile(t *testing.T, c *client, org, code string) ProfileDetailJSON {
	t.Helper()
	rr := e.do(t, c, http.MethodPost, "/api/v1/orgs/"+org+"/profiles", profileBody(code))
	want(t, rr, http.StatusCreated, "")
	return decode[ProfileDetailJSON](t, rr)
}

func (e *env) createShipment(t *testing.T, c *client, org, ref, profileID string) ShipmentDetailJSON {
	t.Helper()
	rr := e.do(t, c, http.MethodPost, "/api/v1/orgs/"+org+"/shipments", shipmentBody(ref, profileID))
	want(t, rr, http.StatusCreated, "")
	return decode[ShipmentDetailJSON](t, rr)
}

func TestProfileVersions(t *testing.T) {
	e := newEnv(t, false)
	quinn, dana, ari := e.login(t, "quinn@nordic.test"), e.login(t, "dana@nordic.test"), e.login(t, "ari@nordic.test")
	base := "/api/v1/orgs/nordic/profiles"

	want(t, e.do(t, dana, http.MethodPost, base, profileBody("VAX")), http.StatusForbidden, "forbidden")
	p := e.createProfile(t, quinn, "nordic", "VAX")
	if p.LatestVersion != 1 || len(p.Versions) != 1 || p.Latest.Limits.ActivationEnergyJPerMol != 83144 || *p.Latest.Limits.MKTLimitCMilli != 8000 {
		t.Fatalf("%+v", p)
	}
	want(t, e.do(t, quinn, http.MethodPost, base, profileBody("VAX")), http.StatusConflict, "code_taken")
	bad := profileBody("BAD")
	bad["limits"] = map[string]any{"minCMilli": 8000, "maxCMilli": 2000, "maxExcursionMin": 30, "maxCumulativeMin": 120}
	rr := e.do(t, quinn, http.MethodPost, base, bad)
	want(t, rr, http.StatusUnprocessableEntity, "validation_failed")
	if !strings.Contains(rr.Body.String(), `"maxCMilli"`) {
		t.Fatalf("no field problem: %s", rr.Body)
	}

	versions := base + "/" + p.ID.String() + "/versions"
	change := func(baseVersion int, excursion int, note string) map[string]any {
		return map[string]any{
			"baseVersion": baseVersion, "note": note,
			"limits": map[string]any{"minCMilli": 2000, "maxCMilli": 8000, "maxExcursionMin": excursion, "maxCumulativeMin": 120, "mktLimitCMilli": 8000},
		}
	}
	want(t, e.do(t, dana, http.MethodPost, versions, change(1, 15, "tighter")), http.StatusForbidden, "forbidden")
	want(t, e.do(t, quinn, http.MethodPost, versions, change(1, 30, "same limits")), http.StatusConflict, "unchanged")
	want(t, e.do(t, quinn, http.MethodPost, versions, change(1, 15, "")), http.StatusUnprocessableEntity, "validation_failed")

	rr = e.do(t, quinn, http.MethodPost, versions, change(1, 15, "Stability data allows 15 min only"))
	want(t, rr, http.StatusCreated, "")
	v2 := decode[ProfileDetailJSON](t, rr)
	if v2.LatestVersion != 2 || len(v2.Versions) != 2 || v2.Versions[0].Version != 2 || v2.Versions[1].Limits.MaxExcursionMin != 30 {
		t.Fatalf("%+v", v2)
	}

	// A second editor still on version 1 is told, with the current state.
	rr = e.do(t, quinn, http.MethodPost, versions, change(1, 10, "from an old tab"))
	want(t, rr, http.StatusConflict, "stale_version")
	stale := decode[struct {
		Current ProfileDetailJSON `json:"current"`
	}](t, rr)
	if stale.Current.LatestVersion != 2 {
		t.Fatalf("current %+v", stale.Current)
	}

	// Readers see both versions; the list shows the latest limits.
	rr = e.do(t, ari, http.MethodGet, base, nil)
	want(t, rr, http.StatusOK, "")
	list := decode[struct {
		Profiles []ProfileJSON `json:"profiles"`
	}](t, rr)
	if len(list.Profiles) != 1 || list.Profiles[0].Latest.Limits.MaxExcursionMin != 15 {
		t.Fatalf("%+v", list)
	}
	want(t, e.do(t, ari, http.MethodGet, base+"/"+p.ID.String(), nil), http.StatusOK, "")
	want(t, e.do(t, ari, http.MethodGet, base+"/not-a-uuid", nil), http.StatusNotFound, "not_found")
}

// TestShipmentPinsProfileVersion: a new profile version applies to new
// shipments only.
func TestShipmentPinsProfileVersion(t *testing.T) {
	e := newEnv(t, false)
	quinn, dana := e.login(t, "quinn@nordic.test"), e.login(t, "dana@nordic.test")
	p := e.createProfile(t, quinn, "nordic", "VAX")
	first := e.createShipment(t, dana, "nordic", "SHP-0001", p.ID.String())
	if first.Status != "planned" || first.Version != 1 || first.Profile.Version != 1 || first.Profile.Limits.MaxExcursionMin != 30 {
		t.Fatalf("%+v", first)
	}
	if len(first.Legs) != 2 || first.PlannedStart.Format("15:04Z07:00") != "05:00Z" || first.PlannedEnd.Format("15:04Z07:00") != "12:10Z" {
		t.Fatalf("legs/plan %+v", first)
	}

	body := map[string]any{
		"baseVersion": 1, "note": "tighter",
		"limits": map[string]any{"minCMilli": 2000, "maxCMilli": 8000, "maxExcursionMin": 10, "maxCumulativeMin": 60},
	}
	want(t, e.do(t, quinn, http.MethodPost, "/api/v1/orgs/nordic/profiles/"+p.ID.String()+"/versions", body), http.StatusCreated, "")

	rr := e.do(t, dana, http.MethodGet, "/api/v1/orgs/nordic/shipments/"+first.ID.String(), nil)
	want(t, rr, http.StatusOK, "")
	again := decode[ShipmentDetailJSON](t, rr)
	if again.Profile.Version != 1 || again.Profile.LatestVersion != 2 || again.Profile.Limits.MaxExcursionMin != 30 || again.Profile.Limits.MKTLimitCMilli == nil {
		t.Fatalf("existing shipment lost its snapshot: %+v", again.Profile)
	}
	second := e.createShipment(t, dana, "nordic", "SHP-0002", p.ID.String())
	if second.Profile.Version != 2 || second.Profile.Limits.MaxExcursionMin != 10 || second.Profile.Limits.MKTLimitCMilli != nil {
		t.Fatalf("new shipment: %+v", second.Profile)
	}
	want(t, e.do(t, dana, http.MethodPost, "/api/v1/orgs/nordic/shipments", shipmentBody("SHP-0001", p.ID.String())), http.StatusConflict, "reference_taken")
}

func TestShipmentLifecycle(t *testing.T) {
	e := newEnv(t, false)
	quinn, dana, ari := e.login(t, "quinn@nordic.test"), e.login(t, "dana@nordic.test"), e.login(t, "ari@nordic.test")
	p := e.createProfile(t, quinn, "nordic", "VAX")
	s := e.createShipment(t, dana, "nordic", "SHP-0001", p.ID.String())
	path := "/api/v1/orgs/nordic/shipments/" + s.ID.String()
	act := func(c *client, action string, version int, reason string) *httptest.ResponseRecorder {
		return e.do(t, c, http.MethodPost, path+"/"+action, map[string]any{"version": version, "reason": reason})
	}

	if fmt.Sprint(s.AllowedActions) != "[start cancel]" {
		t.Fatalf("allowed %v", s.AllowedActions)
	}
	// Steps cannot be skipped; the answer carries the current shipment.
	rr := act(dana, "deliver", 1, "")
	want(t, rr, http.StatusConflict, "invalid_transition")
	if cur := decode[struct {
		Current ShipmentDetailJSON `json:"current"`
	}](t, rr).Current; cur.Status != "planned" || cur.Version != 1 {
		t.Fatalf("current %+v", cur)
	}
	want(t, act(quinn, "close", 1, ""), http.StatusConflict, "invalid_transition")
	want(t, act(ari, "start", 1, ""), http.StatusForbidden, "forbidden")
	want(t, act(dana, "start", 0, ""), http.StatusUnprocessableEntity, "validation_failed")

	rr = act(dana, "start", 1, "")
	want(t, rr, http.StatusOK, "")
	if got := decode[ShipmentDetailJSON](t, rr); got.Status != "in_transit" || got.Version != 2 || got.ActualStart == nil {
		t.Fatalf("%+v", got)
	}
	// A second tab that still shows version 1.
	want(t, act(dana, "start", 1, ""), http.StatusConflict, "stale_version")
	want(t, act(dana, "cancel", 2, "customer canceled"), http.StatusConflict, "invalid_transition")
	want(t, act(dana, "deliver", 2, ""), http.StatusOK, "")
	// Dispatchers do not close; quality reviewers do.
	want(t, act(dana, "close", 3, ""), http.StatusForbidden, "forbidden")
	rr = act(quinn, "close", 3, "Reviewed, no excursions")
	want(t, rr, http.StatusOK, "")
	closed := decode[ShipmentDetailJSON](t, rr)
	if closed.Status != "closed" || closed.Version != 4 || closed.ClosedAt == nil || len(closed.AllowedActions) != 0 {
		t.Fatalf("%+v", closed)
	}
	var log []string
	for _, ev := range closed.Events {
		log = append(log, fmt.Sprintf("%d:%s:%s>%s", ev.Version, ev.Action, ev.From, ev.To))
	}
	if strings.Join(log, " ") != "1:create:>planned 2:start:planned>in_transit 3:deliver:in_transit>delivered 4:close:delivered>closed" {
		t.Fatalf("events %v", log)
	}
	if closed.Events[3].Reason != "Reviewed, no excursions" {
		t.Fatalf("reason %+v", closed.Events[3])
	}
	// Closed is final.
	for _, a := range []string{"start", "deliver", "cancel"} {
		want(t, act(dana, a, 4, "again"), http.StatusConflict, "invalid_transition")
	}
	want(t, act(quinn, "close", 4, ""), http.StatusConflict, "invalid_transition")

	// Canceling a planned shipment needs a reason.
	other := e.createShipment(t, dana, "nordic", "SHP-0002", p.ID.String())
	cancel := "/api/v1/orgs/nordic/shipments/" + other.ID.String() + "/cancel"
	want(t, e.do(t, dana, http.MethodPost, cancel, map[string]any{"version": 1}), http.StatusUnprocessableEntity, "validation_failed")
	rr = e.do(t, dana, http.MethodPost, cancel, map[string]any{"version": 1, "reason": "Order withdrawn"})
	want(t, rr, http.StatusOK, "")
	if got := decode[ShipmentDetailJSON](t, rr); got.Status != "canceled" || got.CancelReason != "Order withdrawn" || got.CanceledAt == nil {
		t.Fatalf("%+v", got)
	}
}

func TestShipmentList(t *testing.T) {
	e := newEnv(t, false)
	quinn, dana := e.login(t, "quinn@nordic.test"), e.login(t, "dana@nordic.test")
	p := e.createProfile(t, quinn, "nordic", "VAX")
	for i := range 5 {
		s := e.createShipment(t, dana, "nordic", fmt.Sprintf("SHP-%04d", i), p.ID.String())
		if i%2 == 0 {
			want(t, e.do(t, dana, http.MethodPost, "/api/v1/orgs/nordic/shipments/"+s.ID.String()+"/start", map[string]any{"version": 1}), http.StatusOK, "")
		}
	}
	type page struct {
		Shipments  []ShipmentJSON `json:"shipments"`
		NextCursor *string        `json:"nextCursor"`
	}
	seen := map[string]bool{}
	url := "/api/v1/orgs/nordic/shipments?limit=2"
	for pages := 0; ; pages++ {
		rr := e.do(t, dana, http.MethodGet, url, nil)
		want(t, rr, http.StatusOK, "")
		pg := decode[page](t, rr)
		for _, s := range pg.Shipments {
			if seen[s.Reference] {
				t.Fatalf("%s listed twice", s.Reference)
			}
			seen[s.Reference] = true
		}
		if pg.NextCursor == nil {
			if pages != 2 || len(seen) != 5 {
				t.Fatalf("pages %d, seen %d", pages, len(seen))
			}
			break
		}
		url = "/api/v1/orgs/nordic/shipments?limit=2&cursor=" + *pg.NextCursor
	}

	rr := e.do(t, dana, http.MethodGet, "/api/v1/orgs/nordic/shipments?status=in_transit", nil)
	want(t, rr, http.StatusOK, "")
	if pg := decode[page](t, rr); len(pg.Shipments) != 3 || pg.NextCursor != nil {
		t.Fatalf("in transit: %+v", pg)
	}
	for _, q := range []string{"status=lost", "limit=0", "limit=201", "limit=x", "cursor=nope"} {
		want(t, e.do(t, dana, http.MethodGet, "/api/v1/orgs/nordic/shipments?"+q, nil), http.StatusUnprocessableEntity, "validation_failed")
	}
}

// TestCrossOrgShipmentAccess: profiles and shipments of another
// organization look missing, and a shipment cannot use another
// organization's profile.
func TestCrossOrgShipmentAccess(t *testing.T) {
	e := newEnv(t, false)
	quinn, dana, fran, devi := e.login(t, "quinn@nordic.test"), e.login(t, "dana@nordic.test"), e.login(t, "fran@fresh.test"), e.login(t, "devi@nordic.test")
	p := e.createProfile(t, quinn, "nordic", "VAX")
	s := e.createShipment(t, dana, "nordic", "SHP-0001", p.ID.String())
	pid, sid := p.ID.String(), s.ID.String()

	cases := []struct {
		name   string
		c      *client
		method string
		path   string
		body   any
		want   int
	}{
		{"read nordic profile via fresh", fran, "GET", "/api/v1/orgs/fresh/profiles/" + pid, nil, 404},
		{"read nordic profile directly", fran, "GET", "/api/v1/orgs/nordic/profiles/" + pid, nil, 404},
		{"version nordic profile via fresh", fran, "POST", "/api/v1/orgs/fresh/profiles/" + pid + "/versions",
			map[string]any{"baseVersion": 1, "note": "x", "limits": map[string]any{"minCMilli": 0, "maxCMilli": 1, "maxExcursionMin": 0, "maxCumulativeMin": 0}}, 404},
		{"read nordic shipment via fresh", fran, "GET", "/api/v1/orgs/fresh/shipments/" + sid, nil, 404},
		{"start nordic shipment via fresh", fran, "POST", "/api/v1/orgs/fresh/shipments/" + sid + "/start", map[string]any{"version": 1}, 404},
		{"close nordic shipment via fresh", fran, "POST", "/api/v1/orgs/fresh/shipments/" + sid + "/close", map[string]any{"version": 1}, 404},
		{"start nordic shipment directly", fran, "POST", "/api/v1/orgs/nordic/shipments/" + sid + "/start", map[string]any{"version": 1}, 404},
		{"malformed shipment id", dana, "GET", "/api/v1/orgs/nordic/shipments/" + sid[:8], nil, 404},
		{"device admin has no shipment access", devi, "GET", "/api/v1/orgs/nordic/shipments", nil, 403},
		{"device admin has no profile access", devi, "GET", "/api/v1/orgs/nordic/profiles", nil, 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := e.do(t, tc.c, tc.method, tc.path, tc.body)
			if rr.Code != tc.want {
				t.Fatalf("%d, want %d: %s", rr.Code, tc.want, rr.Body)
			}
			if tc.want == 404 && (strings.Contains(rr.Body.String(), "SHP-0001") || strings.Contains(rr.Body.String(), "VAX")) {
				t.Fatalf("404 leaks data: %s", rr.Body)
			}
		})
	}

	// fresh cannot plan a shipment on nordic's profile.
	rr := e.do(t, fran, http.MethodPost, "/api/v1/orgs/fresh/shipments", shipmentBody("SHP-0001", pid))
	want(t, rr, http.StatusUnprocessableEntity, "validation_failed")
	if !strings.Contains(rr.Body.String(), `"profileId"`) {
		t.Fatalf("%s", rr.Body)
	}
	// Nothing changed and nothing leaked into fresh's lists.
	rr = e.do(t, fran, http.MethodGet, "/api/v1/orgs/fresh/shipments", nil)
	if strings.Contains(rr.Body.String(), sid) {
		t.Fatalf("fresh lists a nordic shipment: %s", rr.Body)
	}
	if got := e.do(t, dana, http.MethodGet, "/api/v1/orgs/nordic/shipments/"+sid, nil); decode[ShipmentDetailJSON](t, got).Version != 1 {
		t.Fatal("a refused request changed the shipment")
	}
	if profiles, ships := e.ships.Count(); profiles != 1 || ships != 1 {
		t.Fatalf("profiles %d, shipments %d", profiles, ships)
	}
}
