package alerts

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestLifecycle(t *testing.T) {
	cases := []struct {
		from Status
		a    Action
		to   Status
	}{
		{StatusOpen, ActionAcknowledge, StatusAcknowledged},
		{StatusOpen, ActionResolve, StatusResolved},
		{StatusAcknowledged, ActionResolve, StatusResolved},
		{StatusAcknowledged, ActionAcknowledge, ""},
		{StatusResolved, ActionAcknowledge, ""},
		{StatusResolved, ActionResolve, ""},
		{"bogus", ActionResolve, ""},
		{StatusOpen, "reopen", ""},
	}
	for _, c := range cases {
		got, err := Next(c.from, c.a)
		if c.to == "" {
			if !errors.Is(err, ErrInvalidTransition) {
				t.Errorf("%s %s: got %q, %v", c.from, c.a, got, err)
			}
			continue
		}
		if err != nil || got != c.to {
			t.Errorf("%s %s: got %q, %v, want %q", c.from, c.a, got, err, c.to)
		}
	}
	if got := AllowedActions(StatusOpen); !slices.Equal(got, []Action{ActionAcknowledge, ActionResolve}) {
		t.Errorf("open: %v", got)
	}
	if got := AllowedActions(StatusResolved); len(got) != 0 {
		t.Errorf("resolved: %v", got)
	}
}

func TestCursorRoundTrip(t *testing.T) {
	c := Cursor{OpenedAt: time.Date(2026, 12, 9, 9, 30, 0, 123456000, time.UTC), ID: uuid.New()}
	got, err := DecodeCursor(c.Encode())
	if err != nil || !got.OpenedAt.Equal(c.OpenedAt) || got.ID != c.ID {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, bad := range []string{"", "!!", base64.RawURLEncoding.EncodeToString([]byte("x_" + c.ID.String())),
		base64.RawURLEncoding.EncodeToString([]byte("01_" + c.ID.String())),
		base64.RawURLEncoding.EncodeToString([]byte("1_" + strings.ToUpper(c.ID.String())))} {
		if _, err := DecodeCursor(bad); !errors.Is(err, ErrInvalidCursor) {
			t.Errorf("DecodeCursor(%q) = %v", bad, err)
		}
	}
}

type recordingStore struct {
	Store
	got Change
}

func (r *recordingStore) Apply(_ context.Context, c Change) (Detail, error) {
	r.got = c
	return Detail{}, nil
}

func TestApplyValidatesNotes(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.FixedZone("CET", 3600))
	rs := &recordingStore{}
	s := NewService(rs, func() time.Time { return now })
	org, id, by := uuid.New(), uuid.New(), uuid.New()

	if _, err := s.Apply(context.Background(), org, id, by, ActionAcknowledge, Input{Version: 3, Note: " \r\n on it \t"}); err != nil {
		t.Fatal(err)
	}
	if rs.got.Note != "on it" || rs.got.ExpectedVersion != 3 || !rs.got.At.Equal(now) || rs.got.At.Location() != time.UTC || rs.got.By != by {
		t.Fatalf("%+v", rs.got)
	}
	if _, err := s.Apply(context.Background(), org, id, by, ActionAcknowledge, Input{Version: 1}); err != nil {
		t.Fatalf("empty acknowledgment note refused: %v", err)
	}
	if _, err := s.Apply(context.Background(), org, id, by, ActionResolve, Input{Version: 1, Note: "line one\nline two"}); err != nil || rs.got.Note != "line one\nline two" {
		t.Fatalf("multi-line resolution: %v %q", err, rs.got.Note)
	}

	bad := []struct {
		a     Action
		in    Input
		field string
	}{
		{ActionAcknowledge, Input{Version: 0}, "version"},
		{ActionResolve, Input{Version: 1}, "note"},
		{ActionResolve, Input{Version: 1, Note: " \n "}, "note"},
		{ActionResolve, Input{Version: 1, Note: strings.Repeat("é", MaxResolutionNote+1)}, "note"},
		{ActionAcknowledge, Input{Version: 1, Note: strings.Repeat("a", MaxAckNote+1)}, "note"},
		{ActionAcknowledge, Input{Version: 1, Note: "esc\x1b[31m"}, "note"},
		{ActionAcknowledge, Input{Version: 1, Note: "bad \xff utf8"}, "note"},
	}
	for _, b := range bad {
		_, err := s.Apply(context.Background(), org, id, by, b.a, b.in)
		var verr *ValidationError
		if !errors.As(err, &verr) || verr.Fields[b.field] == "" {
			t.Errorf("%s %+v: %v", b.a, b.in, err)
		}
	}
	if _, err := s.Apply(context.Background(), org, id, by, ActionResolve, Input{Version: 1, Note: strings.Repeat("é", MaxResolutionNote)}); err != nil {
		t.Errorf("note at the limit refused: %v", err)
	}
	if _, err := s.List(context.Background(), ListFilter{Status: "closed"}); err == nil {
		t.Error("unknown status filter accepted")
	}
}

func TestEscalationPolicy(t *testing.T) {
	p := DefaultEscalation()
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	opened := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		after time.Duration
		level int
	}{{0, 0}, {15*time.Minute - time.Nanosecond, 0}, {15 * time.Minute, 1}, {59 * time.Minute, 1}, {time.Hour, 2}, {48 * time.Hour, 2}} {
		if got := p.DueLevel(opened, opened.Add(c.after)); got != c.level {
			t.Errorf("after %s: level %d, want %d", c.after, got, c.level)
		}
	}
	if at := p.NextAt(opened, 0); at == nil || !at.Equal(opened.Add(15*time.Minute)) {
		t.Errorf("next from 0: %v", at)
	}
	if at := p.NextAt(opened, 2); at != nil {
		t.Errorf("next from the last level: %v", at)
	}
	if got := (EscalationPolicy{}).DueLevel(opened, opened.Add(1000*time.Hour)); got != 0 {
		t.Errorf("empty policy escalated to %d", got)
	}
	if !slices.Equal(p.Seconds(), []float64{900, 3600}) {
		t.Errorf("seconds %v", p.Seconds())
	}

	for _, bad := range [][]time.Duration{
		{time.Hour, 15 * time.Minute}, {15 * time.Minute, 15 * time.Minute}, {30 * time.Second},
		{90 * time.Second}, {8 * 24 * time.Hour}, {time.Minute, 2 * time.Minute, 3 * time.Minute},
	} {
		if err := (EscalationPolicy{After: bad}).Validate(); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if err := (EscalationPolicy{}).Validate(); err != nil {
		t.Errorf("no escalation refused: %v", err)
	}
}

func TestRolesForAddsPeopleUpwards(t *testing.T) {
	for l := 1; l <= MaxLevel; l++ {
		prev, cur := RolesFor(l-1), RolesFor(l)
		for _, r := range prev {
			if !slices.Contains(cur, r) {
				t.Errorf("level %d drops %s", l, r)
			}
		}
		if len(cur) <= len(prev) {
			t.Errorf("level %d adds nobody", l)
		}
	}
	if !slices.Equal(RolesFor(99), RolesFor(MaxLevel)) || !slices.Equal(RolesFor(-1), RolesFor(0)) {
		t.Error("levels not clamped")
	}
	r := RolesFor(0)
	r[0] = "changed"
	if RolesFor(0)[0] == "changed" {
		t.Error("RolesFor exposes the table")
	}
}
