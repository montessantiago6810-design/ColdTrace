package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/live"
)

type sseEvent struct {
	name string
	data string
}

// streamOpen is the answer to opening a stream.
type streamOpen struct {
	status int
	header http.Header
}

// openStream connects to the stream as c and returns the status, headers
// and a channel of events. The channel closes when the server ends the
// stream; the body is closed when the test ends.
func openStream(t *testing.T, srv *httptest.Server, c *client, org string) (streamOpen, <-chan sseEvent) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/orgs/"+org+"/stream", nil)
	if c != nil {
		req.AddCookie(c.cookie)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	events := make(chan sseEvent, 64)
	opened := streamOpen{status: res.StatusCode, header: res.Header}
	if res.StatusCode != http.StatusOK {
		close(events)
		return opened, events
	}
	go func() {
		defer close(events)
		sc := bufio.NewScanner(res.Body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if ev.name != "" {
					events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return opened, events
}

// next returns the next event that is not a heartbeat.
func next(t *testing.T, events <-chan sseEvent) sseEvent {
	t.Helper()
	timeout := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return sseEvent{name: "<closed>"}
			}
			if ev.name != "heartbeat" {
				return ev
			}
		case <-timeout:
			t.Fatal("no event within 3 s")
		}
	}
}

func TestStreamDeliversOrgNoticesOnly(t *testing.T) {
	e := newEnv(t, false)
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close) // runs after the streams are canceled
	dana, fran := e.login(t, "dana@nordic.test"), e.login(t, "fran@fresh.test")

	res, nordic := openStream(t, srv, dana, "nordic")
	if ct := res.header.Get("Content-Type"); ct != "text/event-stream" || res.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("headers %v", res.header)
	}
	if ev := next(t, nordic); ev.name != "ready" || !strings.Contains(ev.data, `"org":"nordic"`) {
		t.Fatalf("first event %+v", ev)
	}
	_, fresh := openStream(t, srv, fran, "fresh")
	if ev := next(t, fresh); ev.name != "ready" {
		t.Fatalf("first event %+v", ev)
	}
	waitSubscribers(t, e.hub, 2)

	alertID := uuid.New()
	e.hub.Publish(live.Notice{OrgID: e.orgID("fresh"), Kind: live.KindShipment, ID: uuid.New()})
	e.hub.Publish(live.Notice{OrgID: e.orgID("nordic"), Kind: live.KindAlert, ID: alertID})
	ev := next(t, nordic)
	var n live.Notice
	if ev.name != "change" || json.Unmarshal([]byte(ev.data), &n) != nil || n.Kind != live.KindAlert || n.ID != alertID {
		t.Fatalf("nordic got %+v", ev)
	}
	if strings.Contains(ev.data, e.orgID("nordic").String()) {
		t.Fatalf("notice leaks the org id: %s", ev.data)
	}
	if ev := next(t, fresh); ev.name != "change" || strings.Contains(ev.data, alertID.String()) {
		t.Fatalf("fresh got %+v", ev)
	}

	// A lost-notice signal reaches everyone as resync.
	e.hub.Resync()
	if ev := next(t, nordic); ev.name != "resync" {
		t.Fatalf("got %+v, want resync", ev)
	}

	// Heartbeats keep coming while nothing changes.
	select {
	case ev := <-nordic:
		if ev.name != "heartbeat" {
			t.Fatalf("got %+v, want heartbeat", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("no heartbeat")
	}
}

func TestStreamGuards(t *testing.T) {
	e := newEnv(t, false)
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close) // runs after the streams are canceled

	res, _ := openStream(t, srv, nil, "nordic")
	if res.status != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", res.status)
	}
	res, _ = openStream(t, srv, e.login(t, "devi@nordic.test"), "nordic")
	if res.status != http.StatusForbidden {
		t.Fatalf("device admin: %d", res.status)
	}
	res, _ = openStream(t, srv, e.login(t, "fran@fresh.test"), "nordic")
	if res.status != http.StatusNotFound {
		t.Fatalf("other org: %d", res.status)
	}
	if e.hub.Subscribers() != 0 {
		t.Fatalf("refused streams subscribed: %d", e.hub.Subscribers())
	}
}

func TestStreamEndsWithSessionAndAccess(t *testing.T) {
	e := newEnv(t, false)
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close) // runs after the streams are canceled

	// Signing out ends the stream at the next heartbeat.
	dana := e.login(t, "dana@nordic.test")
	_, events := openStream(t, srv, dana, "nordic")
	if ev := next(t, events); ev.name != "ready" {
		t.Fatalf("got %+v", ev)
	}
	want(t, e.do(t, dana, http.MethodPost, "/api/v1/auth/logout", nil), http.StatusNoContent, "")
	if ev := next(t, events); ev.name != "end" || !strings.Contains(ev.data, "session_ended") {
		t.Fatalf("after logout got %+v", ev)
	}
	if ev := next(t, events); ev.name != "<closed>" {
		t.Fatalf("stream still open: %+v", ev)
	}

	// Losing the role ends it too, and so does losing the membership.
	for _, roles := range [][]auth.Role{{auth.RoleDeviceAdmin}, nil} {
		ari := e.login(t, "ari@nordic.test")
		_, events = openStream(t, srv, ari, "nordic")
		if ev := next(t, events); ev.name != "ready" {
			t.Fatalf("got %+v", ev)
		}
		e.auth.SetRoles("ari@nordic.test", "nordic", roles)
		if ev := next(t, events); ev.name != "end" || !strings.Contains(ev.data, "access_revoked") {
			t.Fatalf("roles %v: got %+v", roles, ev)
		}
		e.auth.SetRoles("ari@nordic.test", "nordic", []auth.Role{auth.RoleAuditor})
	}
	waitSubscribers(t, e.hub, 0)
}

func TestStreamEndsOnShutdown(t *testing.T) {
	e := newEnv(t, false)
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close) // runs after the streams are canceled
	_, events := openStream(t, srv, e.login(t, "quinn@nordic.test"), "nordic")
	if ev := next(t, events); ev.name != "ready" {
		t.Fatalf("got %+v", ev)
	}
	close(e.streamsDone)
	if ev := next(t, events); ev.name != "end" || !strings.Contains(ev.data, "shutdown") {
		t.Fatalf("got %+v", ev)
	}
	waitSubscribers(t, e.hub, 0)
}

func waitSubscribers(t *testing.T, h *live.Hub, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for h.Subscribers() != n {
		if time.Now().After(deadline) {
			t.Fatalf("subscribers = %d, want %d", h.Subscribers(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
