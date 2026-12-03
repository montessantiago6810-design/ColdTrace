package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/broker"
)

// register signs a device up and fails the test on anything but 201.
func (e *env) register(t *testing.T, c *client, org, serial string) RegisteredJSON {
	t.Helper()
	body := map[string]string{"serial": serial, "kind": "sensor", "displayName": "Probe " + serial, "calibrationDueOn": "2027-06-30"}
	rr := e.do(t, c, http.MethodPost, "/api/v1/orgs/"+org+"/devices", body)
	if rr.Code != http.StatusCreated {
		t.Fatalf("register %s in %s: %d %s", serial, org, rr.Code, rr.Body)
	}
	var reg RegisteredJSON
	if err := json.Unmarshal(rr.Body.Bytes(), &reg); err != nil {
		t.Fatal(err)
	}
	return reg
}

func (e *env) device(t *testing.T, c *client, org, id string) DeviceJSON {
	t.Helper()
	rr := e.do(t, c, http.MethodGet, "/api/v1/orgs/"+org+"/devices/"+id, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get %s: %d %s", id, rr.Code, rr.Body)
	}
	var d DeviceJSON
	_ = json.Unmarshal(rr.Body.Bytes(), &d)
	return d
}

func identityOf(reg RegisteredJSON, orgID uuid.UUID) broker.DeviceIdentity {
	return broker.DeviceIdentity{OrgID: orgID, DeviceID: reg.Device.ID}
}

