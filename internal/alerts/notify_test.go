package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/jobs"
)

type fakeRelayStore struct {
	events  []OutboxEvent
	alerts  map[uuid.UUID]Alert
	members map[auth.Role][]Recipient
	asked   [][]auth.Role
}

func (f *fakeRelayStore) Recipients(_ context.Context, _ uuid.UUID, roles []auth.Role) ([]Recipient, error) {
	f.asked = append(f.asked, roles)
	var out []Recipient
	for _, r := range roles {
		for _, m := range f.members[r] {
			if !slices.Contains(out, m) {
				out = append(out, m)
			}
		}
	}
	return out, nil
}

func (f *fakeRelayStore) Get(_ context.Context, _ uuid.UUID, id uuid.UUID) (Detail, error) {
	a, ok := f.alerts[id]
	if !ok {
		return Detail{}, ErrNotFound
	}
	return Detail{Alert: a}, nil
}

func (f *fakeRelayStore) ShipmentReference(context.Context, uuid.UUID, uuid.UUID) (string, error) {
	return "SHP-0042", nil
}

type fakeNotifier struct {
	sent []Notification
	fail map[int64]bool
}

func (f *fakeNotifier) Send(_ context.Context, n Notification) error {
	if f.fail[n.EventID] {
		return errors.New("smtp down")
	}
	f.sent = append(f.sent, n)
	return nil
}

func payload(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRelay(t *testing.T) {
	org := uuid.New()
	opened := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	limit, observed := int64(1800000), int64(2520000)
	open := Alert{ID: uuid.New(), OrgID: org, ShipmentID: uuid.New(), ShipmentReference: "SHP-0042", DeviceSerial: "SN-7",
		RuleID: "R-EXC-DUR-1", Rule: "excursion_duration", Direction: "high", Status: StatusOpen,
		EpisodeStart: opened.Add(-42 * time.Minute), EpisodeEnd: opened, LimitMs: &limit, ObservedMs: &observed, OpenedAt: opened}
	acked := open
	acked.ID, acked.Status = uuid.New(), StatusAcknowledged

	st := &fakeRelayStore{
		alerts: map[uuid.UUID]Alert{open.ID: open, acked.ID: acked},
		members: map[auth.Role][]Recipient{
			auth.RoleDispatcher:      {{Email: "dana@nordic.test", Name: "Dana"}},
			auth.RoleSiteManager:     {{Email: "sam@nordic.test", Name: "Sam"}},
			auth.RoleQualityReviewer: {{Email: "quinn@nordic.test", Name: "Quinn"}},
		},
		events: []OutboxEvent{
			{ID: 1, OrgID: org, Type: TypeAlertOpened, Payload: payload(t, map[string]any{"alertId": open.ID})},
			{ID: 2, OrgID: org, Type: TypeAlertEscalated, Payload: payload(t, map[string]any{"alertId": open.ID, "level": 1})},
			{ID: 3, OrgID: org, Type: TypeAlertEscalated, Payload: payload(t, map[string]any{"alertId": acked.ID, "level": 2})},
			{ID: 4, OrgID: org, Type: TypeAlertAcknowledged, Payload: payload(t, map[string]any{"alertId": acked.ID})},
			{ID: 5, OrgID: org, Type: TypePostCloseData, Payload: payload(t, map[string]any{"shipmentId": uuid.New(), "deviceId": uuid.New(), "firstReceivedAt": opened})},
			{ID: 6, OrgID: org, Type: TypeAlertOpened, Payload: payload(t, map[string]any{"alertId": open.ID})},
			{ID: 7, OrgID: org, Type: "device.unknown_thing", Payload: payload(t, map[string]any{})},
			{ID: 8, OrgID: org, Type: TypeAlertOpened, Payload: json.RawMessage(`{"alertId":"nope"}`)},
		},
	}
	nt := &fakeNotifier{fail: map[int64]bool{6: true}}
	r := NewRelay(st, nt, nil)

	ctx := context.Background()
	// Deliver every event the way the notify jobs would.
	errs := map[int64]error{}
	for _, ev := range st.events {
		if err := r.Deliver(ctx, ev); err != nil {
			errs[ev.ID] = err
		}
	}
	if len(errs) != 2 || errs[6] == nil || errs[8] == nil {
		t.Fatalf("errors %v; want 6 (notifier) and 8 (payload)", errs)
	}
	// A notifier outage is worth retrying; a broken payload is not.
	if jobs.IsPermanent(errs[6]) || !jobs.IsPermanent(errs[8]) {
		t.Fatalf("permanence: 6=%v 8=%v", jobs.IsPermanent(errs[6]), jobs.IsPermanent(errs[8]))
	}
	ids := make([]int64, len(nt.sent))
	for i, s := range nt.sent {
		ids[i] = s.EventID
	}
	// 3: acknowledged before delivery; 4 and 7 notify nobody.
	if !slices.Equal(ids, []int64{1, 2, 5}) {
		t.Fatalf("sent %v", ids)
	}
	to := func(n Notification) []string {
		var out []string
		for _, r := range n.To {
			out = append(out, r.Email)
		}
		return out
	}
	if got := to(nt.sent[0]); !slices.Equal(got, []string{"dana@nordic.test"}) {
		t.Errorf("opened to %v", got)
	}
	if got := to(nt.sent[1]); !slices.Equal(got, []string{"dana@nordic.test", "sam@nordic.test"}) {
		t.Errorf("level 1 to %v", got)
	}
	if got := to(nt.sent[2]); !slices.Equal(got, []string{"quinn@nordic.test"}) {
		t.Errorf("post-close to %v", got)
	}
	if !strings.Contains(nt.sent[1].Subject, "Escalated (level 1)") || !strings.Contains(nt.sent[0].Body, "Observed: 42 min (limit 30 min)") ||
		!strings.Contains(nt.sent[0].Subject, "SHP-0042") {
		t.Errorf("messages: %+v", nt.sent[:2])
	}

	// Retried once the notifier is back, it goes through.
	delete(nt.fail, 6)
	if err := r.Deliver(ctx, st.events[5]); err != nil || nt.sent[len(nt.sent)-1].EventID != 6 {
		t.Fatalf("retry: %v", err)
	}
	// An alert that does not exist is permanent too.
	missing := OutboxEvent{ID: 10, OrgID: org, Type: TypeAlertOpened, Payload: payload(t, map[string]any{"alertId": uuid.New()})}
	if err := r.Deliver(ctx, missing); !jobs.IsPermanent(err) || !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing alert: %v", err)
	}

	// Nobody holds the role: done without sending.
	st.members = nil
	sent := len(nt.sent)
	if err := r.Deliver(ctx, st.events[0]); err != nil || len(nt.sent) != sent {
		t.Fatalf("no recipients: %v, sent %d", err, len(nt.sent)-sent)
	}
}

