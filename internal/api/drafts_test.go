package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/ai"
	"github.com/montessantiago6810-design/coldtrace/internal/ai/aitest"
	"github.com/montessantiago6810-design/coldtrace/internal/cases"
	"github.com/montessantiago6810-design/coldtrace/internal/rules"
)

// switchModel lets a test change the model between requests.
type switchModel struct{ cur ai.Summarizer }

func (m *switchModel) Provider() string { return m.cur.Provider() }
func (m *switchModel) Summarize(ctx context.Context, req ai.Request) (ai.Response, error) {
	return m.cur.Summarize(ctx, req)
}

type draftEnv struct {
	*env
	drafts *aitest.Store
	model  *switchModel
}

func newDraftEnv(t *testing.T, limit int, model ai.Summarizer) *draftEnv {
	t.Helper()
	ds := aitest.NewStore()
	m := &switchModel{cur: model}
	e := newEnvWith(t, false, func(o *Options) {
		var s ai.Summarizer
		if model != nil {
			s = m
		}
		o.Drafts = ai.NewDraftService(o.Cases, ds, ai.Settings{Model: s, DailyLimit: limit, Timeout: time.Second})
	})
	// Every case gets one evaluated sensor with a 34-minute excursion.
	e.cases.Decorate = func(s *cases.Snapshot) {
		start := s.Assignments[0].Readings[0].MeasuredAt
		ep := rules.Episode{Direction: rules.High, Start: start.Add(10 * time.Minute), End: start.Add(44 * time.Minute),
			DurationMs: 34 * 60_000, MaxPossibleMs: 34 * 60_000, Readings: 34, PeakCMilli: 9140}
		s.Assignments[0].Evaluation = &cases.SnapshotEvaluation{ID: 1, GapThresholdMin: 3, Result: rules.Evaluation{
			EngineVersion: rules.EngineVersion, WindowStart: start, WindowEnd: start.Add(time.Hour), Episodes: []rules.Episode{ep},
		}}
	}
	return &draftEnv{env: e, drafts: ds, model: m}
}

func (e *draftEnv) openCase(t *testing.T, c *client) CaseDetailJSON {
	t.Helper()
	ship := e.cases.AddShipment(e.orgID("nordic"), "SHP-1", 60)
	rr := e.do(t, c, http.MethodPost, "/api/v1/orgs/nordic/cases", map[string]any{"shipmentId": ship, "title": "Excursion"})
	want(t, rr, http.StatusCreated, "")
	return decode[CaseDetailJSON](t, rr)
}