// TestCrossOrgDeviceAccess walks every device route as callers from the
// wrong organization. Each must look exactly like a missing device or
// organization (404), change nothing and leak nothing.
func TestCrossOrgDeviceAccess(t *testing.T) {
	e := newEnv(t, false)
	// mia administers fresh's devices but is only a dispatcher at nordic.
	e.auth.AddUser("mia@both.test", "Mia", pw, map[string][]auth.Role{
		"fresh": {auth.RoleDeviceAdmin}, "nordic": {auth.RoleDispatcher},
	})
	devi, felix, mia := e.login(t, "devi@nordic.test"), e.login(t, "felix@fresh.test"), e.login(t, "mia@both.test")

	nordicDev := e.register(t, devi, "nordic", "LOG-0001")
	freshDev := e.register(t, felix, "fresh", "LOG-0001") // serials are unique per org only
	if nordicDev.Device.ID == freshDev.Device.ID || nordicDev.Credentials.Topics[0] == freshDev.Credentials.Topics[0] {
		t.Fatal("same serial in two orgs shares an identity")
	}
	nid, fid := nordicDev.Device.ID.String(), freshDev.Device.ID.String()

	cases := []struct {
		name   string
		c      *client
		method string
		path   string
		want   int
	}{
		{"felix gets nordic device", felix, "GET", "/api/v1/orgs/nordic/devices/" + nid, 404},
		{"felix revokes nordic device", felix, "POST", "/api/v1/orgs/nordic/devices/" + nid + "/revoke", 404},
		{"felix gets nordic device via fresh", felix, "GET", "/api/v1/orgs/fresh/devices/" + nid, 404},
		{"felix revokes nordic device via fresh", felix, "POST", "/api/v1/orgs/fresh/devices/" + nid + "/revoke", 404},
		{"devi gets fresh device via nordic", devi, "GET", "/api/v1/orgs/nordic/devices/" + fid, 404},
		{"devi revokes fresh device via nordic", devi, "POST", "/api/v1/orgs/nordic/devices/" + fid + "/revoke", 404},
		{"org slug is case sensitive", devi, "GET", "/api/v1/orgs/NORDIC/devices", 404},
		{"org id instead of slug", devi, "GET", "/api/v1/orgs/" + nid + "/devices", 404},
		{"mia reads nordic devices", mia, "GET", "/api/v1/orgs/nordic/devices/" + nid, 200},
		{"mia cannot revoke at nordic", mia, "POST", "/api/v1/orgs/nordic/devices/" + nid + "/revoke", 403},
		{"mia cannot register at nordic", mia, "POST", "/api/v1/orgs/nordic/devices", 403},
		{"mia revoking nordic device via fresh", mia, "POST", "/api/v1/orgs/fresh/devices/" + nid + "/revoke", 404},
	}
	body := map[string]string{"serial": "LOG-9", "kind": "sensor", "displayName": "Probe", "calibrationDueOn": "2027-06-30"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var b any
			if strings.HasSuffix(tc.path, "/devices") && tc.method == "POST" {
				b = body
			}
			rr := e.do(t, tc.c, tc.method, tc.path, b)
			if rr.Code != tc.want {
				t.Fatalf("%d, want %d: %s", rr.Code, tc.want, rr.Body)
			}
			if tc.want == 404 && (strings.Contains(rr.Body.String(), "LOG-0001") || strings.Contains(rr.Body.String(), nid)) {
				t.Fatalf("404 leaks device data: %s", rr.Body)
			}
		})
	}

	// Lists never mix organizations.
	for org, c := range map[string]*client{"nordic": devi, "fresh": felix} {
		rr := e.do(t, c, http.MethodGet, "/api/v1/orgs/"+org+"/devices", nil)
		var out struct {
			Devices []DeviceJSON `json:"devices"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &out)
		if len(out.Devices) != 1 {
			t.Fatalf("%s lists %d devices", org, len(out.Devices))
		}
	}

	// Nothing changed: both devices are active and still on the broker.
	if e.device(t, devi, "nordic", nid).Status != "active" || e.device(t, felix, "fresh", fid).Status != "active" {
		t.Fatal("a refused request changed a device")
	}
	if len(e.broker.Clients) != 2 || e.devs.Count() != 2 {
		t.Fatalf("broker clients %d, devices %d", len(e.broker.Clients), e.devs.Count())
	}
}

// TestRegistrationCannotChooseIdentity makes sure callers cannot pick the
// organization, device ID, topics or credentials of a new device.
func TestRegistrationCannotChooseIdentity(t *testing.T) {
	e := newEnv(t, false)
	devi := e.login(t, "devi@nordic.test")
	base := map[string]string{"serial": "LOG-1", "kind": "sensor", "displayName": "Probe", "calibrationDueOn": "2027-06-30"}

	for _, extra := range []string{"orgId", "id", "topics", "password", "username", "clientId", "status"} {
		body := map[string]string{extra: "x"}
		for k, v := range base {
			body[k] = v
		}
		rr := e.do(t, devi, http.MethodPost, "/api/v1/orgs/nordic/devices", body)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("extra field %q: %d %s", extra, rr.Code, rr.Body)
		}
	}
	// MQTT wildcards and separators are not valid serials (topics use IDs
	// anyway, but a serial is shown next to them).
	for _, serial := range []string{"LOG/1", "LOG+1", "LOG#1", "+", "#", "../LOG", " LOG 1"} {
		body := map[string]string{"serial": serial, "kind": "sensor", "displayName": "Probe", "calibrationDueOn": "2027-06-30"}
		if rr := e.do(t, devi, http.MethodPost, "/api/v1/orgs/nordic/devices", body); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("serial %q: %d", serial, rr.Code)
		}
	}
	if e.devs.Count() != 0 || len(e.broker.Clients) != 0 {
		t.Fatal("a refused registration left state behind")
	}

	reg := e.register(t, devi, "nordic", "LOG-1")
	id := identityOf(reg, e.orgID("nordic"))
	want := id.Topics()
	if strings.Join(reg.Credentials.Topics, ",") != strings.Join(want, ",") ||
		reg.Credentials.Username != id.Username() || reg.Credentials.ClientID != id.Username() {
		t.Fatalf("credentials %+v, want topics %v", reg.Credentials, want)
	}
	for _, topic := range reg.Credentials.Topics {
		if strings.ContainsAny(topic, "+#") {
			t.Fatalf("wildcard in device topic %q", topic)
		}
	}
	if c := e.broker.Clients[id.Username()]; c.Password != reg.Credentials.Password {
		t.Fatal("broker password differs from the one handed out")
	}
	if e.devs.CredentialHash(reg.Device.ID) == ([32]byte{}) {
		t.Fatal("credential hash missing")
	}
}

// TestRevokedDevices covers who may revoke, revocation during a broker
// outage, and that a revoked device stays revoked.
func TestRevokedDevices(t *testing.T) {
	e := newEnv(t, false)
	devi, dana, ari := e.login(t, "devi@nordic.test"), e.login(t, "dana@nordic.test"), e.login(t, "ari@nordic.test")
	reg := e.register(t, devi, "nordic", "LOG-7")
	id := identityOf(reg, e.orgID("nordic"))
	path := "/api/v1/orgs/nordic/devices/" + reg.Device.ID.String()

	for name, c := range map[string]*client{"dispatcher": dana, "auditor": ari} {
		if rr := e.do(t, c, http.MethodPost, path+"/revoke", nil); rr.Code != http.StatusForbidden {
			t.Fatalf("%s revoke: %d", name, rr.Code)
		}
	}
	if !e.broker.Has(id) {
		t.Fatal("refused revocation removed the broker client")
	}

	// Broker down: 503, device still active and still on the broker, so
	// the registry never claims a revocation that did not happen.
	e.broker.Fail = errors.New("connection refused")
	if rr := e.do(t, devi, http.MethodPost, path+"/revoke", nil); rr.Code != http.StatusServiceUnavailable || code(t, rr) != "broker_unavailable" {
		t.Fatalf("revoke with broker down: %d", rr.Code)
	}
	e.broker.Fail = nil
	if d := e.device(t, devi, "nordic", reg.Device.ID.String()); d.Status != "active" || d.RevokedAt != nil {
		t.Fatalf("after failed revoke: %+v", d)
	}

	// Retry succeeds.
	if rr := e.do(t, devi, http.MethodPost, path+"/revoke", nil); rr.Code != http.StatusOK {
		t.Fatalf("retry revoke: %d %s", rr.Code, rr.Body)
	}
	if e.broker.Has(id) {
		t.Fatal("revoked device still on the broker")
	}
	d := e.device(t, devi, "nordic", reg.Device.ID.String())
	if d.Status != "revoked" || d.RevokedAt == nil {
		t.Fatalf("revoked device %+v", d)
	}
	// Readers still see it, marked revoked, for the audit trail.
	rr := e.do(t, dana, http.MethodGet, "/api/v1/orgs/nordic/devices", nil)
	if !strings.Contains(rr.Body.String(), `"status":"revoked"`) {
		t.Fatalf("list after revoke: %s", rr.Body)
	}

	// The serial cannot be re-registered to bring the device back with
	// fresh credentials under the same name; a replacement needs a new serial.
	body := map[string]string{"serial": "LOG-7", "kind": "sensor", "displayName": "Probe", "calibrationDueOn": "2027-06-30"}
	if rr := e.do(t, devi, http.MethodPost, "/api/v1/orgs/nordic/devices", body); rr.Code != http.StatusConflict {
		t.Fatalf("re-register revoked serial: %d", rr.Code)
	}
	if rr := e.do(t, devi, http.MethodPost, path+"/revoke", nil); rr.Code != http.StatusConflict {
		t.Fatalf("revoke again: %d", rr.Code)
	}
	if len(e.broker.Clients) != 0 {
		t.Fatalf("broker clients after revocation: %v", e.broker.Clients)
	}
}

// TestSignedOutUserLosesDeviceAccess checks that a logged-out session's
// cookie and CSRF token are useless for device changes.
func TestSignedOutUserLosesDeviceAccess(t *testing.T) {
	e := newEnv(t, false)
	devi := e.login(t, "devi@nordic.test")
	reg := e.register(t, devi, "nordic", "LOG-3")
	if rr := e.do(t, devi, http.MethodPost, "/api/v1/auth/logout", nil); rr.Code != http.StatusNoContent {
		t.Fatalf("logout: %d", rr.Code)
	}
	rr := e.do(t, devi, http.MethodPost, "/api/v1/orgs/nordic/devices/"+reg.Device.ID.String()+"/revoke", nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("revoke after logout: %d", rr.Code)
	}
	if len(e.broker.Clients) != 1 {
		t.Fatal("revoked after logout")
	}
}