func TestEventFromJob(t *testing.T) {
	org := uuid.New()
	ev, err := EventFromJob(jobs.Job{OrgID: org, Payload: json.RawMessage(
		`{"eventId":12,"type":"alert.opened","aggregateType":"alert","aggregateId":"5b0f6f7e-1111-4a5e-9b1f-2c3d4e5f6a7b",` +
			`"payload":{"alertId":"5b0f6f7e-1111-4a5e-9b1f-2c3d4e5f6a7b"},"createdAt":"2026-12-09T11:00:00+01:00"}`)})
	if err != nil || ev.ID != 12 || ev.OrgID != org || ev.Type != TypeAlertOpened || ev.CreatedAt.Location() != time.UTC ||
		ev.CreatedAt.Hour() != 10 || !strings.Contains(string(ev.Payload), "alertId") {
		t.Fatalf("event %+v, %v", ev, err)
	}
	r := NewRelay(&fakeRelayStore{}, &fakeNotifier{}, nil)
	for _, bad := range []string{`not json`, `{}`, `{"eventId":0,"type":"alert.opened"}`, `{"eventId":3}`} {
		if _, err := EventFromJob(jobs.Job{Payload: json.RawMessage(bad)}); err == nil {
			t.Errorf("%s accepted", bad)
		}
		if err := r.Handler()(context.Background(), jobs.Job{Payload: json.RawMessage(bad)}); !jobs.IsPermanent(err) {
			t.Errorf("%s: handler error %v is not permanent", bad, err)
		}
	}
}