func TestFactsAndDraftLifecycle(t *testing.T) {
	e := newDraftEnv(t, 0, ai.Mock{})
	quinn, sam, ari, dana, fran := e.login(t, "quinn@nordic.test"), e.login(t, "sam@nordic.test"), e.login(t, "ari@nordic.test"),
		e.login(t, "dana@nordic.test"), e.login(t, "fran@fresh.test")
	c := e.openCase(t, quinn)
	base := "/api/v1/orgs/nordic/cases/" + c.ID.String()

	rr := e.do(t, ari, http.MethodGet, base+"/facts", nil)
	want(t, rr, http.StatusOK, "")
	facts := decode[FactsJSON](t, rr)
	if len(facts.SHA256) != 64 || facts.Envelope.SnapshotSHA256 != c.SnapshotSHA256 || facts.Envelope.CaseReference != c.Reference {
		t.Fatalf("facts %+v", facts)
	}
	if f, ok := facts.Envelope.Fact("S1-E1"); !ok || !strings.Contains(f.Text, "34 min known") {
		t.Fatalf("no episode fact: %+v", facts.Envelope.Facts)
	}
	want(t, e.do(t, dana, http.MethodGet, base+"/facts", nil), http.StatusForbidden, "forbidden")

	// Requests: quality reviewers and site managers; never auditors.
	want(t, e.do(t, ari, http.MethodPost, base+"/ai-drafts", nil), http.StatusForbidden, "forbidden")
	want(t, e.do(t, &client{cookie: sam.cookie}, http.MethodPost, base+"/ai-drafts", nil), http.StatusForbidden, "csrf_failed")
	rr = e.do(t, sam, http.MethodPost, base+"/ai-drafts", nil)
	want(t, rr, http.StatusCreated, "")
	d := decode[DraftJSON](t, rr)
	if d.Status != ai.StatusDraft || !d.AIGenerated || d.Provider != "mock" || d.Model != ai.MockModel || d.PromptVersion != ai.PromptVersion ||
		d.Content == nil || !slices.Contains(d.FactRefs, "S1-E1") || len(d.Issues) != 0 || d.EnvelopeSHA256 != facts.SHA256 {
		t.Fatalf("draft %+v", d)
	}

	// A draft that invents a number is stored as rejected, without its text.
	e.model.cur = &aitest.Scripted{Content: []byte(`{"summary":"Out of range for 41 min [S1-E1].","timeline":[],"openQuestions":[],"limitations":[]}`)}
	rr = e.do(t, quinn, http.MethodPost, base+"/ai-drafts", nil)
	want(t, rr, http.StatusCreated, "")
	rejected := decode[DraftJSON](t, rr)
	if rejected.Status != ai.StatusRejected || rejected.Content != nil || len(rejected.FactRefs) != 0 ||
		!slices.Contains(rejected.Issues, ai.Issue{Code: ai.IssueUnsupportedNum, Path: "summary"}) || strings.Contains(rr.Body.String(), "41 min") {
		t.Fatalf("rejected %s", rr.Body)
	}

	// An outage stores nothing.
	e.model.cur = &aitest.Scripted{Err: errors.New("connection refused to 10.0.0.9")}
	rr = e.do(t, quinn, http.MethodPost, base+"/ai-drafts", nil)
	want(t, rr, http.StatusServiceUnavailable, "model_unavailable")
	if strings.Contains(rr.Body.String(), "10.0.0.9") || e.drafts.Count() != 2 {
		t.Fatalf("outage: %s, %d drafts", rr.Body, e.drafts.Count())
	}

	// Auditors read the drafts, newest first.
	rr = e.do(t, ari, http.MethodGet, base+"/ai-drafts", nil)
	want(t, rr, http.StatusOK, "")
	list := decode[struct {
		Drafts  []DraftJSON
		Enabled bool
	}](t, rr)
	if len(list.Drafts) != 2 || list.Drafts[0].ID != rejected.ID || !list.Enabled {
		t.Fatalf("list %+v", list)
	}

	// Only quality reviewers decide, once; rejected drafts are not reviewable.
	accept := base + "/ai-drafts/" + d.ID.String() + "/accept"
	want(t, e.do(t, sam, http.MethodPost, accept, nil), http.StatusForbidden, "forbidden")
	rr = e.do(t, quinn, http.MethodPost, accept, nil)
	want(t, rr, http.StatusOK, "")
	if got := decode[DraftJSON](t, rr); got.Status != ai.StatusAccepted || got.DecidedBy == nil || got.DecidedAt == nil {
		t.Fatalf("accepted %+v", got)
	}
	want(t, e.do(t, quinn, http.MethodPost, base+"/ai-drafts/"+d.ID.String()+"/dismiss", nil), http.StatusConflict, "draft_not_reviewable")
	want(t, e.do(t, quinn, http.MethodPost, base+"/ai-drafts/"+rejected.ID.String()+"/accept", nil), http.StatusConflict, "draft_not_reviewable")
	want(t, e.do(t, quinn, http.MethodPost, base+"/ai-drafts/"+uuid.NewString()+"/accept", nil), http.StatusNotFound, "not_found")
	want(t, e.do(t, quinn, http.MethodPost, base+"/ai-drafts/nope/accept", nil), http.StatusNotFound, "not_found")

	// Another organization sees nothing, under either path.
	for _, p := range []string{"/api/v1/orgs/fresh/cases/" + c.ID.String(), base} {
		rr = e.do(t, fran, http.MethodGet, p+"/facts", nil)
		if rr.Code != http.StatusNotFound {
			t.Errorf("fran facts %s: %d", p, rr.Code)
		}
		rr = e.do(t, fran, http.MethodPost, p+"/ai-drafts/"+d.ID.String()+"/dismiss", nil)
		if rr.Code != http.StatusNotFound {
			t.Errorf("fran dismiss %s: %d", p, rr.Code)
		}
	}
	want(t, e.do(t, quinn, http.MethodGet, "/api/v1/orgs/nordic/cases/"+uuid.NewString()+"/facts", nil), http.StatusNotFound, "not_found")
}

func TestDraftBudgetTamperingAndOff(t *testing.T) {
	e := newDraftEnv(t, 2, ai.Mock{})
	quinn := e.login(t, "quinn@nordic.test")
	c := e.openCase(t, quinn)
	base := "/api/v1/orgs/nordic/cases/" + c.ID.String()
	for range 2 {
		want(t, e.do(t, quinn, http.MethodPost, base+"/ai-drafts", nil), http.StatusCreated, "")
	}
	want(t, e.do(t, quinn, http.MethodPost, base+"/ai-drafts", nil), http.StatusTooManyRequests, "ai_budget_exhausted")

	other := e.openCase(t, quinn)
	e.cases.Tamper(other.ID, func(b []byte) []byte {
		return bytes.Replace(b, []byte(`"peakCMilli":9140`), []byte(`"peakCMilli":7000`), 1)
	})
	want(t, e.do(t, quinn, http.MethodGet, "/api/v1/orgs/nordic/cases/"+other.ID.String()+"/facts", nil), http.StatusConflict, "snapshot_not_verified")

	off := newDraftEnv(t, 0, nil)
	quinn = off.login(t, "quinn@nordic.test")
	c = off.openCase(t, quinn)
	base = "/api/v1/orgs/nordic/cases/" + c.ID.String()
	want(t, off.do(t, quinn, http.MethodPost, base+"/ai-drafts", nil), http.StatusServiceUnavailable, "ai_disabled")
	want(t, off.do(t, quinn, http.MethodGet, base+"/facts", nil), http.StatusOK, "")
	rr := off.do(t, quinn, http.MethodGet, base+"/ai-drafts", nil)
	if !strings.Contains(rr.Body.String(), `"enabled":false`) {
		t.Fatalf("list when off: %s", rr.Body)
	}
}
