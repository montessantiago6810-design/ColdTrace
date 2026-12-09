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
)

type fakeRelayStore struct {
	events    []OutboxEvent
	published map[int64]bool
	alerts    map[uuid.UUID]Alert
	members   map[auth.Role][]Recipient
	asked     [][]auth.Role
}

func (f *fakeRelayStore) PublishPending(ctx context.Context, limit int, _ time.Time, handle func(context.Context, OutboxEvent) error) (int, error) {
	n := 0
	for _, e := range f.events {
		if f.published[e.ID] || n >= limit {
			continue
		}
		if handle(ctx, e) == nil {
			f.published[e.ID] = true
			n++
		}
	}
	return n, nil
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
		published: map[int64]bool{},
		alerts:    map[uuid.UUID]Alert{open.ID: open, acked.ID: acked},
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

	n, err := r.RunOnce(context.Background(), 100, opened)
	if n != 6 || err == nil {
		t.Fatalf("published %d, err %v; want 6 with errors for 6 and 8", n, err)
	}
	if st.published[6] || st.published[8] {
		t.Fatal("failed events must stay unpublished")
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

	// The next pass retries only the failed one; it goes through now.
	delete(nt.fail, 6)
	n, err = r.RunOnce(context.Background(), 100, opened)
	if n != 1 || err == nil || !st.published[6] || st.published[8] {
		t.Fatalf("retry: %d %v", n, err)
	}

	// Nobody holds the role: published without sending.
	st.members = nil
	st.events = append(st.events, OutboxEvent{ID: 9, OrgID: org, Type: TypeAlertOpened, Payload: payload(t, map[string]any{"alertId": open.ID})})
	sent := len(nt.sent)
	if n, _ := r.RunOnce(context.Background(), 100, opened); n != 1 || len(nt.sent) != sent {
		t.Fatalf("no recipients: published %d, sent %d", n, len(nt.sent)-sent)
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

func TestWorkerEscalatesThenRelays(t *testing.T) {
	st := &fakeRelayStore{published: map[int64]bool{}}
	esc := &fakeEscalator{}
	w := NewWorker(esc, NewRelay(st, &fakeNotifier{}, nil), DefaultEscalation(), time.Second, 10, nil, nil)
	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	esc.err = errors.New("db down")
	if err := w.RunOnce(context.Background()); err == nil {
		t.Fatal("escalation error swallowed")
	}
	if s := w.Stats(); s.Passes != 2 || s.Escalations != 4 || s.Errors != 1 {
		t.Fatalf("stats %+v", s)
	}
	off := NewWorker(esc, NewRelay(st, &fakeNotifier{}, nil), EscalationPolicy{}, time.Second, 10, nil, nil)
	calls := esc.calls
	_ = off.RunOnce(context.Background())
	if esc.calls != calls {
		t.Fatal("escalated without a policy")
	}
}
