package ai

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func draftJSON(t *testing.T, c Content) []byte {
	t.Helper()
	if c.Timeline == nil {
		c.Timeline = []TimelineEntry{}
	}
	if c.OpenQuestions == nil {
		c.OpenQuestions = []string{}
	}
	if c.Limitations == nil {
		c.Limitations = []string{}
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func codes(v Validation) []string {
	var out []string
	for _, is := range v.Issues {
		out = append(out, is.Code+"@"+is.Path)
	}
	return out
}

func TestValidateAcceptsFaithfulDraft(t *testing.T) {
	env := BuildEnvelope(sampleSnapshot(), strings.Repeat("a", 64))
	v := Validate(draftJSON(t, Content{
		Summary: "Sensor S1 was above 8.0 °C for 34 min known [S1-E1], longer than the 30 min limit of R-EXC-DUR-30 [S1-R2]. " +
			"It may have lasted up to 59 min because of the 25 min gap before it [S1-G1]. Peak 9.14 °C, 9.1 °C rounded, about 9 °C. " +
			"MKT was 6.1 °C against 8 °C [S1-R4]; case CASE-000017.",
		Timeline: []TimelineEntry{
			{FactID: "S1-G1", Text: "No data from 2026-12-01T09:45:00Z to 2026-12-01T10:10Z for 25 min."},
			{FactID: "S1-E1", Text: "From 2026-12-01 10:10 UTC the temperature stayed above the 8.0 °C limit [PROFILE] for 34 min; 12 of 35 readings had the door open."},
			{FactID: "A1", Text: "Alert opened at 2026-12-01T10:41:00Z, escalation level 1."},
		},
		OpenQuestions: []string{"Was the door opened for loading on 2026-12-01?"},
		Limitations:   []string{"The 25 min gap is unknown time."},
	}), env)
	if !v.OK() {
		t.Fatalf("issues %v", codes(v))
	}
	if want := []string{"PROFILE", "S1-E1", "S1-G1", "S1-R2", "S1-R4", "A1"}; !slices.Equal(v.FactRefs, want) {
		t.Fatalf("refs %v, want %v", v.FactRefs, want)
	}
}

func TestValidateRejects(t *testing.T) {
	env := BuildEnvelope(sampleSnapshot(), strings.Repeat("a", 64))
	ok := Content{Summary: "Excursion [S1-E1]."}
	cases := []struct {
		name string
		edit func(*Content)
		want string
	}{
		{"number not in the envelope", func(c *Content) { c.Summary = "Above range for 36 min [S1-E1]." }, "unsupported_number@summary"},
		{"computed difference", func(c *Content) { c.Summary = "4 min over the limit [S1-R2]." }, "unsupported_number@summary"},
		{"too many decimals", func(c *Content) { c.Summary = "Peak 9.1400 °C." }, "unsupported_number@summary"},
		{"wrong rounding", func(c *Content) { c.Summary = "Peak 9.2 °C." }, "unsupported_number@summary"},
		{"sign flipped", func(c *Content) { c.Summary = "Minimum -2.0 °C." }, "unsupported_number@summary"},
		{"unknown fact in brackets", func(c *Content) { c.Summary = "See [S2-E1]." }, "unknown_fact_id@summary"},
		{"unknown timeline fact", func(c *Content) { c.Timeline = []TimelineEntry{{FactID: "S1-E9", Text: "x"}} }, "unknown_fact_id@timeline[0].factId"},
		{"number from another fact in a timeline entry", func(c *Content) {
			c.Timeline = []TimelineEntry{{FactID: "S1-G1", Text: "Peak 9.1 °C."}}
		}, "unsupported_number@timeline[0].text"},
		{"unknown identifier", func(c *Content) { c.Summary = "Rule R-EXC-DUR-15 fired." }, "unknown_identifier@summary"},
		{"time not in the envelope", func(c *Content) { c.Summary = "At 2026-12-01T10:11:00Z." }, "unsupported_time@summary"},
		{"date not in the envelope", func(c *Content) { c.Summary = "On 2026-12-02." }, "unsupported_time@summary"},
		{"time without zone", func(c *Content) { c.Summary = "At 2026-12-01T10:10:00." }, "time_without_zone@summary"},
		{"clock time without date", func(c *Content) { c.Summary = "At 10:10 the door opened." }, "time_without_date@summary"},
		{"full-width digits", func(c *Content) { c.Summary = "Peak ９.1 °C." }, "non_ascii_digit@summary"},
		{"link", func(c *Content) { c.Limitations = []string{"See https://example.test"} }, "link_not_allowed@limitations[0]"},
		{"markup", func(c *Content) { c.OpenQuestions = []string{"<b>Why</b>?"} }, "markup_not_allowed@openQuestions[0]"},
		{"zero-width space", func(c *Content) { c.Summary = "Excursion\u200b." }, "control_character@summary"},
		{"newline outside the summary", func(c *Content) { c.Limitations = []string{"a\nb"} }, "control_character@limitations[0]"},
		{"empty summary", func(c *Content) { c.Summary = "  " }, "empty@summary"},
		{"long summary", func(c *Content) { c.Summary = strings.Repeat("a", MaxSummaryChars+1) }, "too_long@summary"},
		{"too many questions", func(c *Content) { c.OpenQuestions = make([]string, MaxListItems+1) }, "too_many@openQuestions"},
	}
	for _, tc := range cases {
		c := ok
		tc.edit(&c)
		v := Validate(draftJSON(t, c), env)
		if v.OK() || !slices.Contains(codes(v), tc.want) {
			t.Errorf("%s: issues %v, want %s", tc.name, codes(v), tc.want)
		}
		if !v.OK() && (v.Content.Summary != "" || v.FactRefs != nil) {
			t.Errorf("%s: rejected draft keeps content", tc.name)
		}
	}
}

func TestValidateShape(t *testing.T) {
	env := BuildEnvelope(sampleSnapshot(), strings.Repeat("a", 64))
	for raw, want := range map[string]string{
		"not json": "invalid_json@$",
		`{"summary":"x","timeline":[],"openQuestions":[],"limitations":[]} {}`:                   "invalid_json@$",
		`{"summary":"x","timeline":[],"openQuestions":[],"limitations":[],"decision":"release"}`: "invalid_json@$",
		`{"summary":"x","timeline":[],"openQuestions":[]}`:                                       "missing_field@limitations",
		"```json\n{\"summary\":\"x\"}\n```":                                                      "invalid_json@$",
	} {
		if v := Validate([]byte(raw), env); !slices.Contains(codes(v), want) {
			t.Errorf("%q: issues %v, want %s", raw, codes(v), want)
		}
	}
}

func TestMockDraftsPassValidation(t *testing.T) {
	env := BuildEnvelope(sampleSnapshot(), strings.Repeat("a", 64))
	raw, _, err := env.Encode()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := Mock{}.Summarize(context.Background(), Request{Envelope: raw, Facts: env})
	if err != nil {
		t.Fatal(err)
	}
	v := Validate(resp.Content, env)
	if !v.OK() {
		t.Fatalf("mock draft rejected: %v\n%s", codes(v), resp.Content)
	}
	if !slices.Contains(v.FactRefs, "S1-E1") || !slices.Contains(v.FactRefs, "S1-G1") || slices.Contains(v.FactRefs, "S1-R4") {
		t.Fatalf("refs %v", v.FactRefs)
	}
	// An empty case (no sensors) still drafts something valid.
	empty := sampleSnapshot()
	empty.Assignments, empty.Alerts = nil, nil
	env = BuildEnvelope(empty, strings.Repeat("b", 64))
	resp, _ = Mock{}.Summarize(context.Background(), Request{Facts: env})
	if v := Validate(resp.Content, env); !v.OK() {
		t.Fatalf("empty case: %v", codes(v))
	}
}
