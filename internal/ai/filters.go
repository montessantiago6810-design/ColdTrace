package ai

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
)

// FilterPromptVersion names the shipment filter prompt in prompts/.
const FilterPromptVersion = "shipment-filter.v1"

//go:embed prompts/shipment-filter.v1.txt
var filterPromptV1 string

// FilterPrompt returns the filter system prompt and its SHA-256 (hex).
func FilterPrompt() (string, string) {
	sum := sha256.Sum256([]byte(filterPromptV1))
	return filterPromptV1, hex.EncodeToString(sum[:])
}

// FilterRequest is one natural-language filter request. Input is the only
// user message: {"today": "YYYY-MM-DD", "text": "..."}.
type FilterRequest struct {
	System string
	Input  []byte
	// Text and Today are the decoded input, for parsers that work locally.
	Text  string
	Today time.Time
}

// FilterParser turns a request into filter JSON. Like Summarizer, errors
// mean no answer; a rule-breaking answer is returned and refused by
// ValidateFilter.
type FilterParser interface {
	Provider() string
	ParseFilter(ctx context.Context, req FilterRequest) (Response, error)
}

// Limits of filter requests and answers.
const (
	MaxFilterText     = 300 // characters of the dispatcher's text
	MaxUnparsed       = 10
	MaxUnparsedLength = 120
)

// Filter issue codes (besides IssueInvalidJSON).
const (
	IssueUnknownField    = "unknown_field"
	IssueDuplicateField  = "duplicate_field"
	IssueNotString       = "not_a_string"
	IssueInvalidValue    = "invalid_value"
	IssueValueNotInText  = "value_not_in_text"
	IssueInvalidUnparsed = "invalid_unparsed"
	IssueNoFilter        = "no_filter"
)

// ParsedFilter is a checked answer: a valid query and the phrases the
// model could not map (each found in the text).
type ParsedFilter struct {
	Query    shipments.Query
	Unparsed []string
}

// ValidateFilter checks a model answer against the allowlist: one JSON
// object with "filter" (only allowlisted fields, each once, each a string
// with a valid value) and optional "unparsed". Site names and unparsed
// phrases must appear in the text (case-insensitive), so the model cannot
// add a site the dispatcher did not name. Issues are sorted by path; any
// issue refuses the whole answer.
func ValidateFilter(raw []byte, text string) (ParsedFilter, []Issue) {
	var out ParsedFilter
	var issues []Issue
	add := func(code, path string) { issues = append(issues, Issue{Code: code, Path: path}) }

	top, dup, ok := decodeObject(raw)
	if !ok {
		return out, []Issue{{Code: IssueInvalidJSON, Path: "$"}}
	}
	for _, k := range dup {
		add(IssueDuplicateField, k)
	}
	for k := range top {
		if k != "filter" && k != "unparsed" {
			add(IssueUnknownField, k)
		}
	}
	values := map[string]string{}
	if f, present := top["filter"]; !present {
		add(IssueNoFilter, "filter")
	} else if fields, fdup, ok := decodeObject(f); !ok {
		add(IssueNoFilter, "filter")
	} else {
		for _, k := range fdup {
			add(IssueDuplicateField, "filter."+k)
		}
		for k, v := range fields {
			if !slices.Contains(shipments.QueryFields, k) {
				add(IssueUnknownField, "filter."+k)
				continue
			}
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				add(IssueNotString, "filter."+k)
				continue
			}
			values[k] = s
		}
	}
	q := shipments.Query{
		Status: shipments.Status(values["status"]), Mode: shipments.Mode(values["mode"]),
		Origin: values["origin"], Destination: values["destination"],
		PlannedFrom: values["plannedFrom"], PlannedTo: values["plannedTo"], Alert: values["alert"],
	}
	// Values are compared as sent: padded site names are refused, not trimmed.
	if q.Normalize() != q {
		for _, k := range []string{"origin", "destination"} {
			if strings.TrimSpace(values[k]) != values[k] {
				add(IssueInvalidValue, "filter."+k)
			}
		}
	}
	for field := range q.Validate() {
		add(IssueInvalidValue, "filter."+field)
	}
	for _, k := range []string{"origin", "destination"} {
		if v := values[k]; v != "" && !containsFold(text, v) {
			add(IssueValueNotInText, "filter."+k)
		}
	}
	if u, present := top["unparsed"]; present {
		var list []string
		switch {
		case json.Unmarshal(u, &list) != nil || len(list) > MaxUnparsed:
			add(IssueInvalidUnparsed, "unparsed")
		default:
			for i, p := range list {
				if p == "" || utf8.RuneCountInString(p) > MaxUnparsedLength || hasControl(p) || !containsFold(text, p) {
					add(IssueInvalidUnparsed, "unparsed["+strconv.Itoa(i)+"]")
				}
			}
			out.Unparsed = list
		}
	}
	if len(issues) > 0 {
		slices.SortFunc(issues, func(a, b Issue) int {
			if c := strings.Compare(a.Path, b.Path); c != 0 {
				return c
			}
			return strings.Compare(a.Code, b.Code)
		})
		return ParsedFilter{}, issues
	}
	if out.Unparsed == nil {
		out.Unparsed = []string{}
	}
	out.Query = q
	return out, nil
}

