package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/live"
)

// rawStream opens the stream with a hand-built request and returns its
// status; the body is closed before returning.
func rawStream(t *testing.T, srv *httptest.Server, path string, edit func(*http.Request)) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
	edit(req)
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

// The stream only accepts the session cookie: the token in a header or in
// the URL (where it would end up in proxy logs) opens nothing.
func TestStreamAcceptsOnlyTheSessionCookie(t *testing.T) {
	e := newEnv(t, false)
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close)
	dana := e.login(t, "dana@nordic.test")
	token := dana.cookie.Value
	path := "/api/v1/orgs/nordic/stream"

	refused := map[string]func(*http.Request){
		"bearer header": func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) },
		"token in the query": func(r *http.Request) {
			r.URL.RawQuery = url.Values{"token": {token}, "session": {token}}.Encode()
		},
		"cookie under another name": func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: "session", Value: token})
		},
		// The first character carries six full bits (the last one may only
		// carry padding bits that decode the same).
		"cookie value altered": func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: dana.cookie.Name, Value: flip(token[0]) + token[1:]})
		},
		"cookie value truncated": func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: dana.cookie.Name, Value: token[:len(token)/2]})
		},
		"CSRF token as the cookie": func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: dana.cookie.Name, Value: dana.csrf})
		},
	}
	for name, edit := range refused {
		if got := rawStream(t, srv, path, edit); got != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, got)
		}
	}
	if got := rawStream(t, srv, path, func(r *http.Request) { r.AddCookie(dana.cookie) }); got != http.StatusOK {
		t.Fatalf("real cookie: status %d", got)
	}

	// A signed-out cookie cannot reopen it.
	want(t, e.do(t, dana, http.MethodPost, "/api/v1/auth/logout", nil), http.StatusNoContent, "")
	if got := rawStream(t, srv, path, func(r *http.Request) { r.AddCookie(dana.cookie) }); got != http.StatusUnauthorized {
		t.Fatalf("signed-out cookie: status %d", got)
	}
	// Only GET opens a stream.
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		if rr := e.do(t, e.login(t, "ari@nordic.test"), m, path, nil); rr.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status %d, want 405", m, rr.Code)
		}
	}
	waitSubscribers(t, e.hub, 0)
}

func flip(c byte) string {
	if c == 'A' {
		return "B"
	}
	return "A"
}

func TestStreamEndsWhenTheUserIsDisabled(t *testing.T) {
	e := newEnv(t, false)
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close)
	_, events := openStream(t, srv, e.login(t, "ari@nordic.test"), "nordic")
	if ev := next(t, events); ev.name != "ready" {
		t.Fatalf("got %+v", ev)
	}
	e.auth.Disable("ari@nordic.test")
	if ev := next(t, events); ev.name != "end" || !strings.Contains(ev.data, "session_ended") {
		t.Fatalf("got %+v, want end session_ended", ev)
	}
	waitSubscribers(t, e.hub, 0)
}

// A database hiccup during a heartbeat check neither ends the stream nor
// lets it outlive a revocation: once lookups work again, the next
// heartbeat applies what changed meanwhile.
func TestStreamSurvivesAuthOutageButNotRevocation(t *testing.T) {
	e := newEnv(t, false)
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close)
	_, events := openStream(t, srv, e.login(t, "ari@nordic.test"), "nordic")
	if ev := next(t, events); ev.name != "ready" {
		t.Fatalf("got %+v", ev)
	}
	waitSubscribers(t, e.hub, 1)

	e.auth.FailLookups(errors.New("connection refused"))
	for range 3 { // several failed checks in a row
		select {
		case ev := <-events:
			if ev.name != "heartbeat" {
				t.Fatalf("during the outage got %+v", ev)
			}
		case <-time.After(time.Second):
			t.Fatal("no heartbeat during the outage")
		}
	}
	// Notices still flow while the checks fail.
	id := uuid.New()
	e.hub.Publish(live.Notice{OrgID: e.orgID("nordic"), Kind: live.KindShipment, ID: id})
	if ev := next(t, events); ev.name != "change" || !strings.Contains(ev.data, id.String()) {
		t.Fatalf("got %+v", ev)
	}

	e.auth.SetRoles("ari@nordic.test", "nordic", nil)
	e.auth.FailLookups(nil)
	if ev := next(t, events); ev.name != "end" || !strings.Contains(ev.data, "access_revoked") {
		t.Fatalf("after the outage got %+v", ev)
	}
	waitSubscribers(t, e.hub, 0)
}

// One person in two organizations has two independent streams: notices
// never cross, and losing one membership ends only that stream.
func TestStreamsOfTwoOrgsStaySeparate(t *testing.T) {
	e := newEnv(t, false)
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close)
	e.auth.SetRoles("fran@fresh.test", "nordic", []auth.Role{auth.RoleAuditor})
	fran := e.login(t, "fran@fresh.test")

	_, nordic := openStream(t, srv, fran, "nordic")
	_, fresh := openStream(t, srv, fran, "fresh")
	for _, ch := range []<-chan sseEvent{nordic, fresh} {
		if ev := next(t, ch); ev.name != "ready" {
			t.Fatalf("got %+v", ev)
		}
	}
	waitSubscribers(t, e.hub, 2)

	nordicID, freshID := uuid.New(), uuid.New()
	e.hub.Publish(live.Notice{OrgID: e.orgID("nordic"), Kind: live.KindCase, ID: nordicID})
	e.hub.Publish(live.Notice{OrgID: e.orgID("fresh"), Kind: live.KindCase, ID: freshID})
	if ev := next(t, nordic); !strings.Contains(ev.data, nordicID.String()) {
		t.Fatalf("nordic got %+v", ev)
	}
	if ev := next(t, fresh); !strings.Contains(ev.data, freshID.String()) {
		t.Fatalf("fresh got %+v", ev)
	}

	e.auth.SetRoles("fran@fresh.test", "nordic", nil)
	if ev := next(t, nordic); ev.name != "end" || !strings.Contains(ev.data, "access_revoked") {
		t.Fatalf("nordic got %+v", ev)
	}
	waitSubscribers(t, e.hub, 1)
	later := uuid.New()
	e.hub.Publish(live.Notice{OrgID: e.orgID("nordic"), Kind: live.KindCase, ID: uuid.New()})
	e.hub.Publish(live.Notice{OrgID: e.orgID("fresh"), Kind: live.KindAlert, ID: later})
	if ev := next(t, fresh); ev.name != "change" || !strings.Contains(ev.data, later.String()) {
		t.Fatalf("fresh after the nordic revocation got %+v", ev)
	}
}

func TestStreamEndsAtMaxAge(t *testing.T) {
	e := newEnvWith(t, false, func(o *Options) {
		o.StreamHeartbeat = time.Hour // only the age limit can end it
		o.StreamMaxAge = 150 * time.Millisecond
	})
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close)
	_, events := openStream(t, srv, e.login(t, "dana@nordic.test"), "nordic")
	if ev := next(t, events); ev.name != "ready" || !strings.Contains(ev.data, `"heartbeatSeconds":3600`) {
		t.Fatalf("got %+v", ev)
	}
	if ev := next(t, events); ev.name != "end" || !strings.Contains(ev.data, "max_age") {
		t.Fatalf("got %+v, want end max_age", ev)
	}
	if ev := next(t, events); ev.name != "<closed>" {
		t.Fatalf("stream still open: %+v", ev)
	}
	waitSubscribers(t, e.hub, 0)
}
