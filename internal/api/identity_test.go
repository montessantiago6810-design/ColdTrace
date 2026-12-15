package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/alerts"
	"github.com/montessantiago6810-design/coldtrace/internal/alerts/alertstest"
	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/auth/authtest"
	"github.com/montessantiago6810-design/coldtrace/internal/cases"
	"github.com/montessantiago6810-design/coldtrace/internal/cases/casestest"
	"github.com/montessantiago6810-design/coldtrace/internal/devices"
	"github.com/montessantiago6810-design/coldtrace/internal/devices/devicetest"
	"github.com/montessantiago6810-design/coldtrace/internal/live"
	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
	"github.com/montessantiago6810-design/coldtrace/internal/shipments/shipmentstest"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
)

const pw = "correct horse battery"

type fakeMembers struct{ st *authtest.Store }

func (f fakeMembers) OrgMembers(context.Context, uuid.UUID) ([]store.Member, error) {
	return []store.Member{{UserID: uuid.New(), Email: "dana@nordic.test", DisplayName: "Dana", Roles: []auth.Role{auth.RoleDispatcher}}}, nil
}

type env struct {
	h      http.Handler
	auth   *authtest.Store
	broker *devicetest.Broker
	devs   *devicetest.Store
	ships  *shipmentstest.Store
	alerts *alertstest.Store
	cases  *casestest.Store
	board  *fakeBoard
	hub    *live.Hub
	// streamsDone is closed by stopStreams (server shutdown).
	streamsDone chan struct{}
	orgs        map[string]uuid.UUID
}

func (e *env) orgID(slug string) uuid.UUID { return e.orgs[slug] }

func newEnv(t *testing.T, secure bool) *env {
	t.Helper()
	return newEnvWith(t, secure, nil)
}

// newEnvWith is newEnv with a hook that adjusts the handler options.
func newEnvWith(t *testing.T, secure bool, adjust func(*Options)) *env {
	t.Helper()
	st := authtest.NewStore()
	orgs := map[string]uuid.UUID{"nordic": st.AddOrg("nordic", "Nordic"), "fresh": st.AddOrg("fresh", "Fresh")}
	st.AddUser("dana@nordic.test", "Dana", pw, map[string][]auth.Role{"nordic": {auth.RoleDispatcher}})
	st.AddUser("ari@nordic.test", "Ari", pw, map[string][]auth.Role{"nordic": {auth.RoleAuditor}})
	st.AddUser("devi@nordic.test", "Devi", pw, map[string][]auth.Role{"nordic": {auth.RoleDeviceAdmin}})
	st.AddUser("felix@fresh.test", "Felix", pw, map[string][]auth.Role{"fresh": {auth.RoleDeviceAdmin}})
	st.AddUser("quinn@nordic.test", "Quinn", pw, map[string][]auth.Role{"nordic": {auth.RoleQualityReviewer}})
	st.AddUser("fran@fresh.test", "Fran", pw, map[string][]auth.Role{"fresh": {auth.RoleDispatcher, auth.RoleQualityReviewer}})
	st.AddUser("sam@nordic.test", "Sam", pw, map[string][]auth.Role{"nordic": {auth.RoleSiteManager}})

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	br, ds, ss, as := devicetest.NewBroker(), devicetest.NewStore(), shipmentstest.NewStore(), alertstest.NewStore()
	cs, fb, hub, done := casestest.NewStore(), &fakeBoard{}, live.NewHub(0), make(chan struct{})
	opts := Options{
		Logger:    logger,
		Auth:      auth.NewService(st, auth.DefaultPolicy, authtest.FastParams, nil),
		Cookie:    auth.CookieConfig{Secure: secure},
		Members:   fakeMembers{st},
		Devices:   devices.NewService(ds, br, nil, logger),
		Shipments: shipments.NewService(ss, nil),
		Alerts:    alerts.NewService(as, nil),
		Cases:     cases.NewService(cs, nil).WithDispositions(cs),
		Board:     fb,
		Live:      hub,
		// Short heartbeats so stream tests see session checks quickly.
		StreamHeartbeat: 50 * time.Millisecond,
		StreamMaxAge:    10 * time.Second,
		StreamsDone:     done,
		LoginLimiter:    auth.NewLoginLimiter(3, time.Minute, nil),
	}
	if adjust != nil {
		adjust(&opts)
	}
	h := NewHandler(opts)
	return &env{h: h, auth: st, broker: br, devs: ds, ships: ss, alerts: as, cases: cs, board: fb, hub: hub, streamsDone: done, orgs: orgs}
}

