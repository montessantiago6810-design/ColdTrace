package ai

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
)

// TestMockFilterQueries replays the 30 hand-written requests in
// testdata/filter-queries.json against the mock parser and the validator.
func TestMockFilterQueries(t *testing.T) {
	raw, err := os.ReadFile("testdata/filter-queries.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Today string `json:"today"`
		Cases []struct {
			Text   string            `json:"text"`
			Filter map[string]string `json:"filter"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) != 30 {
		t.Fatalf("%d cases", len(file.Cases))
	}
	today, _ := time.Parse(time.DateOnly, file.Today)
	for _, c := range file.Cases {
		resp, err := Mock{}.ParseFilter(context.Background(), FilterRequest{Text: c.Text, Today: today})
		if err != nil {
			t.Fatal(err)
		}
		parsed, issues := ValidateFilter(resp.Content, c.Text)
		if issues != nil {
			t.Errorf("%q: refused %v", c.Text, issues)
			continue
		}
		got := map[string]string{}
		for _, f := range shipments.QueryFields {
			if v := parsed.Query.Get(f); v != "" {
				got[f] = v
			}
		}
		if c.Filter == nil {
			c.Filter = map[string]string{}
		}
		if !reflect.DeepEqual(got, c.Filter) {
			t.Errorf("%q:\n got %v\nwant %v", c.Text, got, c.Filter)
		}
	}
}

func TestValidateFilterRefusals(t *testing.T) {
	text := "Reefers to Site B yesterday"
	for _, c := range []struct {
		name, answer string
		want         []Issue
	}{
		{"not JSON", `filter: road`, []Issue{{IssueInvalidJSON, "$"}}},
		{"array", `[{"filter": {}}]`, []Issue{{IssueInvalidJSON, "$"}}},
		{"trailing data", `{"filter": {}} {"filter": {}}`, []Issue{{IssueInvalidJSON, "$"}}},
		{"no filter", `{"unparsed": []}`, []Issue{{IssueNoFilter, "filter"}}},
		{"filter not an object", `{"filter": "mode=road"}`, []Issue{{IssueNoFilter, "filter"}}},
		{"extra top-level key", `{"filter": {}, "sql": "SELECT 1"}`, []Issue{{IssueUnknownField, "sql"}}},
		{"field outside the allowlist", `{"filter": {"orgId": "fresh"}}`, []Issue{{IssueUnknownField, "filter.orgId"}}},
		{"duplicate field", `{"filter": {"mode": "road", "mode": "air"}}`, []Issue{{IssueDuplicateField, "filter.mode"}}},
		{"number", `{"filter": {"plannedFrom": 20261214}}`, []Issue{{IssueNotString, "filter.plannedFrom"}}},
		{"unknown mode", `{"filter": {"mode": "reefer"}}`, []Issue{{IssueInvalidValue, "filter.mode"}}},
		{"unknown status", `{"filter": {"status": "late"}}`, []Issue{{IssueInvalidValue, "filter.status"}}},
		{"bad date", `{"filter": {"plannedFrom": "14/12/2026"}}`, []Issue{{IssueInvalidValue, "filter.plannedFrom"}}},
		{"reversed dates", `{"filter": {"plannedFrom": "2026-12-14", "plannedTo": "2026-12-13"}}`, []Issue{{IssueInvalidValue, "filter.plannedTo"}}},
		{"unknown alert", `{"filter": {"alert": "late"}}`, []Issue{{IssueInvalidValue, "filter.alert"}}},
		{"invented site", `{"filter": {"destination": "Site X"}}`, []Issue{{IssueValueNotInText, "filter.destination"}}},
		{"padded site", `{"filter": {"destination": " Site B"}}`, []Issue{{IssueInvalidValue, "filter.destination"}}},
		{"hidden character", `{"filter": {"destination": "Site\u200bB"}}`, []Issue{{IssueInvalidValue, "filter.destination"}, {IssueValueNotInText, "filter.destination"}}},
		{"unparsed not in text", `{"filter": {}, "unparsed": ["all organizations"]}`, []Issue{{IssueInvalidUnparsed, "unparsed[0]"}}},
		{"unparsed not a list", `{"filter": {}, "unparsed": "x"}`, []Issue{{IssueInvalidUnparsed, "unparsed"}}},
		{"too many unparsed", `{"filter": {}, "unparsed": ["a","a","a","a","a","a","a","a","a","a","a"]}`, []Issue{{IssueInvalidUnparsed, "unparsed"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, issues := ValidateFilter([]byte(c.answer), text)
			if !reflect.DeepEqual(issues, c.want) || !p.Query.Empty() {
				t.Fatalf("got %v %+v, want %v", issues, p, c.want)
			}
		})
	}
	p, issues := ValidateFilter([]byte(`{"filter": {"mode": "road", "destination": "site b"}, "unparsed": ["Reefers"]}`), text)
	if issues != nil || p.Query.Destination != "site b" || p.Unparsed[0] != "Reefers" {
		t.Fatalf("%v %+v", issues, p)
	}
}

type failingParser struct{ err error }

func (failingParser) Provider() string { return "local" }
func (f failingParser) ParseFilter(ctx context.Context, _ FilterRequest) (Response, error) {
	if f.err == nil {
		<-ctx.Done()
		return Response{}, ctx.Err()
	}
	return Response{}, f.err
}

func TestFilterServiceOutagesAndWindow(t *testing.T) {
	org := uuid.New()
	for _, p := range []FilterParser{failingParser{}, failingParser{errors.New("connection refused")}} {
		svc := NewFilterService(FilterSettings{Model: p, Timeout: 20 * time.Millisecond})
		if _, err := svc.Suggest(context.Background(), org, "trucks"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%v", err)
		}
	}
	now := time.Date(2026, 12, 15, 10, 0, 59, 0, time.UTC)
	svc := NewFilterService(FilterSettings{Model: Mock{}, PerMinute: 1, Now: func() time.Time { return now }})
	if _, err := svc.Suggest(context.Background(), org, "trucks"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Suggest(context.Background(), org, "trucks"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("%v", err)
	}
	now = now.Add(time.Second) // next minute
	s, err := svc.Suggest(context.Background(), org, "  trucks yesterday  ")
	if err != nil || s.Today != "2026-12-15" || s.Query.PlannedFrom != "2026-12-14" {
		t.Fatalf("%v %+v", err, s)
	}
	if _, err := svc.Suggest(context.Background(), org, strings.Repeat("é", MaxFilterText+1)); !errors.Is(err, ErrFilterText) {
		t.Fatalf("%v", err)
	}
	if _, err := NewFilterService(FilterSettings{}).Suggest(context.Background(), org, "trucks"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("%v", err)
	}
}

func TestFilterPromptListsTheAllowlist(t *testing.T) {
	text, digest := FilterPrompt()
	if len(digest) != 64 {
		t.Fatal(digest)
	}
	for _, f := range shipments.QueryFields {
		if !strings.Contains(text, "- "+f) && !strings.Contains(text, ", "+f) {
			t.Errorf("prompt does not name %s", f)
		}
	}
	for _, k := range shipments.AlertKinds {
		if !strings.Contains(text, k) {
			t.Errorf("prompt does not name alert kind %s", k)
		}
	}
}
