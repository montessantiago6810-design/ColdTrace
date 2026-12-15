package cases_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/cases"
	"github.com/montessantiago6810-design/coldtrace/internal/cases/casestest"
)

type stepUpSpy struct {
	calls int
	err   error
}

func (s *stepUpSpy) fn(context.Context) error {
	s.calls++
	return s.err
}

func dispositionSetup(t *testing.T) (*cases.Service, *casestest.Store, uuid.UUID, cases.Detail, uuid.UUID) {
	t.Helper()
	st := casestest.NewStore()
	org, qa := uuid.New(), uuid.New()
	st.SetName(qa, "Quinn QA")
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	svc := cases.NewService(st, func() time.Time { return now }).WithDispositions(st)
	sh := st.AddShipment(org, "SHP-9", 5)
	d, err := svc.Create(context.Background(), org, qa, cases.NewCase{ShipmentID: sh, Title: "Door left open"})
	if err != nil {
		t.Fatal(err)
	}
	return svc, st, org, d, qa
}

func TestDisposeRecordsOneImmutableDecision(t *testing.T) {
	svc, st, org, d, qa := dispositionSetup(t)
	ctx := context.Background()
	in := cases.NewDisposition{Decision: cases.DecisionQuarantine, Rationale: "  Hold for stability data.\nSee CAPA.  ", SnapshotSHA256: d.SnapshotSHA256}

	if _, err := svc.Disposition(ctx, org, d.ID); !errors.Is(err, cases.ErrNoDisposition) {
		t.Fatalf("before: %v", err)
	}
	spy := &stepUpSpy{}
	got, err := svc.Dispose(ctx, org, qa, d.ID, in, spy.fn)
	if err != nil {
		t.Fatal(err)
	}
	if spy.calls != 1 || got.Decision != cases.DecisionQuarantine || got.Rationale != "Hold for stability data.\nSee CAPA." ||
		got.SnapshotSHA256 != d.SnapshotSHA256 || got.DecidedBy != qa || got.DecidedByName != "Quinn QA" || !got.Intact() {
		t.Fatalf("disposition %+v (step-up calls %d)", got, spy.calls)
	}
	if got.DecidedAt.Before(got.ReauthenticatedAt) || got.DecidedAt.Sub(got.ReauthenticatedAt) > cases.StepUpMaxAge {
		t.Fatalf("times %v / %v", got.ReauthenticatedAt, got.DecidedAt)
	}
	if !strings.HasPrefix(string(got.RecordBytes()), cases.DispositionRecordFormat+"\n") {
		t.Fatalf("record %q", got.RecordBytes())
	}

	again, err := svc.Dispose(ctx, org, qa, d.ID, cases.NewDisposition{Decision: cases.DecisionRelease, Rationale: "changed my mind", SnapshotSHA256: d.SnapshotSHA256}, spy.fn)
	if !errors.Is(err, cases.ErrDispositionExists) || spy.calls != 1 {
		t.Fatalf("second disposition: %+v, %v (step-up calls %d)", again, err, spy.calls)
	}
	read, err := svc.Disposition(ctx, org, d.ID)
	if err != nil || read.Decision != cases.DecisionQuarantine {
		t.Fatalf("read back %+v, %v", read, err)
	}
	if _, err := svc.Disposition(ctx, uuid.New(), d.ID); !errors.Is(err, cases.ErrNotFound) {
		t.Fatalf("other org: %v", err)
	}

	st.TamperDisposition(d.ID, func(x *cases.Disposition) { x.Decision = cases.DecisionRelease })
	if read, _ := svc.Disposition(ctx, org, d.ID); read.Intact() {
		t.Fatal("an edited record still looks intact")
	}
}

func TestDisposeRefusesBeforeStepUp(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		edit func(*cases.NewDisposition)
		want error
	}{
		"unknown decision": {func(in *cases.NewDisposition) { in.Decision = "destroy" }, nil},
		"empty rationale":  {func(in *cases.NewDisposition) { in.Rationale = "   " }, nil},
		"long rationale":   {func(in *cases.NewDisposition) { in.Rationale = strings.Repeat("x", cases.MaxRationale+1) }, nil},
		"control chars":    {func(in *cases.NewDisposition) { in.Rationale = "ok\x07" }, nil},
		"bad hash":         {func(in *cases.NewDisposition) { in.SnapshotSHA256 = "ABC" }, nil},
		"other snapshot":   {func(in *cases.NewDisposition) { in.SnapshotSHA256 = strings.Repeat("0", 64) }, cases.ErrSnapshotMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			svc, _, org, d, qa := dispositionSetup(t)
			in := cases.NewDisposition{Decision: cases.DecisionRelease, Rationale: "Within limits.", SnapshotSHA256: d.SnapshotSHA256}
			c.edit(&in)
			spy := &stepUpSpy{}
			_, err := svc.Dispose(ctx, org, qa, d.ID, in, spy.fn)
			var verr *cases.ValidationError
			switch {
			case c.want == nil && !errors.As(err, &verr):
				t.Fatalf("err = %v, want a validation error", err)
			case c.want != nil && !errors.Is(err, c.want):
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if spy.calls != 0 {
				t.Fatal("step-up ran for a refused request")
			}
		})
	}

	t.Run("tampered snapshot", func(t *testing.T) {
		svc, st, org, d, qa := dispositionSetup(t)
		st.Tamper(d.ID, func(b []byte) []byte { return append(b, ' ') })
		spy := &stepUpSpy{}
		_, err := svc.Dispose(ctx, org, qa, d.ID, cases.NewDisposition{Decision: cases.DecisionRelease, Rationale: "x", SnapshotSHA256: d.SnapshotSHA256}, spy.fn)
		if !errors.Is(err, cases.ErrSnapshotUnverified) || spy.calls != 0 {
			t.Fatalf("err = %v, calls %d", err, spy.calls)
		}
	})
	t.Run("unknown case", func(t *testing.T) {
		svc, _, org, d, qa := dispositionSetup(t)
		_, err := svc.Dispose(ctx, org, qa, uuid.New(), cases.NewDisposition{Decision: cases.DecisionRelease, Rationale: "x", SnapshotSHA256: d.SnapshotSHA256}, (&stepUpSpy{}).fn)
		if !errors.Is(err, cases.ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("step-up refused", func(t *testing.T) {
		svc, _, org, d, qa := dispositionSetup(t)
		spy := &stepUpSpy{err: errors.New("wrong password")}
		_, err := svc.Dispose(ctx, org, qa, d.ID, cases.NewDisposition{Decision: cases.DecisionReject, Rationale: "x", SnapshotSHA256: d.SnapshotSHA256}, spy.fn)
		if !errors.Is(err, cases.ErrStepUpFailed) {
			t.Fatalf("err = %v", err)
		}
		if _, err := svc.Disposition(ctx, org, d.ID); !errors.Is(err, cases.ErrNoDisposition) {
			t.Fatalf("a refused step-up stored a disposition: %v", err)
		}
	})
	t.Run("not configured", func(t *testing.T) {
		svc := cases.NewService(casestest.NewStore(), nil)
		if _, err := svc.Dispose(ctx, uuid.New(), uuid.New(), uuid.New(), cases.NewDisposition{}, (&stepUpSpy{}).fn); !errors.Is(err, cases.ErrDispositionsDisabled) {
			t.Fatalf("err = %v", err)
		}
	})
}