// client is a signed-in caller: its cookie and CSRF token.
type client struct {
	cookie *http.Cookie
	csrf   string
}

func (e *env) do(t *testing.T, c *client, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c != nil {
		if c.cookie != nil {
			req.AddCookie(c.cookie)
		}
		if c.csrf != "" {
			req.Header.Set(auth.CSRFHeader, c.csrf)
		}
	}
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, req)
	return rr
}

func (e *env) login(t *testing.T, email string) *client {
	t.Helper()
	rr := e.do(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]string{"email": email, "password": pw})
	if rr.Code != http.StatusOK {
		t.Fatalf("login %s: %d %s", email, rr.Code, rr.Body)
	}
	var body SessionResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &body)
	cookies := rr.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies %v", cookies)
	}
	return &client{cookie: cookies[0], csrf: body.CSRFToken}
}

func code(t *testing.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	var b struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &b)
	return b.Code
}

func TestLoginSetsHardenedCookie(t *testing.T) {
	for _, secure := range []bool{false, true} {
		e := newEnv(t, secure)
		c := e.login(t, "Devi@Nordic.test")
		ck := c.cookie
		wantName := auth.CookieName
		if secure {
			wantName = auth.SecureCookieName
		}
		if ck.Name != wantName || !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.Path != "/" || ck.Secure != secure || ck.MaxAge <= 0 {
			t.Fatalf("secure=%v cookie %+v", secure, ck)
		}
		if c.csrf == "" {
			t.Fatal("no CSRF token in the login response")
		}
	}
}

func TestSessionEndpoint(t *testing.T) {
	e := newEnv(t, false)
	if rr := e.do(t, nil, http.MethodGet, "/api/v1/auth/session", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", rr.Code)
	}
	c := e.login(t, "devi@nordic.test")
	rr := e.do(t, &client{cookie: c.cookie}, http.MethodGet, "/api/v1/auth/session", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("session: %d", rr.Code)
	}
	var body SessionResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &body)
	if body.User.Email != "devi@nordic.test" || body.CSRFToken != "" || len(body.Memberships) != 1 {
		t.Fatalf("body %+v", body)
	}
	m := body.Memberships[0]
	if m.OrgSlug != "nordic" || len(m.Permissions) != 5 {
		t.Fatalf("membership %+v", m)
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("session response cacheable")
	}
}

func TestLoginErrors(t *testing.T) {
	e := newEnv(t, false)
	bad := map[string]string{"email": "dana@nordic.test", "password": "wrong password!"}
	if rr := e.do(t, nil, http.MethodPost, "/api/v1/auth/login", bad); rr.Code != http.StatusUnauthorized || code(t, rr) != "invalid_credentials" {
		t.Fatalf("wrong password: %d %s", rr.Code, rr.Body)
	}
	unknown := map[string]string{"email": "nobody@nordic.test", "password": pw}
	if rr := e.do(t, nil, http.MethodPost, "/api/v1/auth/login", unknown); rr.Code != http.StatusUnauthorized || code(t, rr) != "invalid_credentials" {
		t.Fatalf("unknown email: %d", rr.Code)
	}
	extra := map[string]string{"email": "dana@nordic.test", "password": pw, "role": "device_admin"}
	if rr := e.do(t, nil, http.MethodPost, "/api/v1/auth/login", extra); rr.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rr.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader("email=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("form post: %d", rr.Code)
	}
	big := map[string]string{"email": "dana@nordic.test", "password": strings.Repeat("x", 70_000)}
	if rr := e.do(t, nil, http.MethodPost, "/api/v1/auth/login", big); rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("large body: %d", rr.Code)
	}
}

func TestLoginRateLimit(t *testing.T) {
	e := newEnv(t, false)
	bad := map[string]string{"email": "dana@nordic.test", "password": "wrong password!"}
	for range 3 {
		e.do(t, nil, http.MethodPost, "/api/v1/auth/login", bad)
	}
	good := map[string]string{"email": "DANA@nordic.test", "password": pw}
	rr := e.do(t, nil, http.MethodPost, "/api/v1/auth/login", good)
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("after 3 failures: %d", rr.Code)
	}
	e.login(t, "ari@nordic.test") // other accounts unaffected
}