// decodeObject decodes one JSON object into raw members and reports keys
// that appear more than once (encoding/json would silently keep the last).
func decodeObject(raw []byte) (map[string]json.RawMessage, []string, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, nil, false
	}
	out := map[string]json.RawMessage{}
	var dup []string
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, nil, false
		}
		k, ok := t.(string)
		if !ok {
			return nil, nil, false
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, nil, false
		}
		if _, seen := out[k]; seen {
			dup = append(dup, k)
		}
		out[k] = v
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, nil, false
	}
	if _, err := dec.Token(); err == nil {
		return nil, nil, false // trailing data
	}
	return out, dup, true
}

func containsFold(text, part string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(part))
}

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

// Chip is one filter as the dashboard shows it: label and value are
// written by the server from the checked query, never by the model.
type Chip struct {
	Field string `json:"field"`
	Label string `json:"label"`
	Value string `json:"value"`
}

var chipLabels = map[string]string{
	"status": "Status", "mode": "Mode", "origin": "From site", "destination": "To site",
	"plannedFrom": "Planned start from", "plannedTo": "Planned start until", "alert": "Has alert",
}

// Chips lists the set fields of a query in allowlist order.
func Chips(q shipments.Query) []Chip {
	out := []Chip{}
	for _, f := range shipments.QueryFields {
		if v := q.Get(f); v != "" {
			out = append(out, Chip{Field: f, Label: chipLabels[f], Value: v})
		}
	}
	return out
}

// ParseFilter implements FilterParser with fixed keyword rules: statuses,
// modes, "to <site>"/"from <site>", today/yesterday/last N days/this
// week/last week/ISO dates, and gaps/excursions/MKT/alerts. Site names are
// copied from the text with their original case.
func (Mock) ParseFilter(ctx context.Context, req FilterRequest) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	filter := map[string]string{}
	lower := strings.ToLower(req.Text)
	words := wordRe.FindAllString(lower, -1)
	has := func(ws ...string) bool {
		for _, w := range ws {
			if slices.Contains(words, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("planned", "upcoming"):
		filter["status"] = "planned"
	case has("moving") || strings.Contains(lower, "in transit"):
		filter["status"] = "in_transit"
	case has("delivered"):
		filter["status"] = "delivered"
	case has("closed"):
		filter["status"] = "closed"
	case has("canceled", "cancelled"): //nolint:misspell // British spelling typed by users
		filter["status"] = "canceled"
	}
	switch {
	case has("reefer", "reefers", "truck", "trucks", "road"):
		filter["mode"] = "road"
	case has("air", "flight", "flights", "plane"):
		filter["mode"] = "air"
	case has("sea", "ocean", "vessel", "vessels"):
		filter["mode"] = "sea"
	case has("rail", "train", "trains"):
		filter["mode"] = "rail"
	}
	if s := siteAfter(req.Text, "to"); s != "" {
		filter["destination"] = s
	}
	if s := siteAfter(req.Text, "from"); s != "" {
		filter["origin"] = s
	}
	day := func(t time.Time) string { return t.Format(time.DateOnly) }
	today := req.Today.UTC()
	switch {
	case has("today"):
		filter["plannedFrom"], filter["plannedTo"] = day(today), day(today)
	case has("yesterday"):
		y := today.AddDate(0, 0, -1)
		filter["plannedFrom"], filter["plannedTo"] = day(y), day(y)
	case strings.Contains(lower, "this week"):
		filter["plannedFrom"], filter["plannedTo"] = day(monday(today)), day(today)
	case strings.Contains(lower, "last week"):
		m := monday(today).AddDate(0, 0, -7)
		filter["plannedFrom"], filter["plannedTo"] = day(m), day(m.AddDate(0, 0, 6))
	default:
		if m := lastDaysRe.FindStringSubmatch(lower); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n >= 1 && n <= shipments.MaxPlannedRange {
				filter["plannedFrom"], filter["plannedTo"] = day(today.AddDate(0, 0, 1-n)), day(today)
			}
		} else if d := isoDateRe.FindString(lower); d != "" {
			filter["plannedFrom"], filter["plannedTo"] = d, d
		}
	}
	switch {
	case has("gap", "gaps"):
		filter["alert"] = "data_gap"
	case has("excursion", "excursions"):
		filter["alert"] = "excursion_duration"
	case has("mkt") || strings.Contains(lower, "mean kinetic"):
		filter["alert"] = "mean_kinetic_temperature"
	case has("alert", "alerts", "breach", "breaches", "breached"):
		filter["alert"] = shipments.AlertAny
	}
	raw, err := json.Marshal(map[string]any{"filter": filter, "unparsed": []string{}})
	if err != nil {
		return Response{}, err
	}
	return Response{Content: raw, Model: MockModel, PromptTokens: len(req.Input) / 4, CompletionTokens: len(raw) / 4}, nil
}

