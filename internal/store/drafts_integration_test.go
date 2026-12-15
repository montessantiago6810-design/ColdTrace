//go:build integration

package store_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/ai"
	"github.com/montessantiago6810-design/coldtrace/internal/ai/aitest"
	"github.com/montessantiago6810-design/coldtrace/internal/cases"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

func TestSummaryDraftsOnPostgres(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	q := db.New(f.pool)
	quinn, _ := q.GetUserByEmail(ctx, "quinn@nordic-pharma.example")
	alert := openExcursionAlert(t, f)
	clock := minute(31)
	cs := cases.NewService(store.NewCaseStore(f.pool), func() time.Time { return clock })
	c, err := cs.Create(ctx, f.nordic.ID, quinn.ID, cases.NewCase{ShipmentID: f.ship.Shipment.ID, AlertID: &alert.ID, Title: "Excursion"})
	if err != nil {
		t.Fatal(err)
	}
	ds := store.NewDraftStore(f.pool)
	model := &aitest.Scripted{}
	svc := ai.NewDraftService(cs, ds, ai.Settings{Model: ai.Mock{}, DailyLimit: 3, Now: func() time.Time { return clock }})

	// The envelope of a real snapshot: the evaluator's episode and the alert.
	env, err := svc.Facts(ctx, f.nordic.ID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := env.Fact("S1-E1"); !ok {
		t.Fatalf("no episode fact in %+v", env.Facts)
	}
	if _, ok := env.Fact("A1"); !ok {
		t.Fatal("no alert fact")
	}

	d, err := svc.Generate(ctx, f.nordic.ID, c.ID, quinn.ID)
	if err != nil || d.Status != ai.StatusDraft || d.Content == nil || !slices.Contains(d.FactRefs, "S1-E1") || d.CreatedByName == "" {
		t.Fatalf("draft %+v, %v", d, err)
	}
	rejectedSvc := ai.NewDraftService(cs, ds, ai.Settings{Model: model, Now: func() time.Time { return clock }})
	clock = clock.Add(time.Second)
	model.Content = []byte(`{"summary":"77 min [S1-E1]","timeline":[],"openQuestions":[],"limitations":[]}`)
	r, err := rejectedSvc.Generate(ctx, f.nordic.ID, c.ID, quinn.ID)
	if err != nil || r.Status != ai.StatusRejected || r.Content != nil || len(r.Issues) == 0 {
		t.Fatalf("rejected %+v, %v", r, err)
	}

	// Two reviewers at once: one decision wins.
	var wg sync.WaitGroup
	results := make([]error, 4)
	for i := range results {
		wg.Go(func() {
			dec := ai.DecisionAccept
			if i%2 == 1 {
				dec = ai.DecisionDismiss
			}
			_, results[i] = svc.Decide(ctx, f.nordic.ID, c.ID, d.ID, quinn.ID, dec)
		})
	}
	wg.Wait()
	wins := 0
	for _, err := range results {
		switch {
		case err == nil:
			wins++
		case !errors.Is(err, ai.ErrNotReviewable):
			t.Fatalf("decide: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d decisions won", wins)
	}
	got, err := ds.Get(ctx, f.nordic.ID, c.ID, d.ID)
	if err != nil || (got.Status != ai.StatusAccepted && got.Status != ai.StatusDismissed) || got.DecidedAt == nil || got.DecidedByName == "" {
		t.Fatalf("decided %+v, %v", got, err)
	}
	if _, err := svc.Decide(ctx, f.nordic.ID, c.ID, r.ID, quinn.ID, ai.DecisionAccept); !errors.Is(err, ai.ErrNotReviewable) {
		t.Fatalf("rejected draft decided: %v", err)
	}
	if _, err := svc.Decide(ctx, f.fresh.ID, c.ID, d.ID, quinn.ID, ai.DecisionAccept); !errors.Is(err, ai.ErrDraftNotFound) {
		t.Fatalf("other org: %v", err)
	}
	list, err := svc.List(ctx, f.nordic.ID, c.ID)
	if err != nil || len(list) != 2 || list[0].ID != r.ID {
		t.Fatalf("list %+v, %v", list, err)
	}
	if _, err := svc.List(ctx, f.fresh.ID, c.ID); !errors.Is(err, cases.ErrNotFound) {
		t.Fatalf("other org list: %v", err)
	}

	// The daily budget counts drafts of the UTC day.
	if _, err := svc.Generate(ctx, f.nordic.ID, c.ID, quinn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Generate(ctx, f.nordic.ID, c.ID, quinn.ID); !errors.Is(err, ai.ErrBudgetExhausted) {
		t.Fatalf("budget: %v", err)
	}

	// The database keeps drafts immutable and consistent.
	_, err = f.pool.Exec(ctx, `UPDATE ai_drafts SET model = 'other' WHERE id = $1`, r.ID)
	wantConstraint(t, err, "")
	_, err = f.pool.Exec(ctx, `UPDATE ai_drafts SET status = 'draft', decided_by = NULL, decided_at = NULL WHERE id = $1`, d.ID)
	wantConstraint(t, err, "")
	_, err = f.pool.Exec(ctx, `DELETE FROM ai_drafts WHERE id = $1`, r.ID)
	wantConstraint(t, err, "")
	insert := `INSERT INTO ai_drafts (id, org_id, case_id, kind, status, envelope_sha256, provider, model, prompt_version,
		prompt_sha256, content, issues, prompt_tokens, completion_tokens, latency_ms, created_by, created_at)
		VALUES ($1, $2, $3, 'summary', $4, repeat('a', 64), 'mock', 'm', 'v1', repeat('b', 64), $5, $6, 0, 0, 0, $7, now())`
	_, err = f.pool.Exec(ctx, insert, uuid.New(), f.nordic.ID, c.ID, "rejected", []byte(`{"summary":"x"}`), []byte(`[{"code":"x","path":"$"}]`), quinn.ID)
	wantConstraint(t, err, "ai_drafts_content")
	_, err = f.pool.Exec(ctx, insert, uuid.New(), f.nordic.ID, c.ID, "draft", nil, []byte(`[]`), quinn.ID)
	wantConstraint(t, err, "ai_drafts_content")
	_, err = f.pool.Exec(ctx, insert, uuid.New(), f.nordic.ID, c.ID, "accepted", []byte(`{}`), []byte(`[]`), quinn.ID)
	wantConstraint(t, err, "ai_drafts_decision")
	_, err = f.pool.Exec(ctx, insert, uuid.New(), f.fresh.ID, c.ID, "draft", []byte(`{}`), []byte(`[]`), quinn.ID)
	wantConstraint(t, err, "ai_drafts_case_fk")
}