func TestCSRFRequiredForStateChanges(t *testing.T) {
	e := newEnv(t, false)
	c := e.login(t, "devi@nordic.test")
	dev := map[string]string{"serial": "LOG-1", "kind": "sensor", "displayName": "Probe", "calibrationDueOn": "2027-06-30"}

	for name, cl := range map[string]*client{
		"no header":        {cookie: c.cookie},
		"wrong token":      {cookie: c.cookie, csrf: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
		"other user token": {cookie: c.cookie, csrf: e.login(t, "ari@nordic.test").csrf},
	} {
		rr := e.do(t, cl, http.MethodPost, "/api/v1/orgs/nordic/devices", dev)
		if rr.Code != http.StatusForbidden || code(t, rr) != "csrf_failed" {
			t.Errorf("%s: %d %s", name, rr.Code, rr.Body)
		}
	}
	if e.devs.Count() != 0 {
		t.Fatal("device created without CSRF token")
	}
	if rr := e.do(t, &client{cookie: c.cookie}, http.MethodPost, "/api/v1/auth/logout", nil); rr.Code != http.StatusForbidden {
		t.Fatalf("logout without CSRF: %d", rr.Code)
	}
}

func TestLogout(t *testing.T) {
	e := newEnv(t, false)
	c := e.login(t, "dana@nordic.test")
	rr := e.do(t, c, http.MethodPost, "/api/v1/auth/logout", nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("logout: %d", rr.Code)
	}
	if ck := rr.Result().Cookies(); len(ck) != 1 || ck[0].MaxAge >= 0 {
		t.Fatalf("cookie not cleared: %v", ck)
	}
	if rr := e.do(t, c, http.MethodGet, "/api/v1/auth/session", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("session after logout: %d", rr.Code)
	}
}

func TestOrgScopingAndRoles(t *testing.T) {
	e := newEnv(t, false)
	dana, ari, devi, felix := e.login(t, "dana@nordic.test"), e.login(t, "ari@nordic.test"), e.login(t, "devi@nordic.test"), e.login(t, "felix@fresh.test")

	cases := []struct {
		name   string
		c      *client
		method string
		path   string
		want   int
	}{
		{"anonymous devices", nil, "GET", "/api/v1/orgs/nordic/devices", 401},
		{"dispatcher reads devices", dana, "GET", "/api/v1/orgs/nordic/devices", 200},
		{"dispatcher cannot list members", dana, "GET", "/api/v1/orgs/nordic/members", 403},
		{"auditor lists members", ari, "GET", "/api/v1/orgs/nordic/members", 200},
		{"auditor cannot register", ari, "POST", "/api/v1/orgs/nordic/devices", 403},
		{"dispatcher cannot register", dana, "POST", "/api/v1/orgs/nordic/devices", 403},
		{"other org is 404", felix, "GET", "/api/v1/orgs/nordic/devices", 404},
		{"unknown org is 404", devi, "GET", "/api/v1/orgs/no-such-org/devices", 404},
		{"other org register is 404", felix, "POST", "/api/v1/orgs/nordic/devices", 404},
	}
	body := map[string]string{"serial": "LOG-1", "kind": "sensor", "displayName": "Probe", "calibrationDueOn": "2027-06-30"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var b any
			if tc.method == "POST" {
				b = body
			}
			if rr := e.do(t, tc.c, tc.method, tc.path, b); rr.Code != tc.want {
				t.Fatalf("%d, want %d: %s", rr.Code, tc.want, rr.Body)
			}
		})
	}
	if e.devs.Count() != 0 {
		t.Fatal("a refused request created a device")
	}
}