var (
	wordRe     = regexp.MustCompile(`[a-z0-9]+`)
	lastDaysRe = regexp.MustCompile(`\b(?:last|past) (\d{1,3}) days?\b`)
	isoDateRe  = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
	// siteStop ends a site name in the mock parser.
	siteStop = map[string]bool{
		"to": true, "from": true, "with": true, "without": true, "yesterday": true, "today": true, "last": true,
		"past": true, "this": true, "in": true, "on": true, "that": true, "which": true, "planned": true,
		"and": true, "between": true, "since": true, "having": true,
	}
)

// siteAfter returns the words after "<word> " up to a stop word or
// punctuation (at most 5 words), in their original case.
func siteAfter(text, word string) string {
	fields := strings.FieldsFunc(text, func(r rune) bool { return r == ' ' || r == '\t' })
	for i, f := range fields {
		if !strings.EqualFold(f, word) {
			continue
		}
		var parts []string
		for _, w := range fields[i+1:] {
			if siteStop[strings.ToLower(strings.Trim(w, ",.;:!?"))] || len(parts) == 5 {
				break
			}
			trimmed := strings.TrimRight(w, ",.;:!?")
			parts = append(parts, trimmed)
			if trimmed != w {
				break
			}
		}
		if s := strings.Join(parts, " "); s != "" {
			return s
		}
	}
	return ""
}

func monday(t time.Time) time.Time {
	back := (int(t.Weekday()) + 6) % 7
	return t.AddDate(0, 0, -back)
}

// ParseFilter implements FilterParser.
func (h *HTTP) ParseFilter(ctx context.Context, req FilterRequest) (Response, error) {
	return h.complete(ctx, req.System, string(req.Input))
}

// Errors of FilterService.
var (
	ErrFilterText  = errors.New("ai: filter text is empty, too long or has control characters")
	ErrRateLimited = errors.New("ai: too many filter requests")
)

// RejectedFilterError carries the issues of a refused answer.
type RejectedFilterError struct{ Issues []Issue }

func (e *RejectedFilterError) Error() string {
	return fmt.Sprintf("ai: filter answer refused (%d issues)", len(e.Issues))
}

// FilterSettings configure FilterService.
type FilterSettings struct {
	Model     FilterParser // nil: turned off
	Timeout   time.Duration
	PerMinute int // requests per organization per minute (default 20)
	Now       func() time.Time
	Logger    *slog.Logger
}