func TestMessageHeadersStaySingleLine(t *testing.T) {
	n := Notification{
		EventID: 42, Type: TypeAlertOpened, CreatedAt: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC),
		Subject: "Alert on SHP-1\r\nBcc: attacker@example.com", Body: "line 1\nline 2",
		To: []Recipient{{Email: "dana@nordic.test", Name: "Dana \"Ops\"\nX-Evil: 1"}, {Email: "zoë@nordic.test"}},
	}
	msg := Message(n, "ColdTrace <alerts@coldtrace.invalid>")
	head, body, ok := strings.Cut(msg, "\r\n\r\n")
	if !ok {
		t.Fatal("no header/body separator")
	}
	for _, line := range strings.Split(head, "\r\n") {
		if strings.HasPrefix(line, "Bcc:") || strings.HasPrefix(line, "X-Evil:") {
			t.Fatalf("header injected: %q", line)
		}
		if strings.ContainsAny(line, "\r\n") {
			t.Fatalf("line break in header %q", line)
		}
	}
	if !strings.Contains(head, "Message-ID: <coldtrace-event-42@coldtrace.invalid>") || !strings.Contains(head, "Date: Wed, 09 Dec 2026 10:00:00 +0000") {
		t.Fatalf("headers:\n%s", head)
	}
	if body != "line 1\r\nline 2\r\n" {
		t.Fatalf("body %q", body)
	}
	if strings.Count(msg, "\n") != strings.Count(msg, "\r\n") {
		t.Fatal("bare LF in message")
	}
}

func TestMinutes(t *testing.T) {
	for ms, want := range map[int64]string{0: "0 min", 60000: "1 min", 181000: "3 min", 186000: "3.1 min", 2520000: "42 min", 90000: "1.5 min"} {
		if got := minutes(ms); got != want {
			t.Errorf("minutes(%d) = %q, want %q", ms, got, want)
		}
	}
}

func TestMailboxWritesOneFilePerEvent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mail")
	mb, err := NewMailbox(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := Notification{EventID: 7, Type: TypeAlertOpened, Subject: "first", Body: "b", To: []Recipient{{Email: "a@b.test"}}}
	if err := mb.Send(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	n.Subject = "second"
	if err := mb.Send(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "7.eml" {
		t.Fatalf("entries %v", entries)
	}
	info, _ := entries[0].Info()
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	if d, _ := os.Stat(dir); d.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", d.Mode())
	}
	b, _ := os.ReadFile(filepath.Join(dir, "7.eml"))
	if !strings.Contains(string(b), "Subject: second") {
		t.Fatalf("redelivery did not replace the file:\n%s", b)
	}
	if _, err := NewMailbox(""); err == nil {
		t.Fatal("empty directory accepted")
	}
}

type fakeEscalator struct {
	calls int
	err   error
}

func (f *fakeEscalator) Escalate(context.Context, EscalationPolicy, time.Time, int) (int, error) {
	f.calls++
	return 2, f.err
}

type fakeQueuer struct {
	n, calls int
	kind     string
	attempts int
}

func (f *fakeQueuer) QueueOutbox(_ context.Context, kind string, _, maxAttempts int, _ time.Time) (int, error) {
	f.calls++
	f.kind, f.attempts = kind, maxAttempts
	return f.n, nil
}

type fakeRunner struct {
	res   jobs.Result
	err   error
	calls int
}

func (f *fakeRunner) RunOnce(context.Context, time.Time, int) (jobs.Result, error) {
	f.calls++
	return f.res, f.err
}

func TestWorkerEscalatesThenRelays(t *testing.T) {
	esc := &fakeEscalator{}
	q := &fakeQueuer{n: 3}
	run := &fakeRunner{res: jobs.Result{Claimed: 4, Succeeded: 2, Retried: 1, Dead: 1}}
	w := NewWorker(esc, q, run, WorkerOptions{Policy: DefaultEscalation(), Interval: time.Second, Batch: 10})
	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if q.kind != JobKindNotify || q.attempts != 8 || run.calls != 1 {
		t.Fatalf("queued %q with %d attempts, runner calls %d", q.kind, q.attempts, run.calls)
	}
	esc.err = errors.New("db down")
	if err := w.RunOnce(context.Background()); err == nil {
		t.Fatal("escalation error swallowed")
	}
	if run.calls != 2 {
		t.Fatal("an escalation error must not stop delivery")
	}
	esc.err, run.err = nil, errors.New("claim failed")
	if err := w.RunOnce(context.Background()); err == nil {
		t.Fatal("runner error swallowed")
	}
	if s := w.Stats(); s.Passes != 3 || s.Escalations != 6 || s.Queued != 9 || s.Delivered != 6 || s.Retried != 3 ||
		s.Dead != 3 || s.Errors != 2 {
		t.Fatalf("stats %+v", s)
	}
	off := NewWorker(esc, q, run, WorkerOptions{Interval: time.Second, Batch: 10, MaxAttempts: 2})
	calls := esc.calls
	_ = off.RunOnce(context.Background())
	if esc.calls != calls || q.attempts != 2 {
		t.Fatal("escalated without a policy, or max attempts ignored")
	}
}