func TestDeviceLifecycle(t *testing.T) {
	e := newEnv(t, false)
	devi, felix := e.login(t, "devi@nordic.test"), e.login(t, "felix@fresh.test")
	body := map[string]string{"serial": "LOG-0001", "kind": "sensor", "displayName": "Reefer 7 probe", "calibrationDueOn": "2027-06-30"}

	rr := e.do(t, devi, http.MethodPost, "/api/v1/orgs/nordic/devices", body)
	if rr.Code != http.StatusCreated {
		t.Fatalf("register: %d %s", rr.Code, rr.Body)
	}
	var reg RegisteredJSON
	_ = json.Unmarshal(rr.Body.Bytes(), &reg)
	if reg.Device.Status != "active" || reg.Credentials.Password == "" || len(reg.Credentials.Topics) != 2 ||
		rr.Header().Get("Location") != "/api/v1/orgs/nordic/devices/"+reg.Device.ID.String() {
		t.Fatalf("registered %+v", reg)
	}
	if !strings.Contains(reg.Credentials.Topics[0], reg.Device.ID.String()) {
		t.Fatalf("topic %q", reg.Credentials.Topics[0])
	}

	if rr := e.do(t, devi, http.MethodPost, "/api/v1/orgs/nordic/devices", body); rr.Code != http.StatusConflict || code(t, rr) != "serial_taken" {
		t.Fatalf("duplicate: %d", rr.Code)
	}

	devPath := "/api/v1/orgs/nordic/devices/" + reg.Device.ID.String()
	rr = e.do(t, devi, http.MethodGet, devPath, nil)
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), reg.Credentials.Password) {
		t.Fatalf("get: %d (secret must never be returned again)", rr.Code)
	}
	rr = e.do(t, devi, http.MethodGet, "/api/v1/orgs/nordic/devices", nil)
	if strings.Contains(rr.Body.String(), reg.Credentials.Password) || !strings.Contains(rr.Body.String(), "LOG-0001") {
		t.Fatalf("list: %s", rr.Body)
	}

	// A device admin of another org can neither see nor revoke it, even
	// through their own org's path.
	if rr := e.do(t, felix, http.MethodGet, "/api/v1/orgs/fresh/devices/"+reg.Device.ID.String(), nil); rr.Code != http.StatusNotFound {
		t.Fatalf("cross-org get: %d", rr.Code)
	}
	if rr := e.do(t, felix, http.MethodPost, "/api/v1/orgs/fresh/devices/"+reg.Device.ID.String()+"/revoke", nil); rr.Code != http.StatusNotFound {
		t.Fatalf("cross-org revoke: %d", rr.Code)
	}
	if rr := e.do(t, devi, http.MethodGet, "/api/v1/orgs/nordic/devices/not-a-uuid", nil); rr.Code != http.StatusNotFound {
		t.Fatalf("malformed id: %d", rr.Code)
	}

	rr = e.do(t, devi, http.MethodPost, devPath+"/revoke", nil)
	var revoked DeviceJSON
	_ = json.Unmarshal(rr.Body.Bytes(), &revoked)
	if rr.Code != http.StatusOK || revoked.Status != "revoked" || revoked.RevokedAt == nil {
		t.Fatalf("revoke: %d %s", rr.Code, rr.Body)
	}
	if len(e.broker.Clients) != 0 {
		t.Fatal("broker client survived revocation")
	}
	if rr := e.do(t, devi, http.MethodPost, devPath+"/revoke", nil); rr.Code != http.StatusConflict || code(t, rr) != "already_revoked" {
		t.Fatalf("second revoke: %d", rr.Code)
	}
}

func TestDeviceValidationAndBrokerOutage(t *testing.T) {
	e := newEnv(t, false)
	devi := e.login(t, "devi@nordic.test")

	rr := e.do(t, devi, http.MethodPost, "/api/v1/orgs/nordic/devices", map[string]string{"serial": "", "kind": "probe", "displayName": "", "calibrationDueOn": "soon"})
	var verr struct {
		Code   string            `json:"code"`
		Fields map[string]string `json:"fields"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &verr)
	if rr.Code != http.StatusUnprocessableEntity || len(verr.Fields) != 4 {
		t.Fatalf("validation: %d %s", rr.Code, rr.Body)
	}

	e.broker.Fail = errors.New("connection refused")
	body := map[string]string{"serial": "LOG-2", "kind": "gateway", "displayName": "Truck 12 gateway", "calibrationDueOn": "2027-01-15"}
	if rr := e.do(t, devi, http.MethodPost, "/api/v1/orgs/nordic/devices", body); rr.Code != http.StatusServiceUnavailable || code(t, rr) != "broker_unavailable" {
		t.Fatalf("broker down: %d", rr.Code)
	}
	if e.devs.Count() != 0 {
		t.Fatal("device saved while the broker was down")
	}
}

func TestHealthOnlyWithoutAuth(t *testing.T) {
	rr := httptest.NewRecorder()
	NewHandler(Options{}).ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader("{}")))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("login route without auth configured: %d", rr.Code)
	}
}