// Suggestion is a checked filter suggestion. Nothing is stored and no
// query runs: the dashboard shows the chips and the dispatcher decides.
type Suggestion struct {
	Query         shipments.Query
	Chips         []Chip
	Unparsed      []string
	Provider      string
	Model         string
	PromptVersion string
	PromptSHA256  string
	Today         string
	LatencyMs     int64
}

// FilterService turns dispatcher text into a checked shipment query.
type FilterService struct {
	s       FilterSettings
	mu      sync.Mutex
	window  time.Time
	counter map[uuid.UUID]int
}

// NewFilterService returns a service.
func NewFilterService(s FilterSettings) *FilterService {
	if s.Timeout <= 0 {
		s.Timeout = 15 * time.Second
	}
	if s.PerMinute <= 0 {
		s.PerMinute = 20
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Logger == nil {
		s.Logger = slog.New(slog.DiscardHandler)
	}
	return &FilterService{s: s, counter: map[uuid.UUID]int{}}
}

// Enabled reports whether a model is configured.
func (f *FilterService) Enabled() bool { return f.s.Model != nil }

// CheckFilterText trims the text and checks its length and characters.
func CheckFilterText(text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" || !utf8.ValidString(text) || utf8.RuneCountInString(text) > MaxFilterText || hasControl(text) {
		return "", ErrFilterText
	}
	return text, nil
}

// Suggest asks the model and checks its answer. Errors: ErrFilterText,
// ErrDisabled, ErrRateLimited, ErrUnavailable, *RejectedFilterError. The
// text is never logged.
func (f *FilterService) Suggest(ctx context.Context, orgID uuid.UUID, text string) (Suggestion, error) {
	text, err := CheckFilterText(text)
	if err != nil {
		return Suggestion{}, err
	}
	if f.s.Model == nil {
		return Suggestion{}, ErrDisabled
	}
	now := f.s.Now().UTC()
	if !f.allow(orgID, now) {
		return Suggestion{}, ErrRateLimited
	}
	today := now.Truncate(24 * time.Hour)
	input, err := json.Marshal(struct {
		Today string `json:"today"`
		Text  string `json:"text"`
	}{today.Format(time.DateOnly), text})
	if err != nil {
		return Suggestion{}, err
	}
	system, digest := FilterPrompt()
	cctx, cancel := context.WithTimeout(ctx, f.s.Timeout)
	defer cancel()
	started := f.s.Now()
	resp, err := f.s.Model.ParseFilter(cctx, FilterRequest{System: system, Input: input, Text: text, Today: today})
	latency := f.s.Now().Sub(started).Milliseconds()
	logAttrs := []any{slog.String("org_id", orgID.String()), slog.String("provider", f.s.Model.Provider()),
		slog.Int64("latency_ms", latency)}
	if err != nil {
		if !errors.Is(err, ErrUnavailable) {
			err = fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		f.s.Logger.WarnContext(ctx, "filter model unavailable", logAttrs...)
		return Suggestion{}, err
	}
	parsed, issues := ValidateFilter(resp.Content, text)
	if issues != nil {
		codes := make([]string, len(issues))
		for i, is := range issues {
			codes[i] = is.Code + "@" + is.Path
		}
		f.s.Logger.InfoContext(ctx, "filter answer refused", append(logAttrs, slog.String("model", resp.Model),
			slog.String("issues", strings.Join(codes, ",")))...)
		return Suggestion{}, &RejectedFilterError{Issues: issues}
	}
	f.s.Logger.InfoContext(ctx, "filter suggested", append(logAttrs, slog.String("model", resp.Model),
		slog.Int("fields", len(Chips(parsed.Query))))...)
	return Suggestion{
		Query: parsed.Query, Chips: Chips(parsed.Query), Unparsed: parsed.Unparsed,
		Provider: f.s.Model.Provider(), Model: resp.Model, PromptVersion: FilterPromptVersion, PromptSHA256: digest,
		Today: today.Format(time.DateOnly), LatencyMs: latency,
	}, nil
}

// allow counts the request in a fixed one-minute window per organization.
func (f *FilterService) allow(orgID uuid.UUID, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if w := now.Truncate(time.Minute); !w.Equal(f.window) {
		f.window, f.counter = w, map[uuid.UUID]int{}
	}
	if f.counter[orgID] >= f.s.PerMinute {
		return false
	}
	f.counter[orgID]++
	return true
}
