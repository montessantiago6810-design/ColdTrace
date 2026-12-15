package ai

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/montessantiago6810-design/coldtrace/internal/rules"
)

// Content is a summary draft as the model must return it.
type Content struct {
	Summary       string          `json:"summary"`
	Timeline      []TimelineEntry `json:"timeline"`
	OpenQuestions []string        `json:"openQuestions"`
	Limitations   []string        `json:"limitations"`
}

// TimelineEntry is one step of the incident, tied to one fact.
type TimelineEntry struct {
	FactID string `json:"factId"`
	Text   string `json:"text"`
}

// Issue is one reason a draft was rejected: a code and the JSON path of
// the offending part. Issues never quote the model's text.
type Issue struct {
	Code string `json:"code"`
	Path string `json:"path"`
}

// Issue codes.
const (
	IssueInvalidJSON     = "invalid_json"
	IssueMissingField    = "missing_field"
	IssueEmpty           = "empty"
	IssueTooLong         = "too_long"
	IssueTooMany         = "too_many"
	IssueUnknownFactID   = "unknown_fact_id"
	IssueUnknownID       = "unknown_identifier"
	IssueUnsupportedNum  = "unsupported_number"
	IssueUnsupportedTime = "unsupported_time"
	IssueTimeWithoutZone = "time_without_zone"
	IssueTimeWithoutDate = "time_without_date"
	IssueNonASCIIDigit   = "non_ascii_digit"
	IssueControlChar     = "control_character"
	IssueMarkup          = "markup_not_allowed"
	IssueLink            = "link_not_allowed"
)

// Draft limits.
const (
	MaxSummaryChars  = 2000
	MaxTimeline      = 40
	MaxTimelineChars = 500
	MaxListItems     = 10
	MaxListChars     = 300
	// MaxDecimals is the most decimals a number in a draft may have.
	MaxDecimals = 3
)

// Validation is the outcome of Validate.
type Validation struct {
	Content Content
	// FactRefs are the facts the draft cites (timeline entries and [ID]
	// references), in envelope order.
	FactRefs []string
	Issues   []Issue
}

// OK reports whether the draft passed.
func (v Validation) OK() bool { return len(v.Issues) == 0 }

type rawContent struct {
	Summary       *string          `json:"summary"`
	Timeline      *[]TimelineEntry `json:"timeline"`
	OpenQuestions *[]string        `json:"openQuestions"`
	Limitations   *[]string        `json:"limitations"`
}

// Validate parses a model answer and checks it against the envelope:
// exactly the draft shape; every cited fact ID exists; every number equals
// a value of an allowed fact rounded to the decimals written (at most
// MaxDecimals); every timestamp is a full UTC date and time equal to a
// fact's time; no identifiers with digits that the envelope does not
// contain; no links, markup, control characters or non-ASCII digits.
//
// A timeline entry may only use values of its own fact and of facts it
// references as [ID]; the summary, open questions and limitations may use
// any fact.
func Validate(raw []byte, env Envelope) Validation {
	var rc rawContent
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rc); err != nil {
		return Validation{Issues: []Issue{{Code: IssueInvalidJSON, Path: "$"}}}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Validation{Issues: []Issue{{Code: IssueInvalidJSON, Path: "$"}}}
	}
	var issues []Issue
	for path, missing := range map[string]bool{
		"summary": rc.Summary == nil, "timeline": rc.Timeline == nil,
		"openQuestions": rc.OpenQuestions == nil, "limitations": rc.Limitations == nil,
	} {
		if missing {
			issues = append(issues, Issue{IssueMissingField, path})
		}
	}
	if len(issues) > 0 {
		slices.SortFunc(issues, func(a, b Issue) int { return strings.Compare(a.Path, b.Path) })
		return Validation{Issues: issues}
	}
	c := Content{Summary: *rc.Summary, Timeline: *rc.Timeline, OpenQuestions: *rc.OpenQuestions, Limitations: *rc.Limitations}

	v := newChecker(env)
	refs := map[string]bool{}
	all := env.Facts

	switch n := utf8.RuneCountInString(c.Summary); {
	case strings.TrimSpace(c.Summary) == "":
		v.add(IssueEmpty, "summary")
	case n > MaxSummaryChars:
		v.add(IssueTooLong, "summary")
	default:
		v.text("summary", c.Summary, all, refs, true)
	}

	if len(c.Timeline) > MaxTimeline {
		v.add(IssueTooMany, "timeline")
	} else {
		for i, t := range c.Timeline {
			p := fmt.Sprintf("timeline[%d]", i)
			f, ok := env.Fact(t.FactID)
			if !ok {
				v.add(IssueUnknownFactID, p+".factId")
				continue
			}
			refs[f.ID] = true
			switch n := utf8.RuneCountInString(t.Text); {
			case strings.TrimSpace(t.Text) == "":
				v.add(IssueEmpty, p+".text")
			case n > MaxTimelineChars:
				v.add(IssueTooLong, p+".text")
			default:
				allowed := []Fact{f}
				for _, id := range bracketRefs(t.Text) {
					if g, ok := env.Fact(id); ok {
						allowed = append(allowed, g)
					}
				}
				v.text(p+".text", t.Text, allowed, refs, false)
			}
		}
	}

	for _, list := range []struct {
		name  string
		items []string
	}{{"openQuestions", c.OpenQuestions}, {"limitations", c.Limitations}} {
		if len(list.items) > MaxListItems {
			v.add(IssueTooMany, list.name)
			continue
		}
		for i, s := range list.items {
			p := fmt.Sprintf("%s[%d]", list.name, i)
			switch n := utf8.RuneCountInString(s); {
			case strings.TrimSpace(s) == "":
				v.add(IssueEmpty, p)
			case n > MaxListChars:
				v.add(IssueTooLong, p)
			default:
				v.text(p, s, all, refs, false)
			}
		}
	}

	out := Validation{Content: c, Issues: v.issues}
	for _, f := range env.Facts {
		if refs[f.ID] {
			out.FactRefs = append(out.FactRefs, f.ID)
		}
	}
	if !out.OK() {
		out.Content, out.FactRefs = Content{}, nil
	}
	return out
}

type checker struct {
	env    Envelope
	ids    map[string]bool
	issues []Issue
	seen   map[Issue]bool
}

func newChecker(env Envelope) *checker {
	ids := map[string]bool{strings.ToUpper(env.CaseReference): true, strings.ToUpper(rules.EngineVersion): true}
	for _, f := range env.Facts {
		ids[f.ID] = true
		for _, id := range identifierRe.FindAllString(timestampRe.ReplaceAllString(f.Text, " "), -1) {
			ids[strings.ToUpper(id)] = true
		}
	}
	return &checker{env: env, ids: ids, seen: map[Issue]bool{}}
}

func (v *checker) add(code, path string) {
	is := Issue{Code: code, Path: path}
	if !v.seen[is] {
		v.seen[is] = true
		v.issues = append(v.issues, is)
	}
}

var (
	bracketRe = regexp.MustCompile(`\[([A-Za-z0-9][A-Za-z0-9-]*)\]`)
	// A timestamp: date, optionally a time with optional seconds and a zone.
	timestampRe = regexp.MustCompile(`\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2})?(?:\s?(?:Z|UTC)\b|Z)?)?`)
	clockRe     = regexp.MustCompile(`\d{1,2}:\d{2}`)
	// Identifiers: a letter followed by letters, digits, dots and hyphens.
	identifierRe = regexp.MustCompile(`[A-Za-z][A-Za-z0-9]*(?:[.-][A-Za-z0-9]+)*`)
	linkRe       = regexp.MustCompile(`(?i)\b(?:https?://|www\.|ftp://|mailto:)`)
	// A digit, a separator people use inside numbers, a digit.
	groupedDigitsRe = regexp.MustCompile("[0-9][,'_\u00a0\u2009\u202f\u2019][0-9]")
	// Dashes that are read as a minus sign before a number.
	minusSigns = strings.NewReplacer("\u2212", "-", "\u2010", "-", "\u2011", "-", "\u2012", "-", "\u2013", "-", "\ufe63", "-", "\uff0d", "-")
)

// domainLike reports whether an identifier reads as a host name: dotted
// labels of at least two characters ending in letters ("evil.example").
// Abbreviations such as "e.g" have one-letter labels.
func domainLike(id string) bool {
	if !strings.Contains(id, ".") {
		return false
	}
	labels := strings.Split(id, ".")
	for _, l := range labels {
		if len(l) < 2 {
			return false
		}
	}
	for _, r := range labels[len(labels)-1] {
		if !unicode.IsLetter(r) {
			return false
		}
	}
	return true
}

func bracketRefs(s string) []string {
	var out []string
	for _, m := range bracketRe.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

// text checks one string. allowed are the facts whose values it may use.
func (v *checker) text(path, s string, allowed []Fact, refs map[string]bool, multiline bool) {
	for _, r := range s {
		switch {
		case r == '\n' && multiline:
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf):
			v.add(IssueControlChar, path)
		case unicode.IsNumber(r) && r > unicode.MaxASCII:
			// Other scripts' digits, superscripts, fractions (½) and
			// numeral letters (Ⅻ) are numbers the checks below can't read.
			v.add(IssueNonASCIIDigit, path)
		case r == '<' || r == '>':
			v.add(IssueMarkup, path)
		}
	}
	if linkRe.MatchString(s) {
		v.add(IssueLink, path)
	}
	if groupedDigitsRe.MatchString(s) {
		// "9,8" or "1'000": a decimal comma or a digit group separator
		// would be read as two separate numbers.
		v.add(IssueUnsupportedNum, path)
	}
	for _, id := range bracketRefs(s) {
		if _, ok := v.env.Fact(id); !ok {
			v.add(IssueUnknownFactID, path)
			continue
		}
		refs[id] = true
	}

	// Timestamps first, so their digits are not read as numbers.
	rest := timestampRe.ReplaceAllStringFunc(s, func(m string) string {
		if !v.timeAllowed(m, allowed) {
			if len(m) > len("2006-01-02") && !strings.HasSuffix(m, "Z") && !strings.HasSuffix(m, "UTC") {
				v.add(IssueTimeWithoutZone, path)
			} else {
				v.add(IssueUnsupportedTime, path)
			}
		}
		return blank(m)
	})
	if clockRe.MatchString(rest) {
		v.add(IssueTimeWithoutDate, path)
		rest = clockRe.ReplaceAllStringFunc(rest, blank)
	}
	// Identifiers next: known ones (fact and rule IDs, the case reference)
	// are dropped; unknown ones with digits are refused.
	rest = identifierRe.ReplaceAllStringFunc(rest, func(m string) string {
		known := v.ids[strings.ToUpper(m)]
		if !known && domainLike(m) {
			v.add(IssueLink, path)
			return blank(m)
		}
		if !strings.ContainsAny(m, "0123456789") {
			return m
		}
		if !known {
			v.add(IssueUnknownID, path)
		}
		return blank(m)
	})
	for _, n := range numbers(rest) {
		if !numberAllowed(n, allowed) {
			v.add(IssueUnsupportedNum, path)
		}
	}
}

func blank(s string) string { return strings.Repeat(" ", len(s)) }

func (v *checker) timeAllowed(m string, allowed []Fact) bool {
	date := m[:10]
	rest := strings.TrimSpace(strings.TrimLeft(m[10:], "T "))
	if rest == "" {
		// A bare date: some allowed time falls on it.
		for _, f := range allowed {
			for _, val := range f.Values {
				if val.Unit == UnitUTC && val.at.Format(time.DateOnly) == date {
					return true
				}
			}
		}
		return false
	}
	clock := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(rest, "UTC"), "Z"))
	if clock == rest {
		return false // no zone
	}
	layout := "2006-01-02 15:04"
	if len(clock) == len("15:04:05") {
		layout = "2006-01-02 15:04:05"
	}
	t, err := time.Parse(layout, date+" "+clock)
	if err != nil {
		return false
	}
	for _, f := range allowed {
		for _, val := range f.Values {
			if val.Unit == UnitUTC && val.at.Equal(t) {
				return true
			}
		}
	}
	return false
}

type parsedNumber struct {
	scaled   int64
	decimals int
}

// numbers finds decimal numbers. A minus sign (or a dash used as one)
// counts when it follows the start, a space or an opening bracket (so
// "2-8" is two numbers). ".5" is read as 0.5.
func numbers(s string) []parsedNumber {
	var out []parsedNumber
	b := []byte(minusSigns.Replace(s))
	isDigit := func(i int) bool { return i >= 0 && i < len(b) && b[i] >= '0' && b[i] <= '9' }
	for i := 0; i < len(b); {
		if !isDigit(i) {
			i++
			continue
		}
		start := i
		for isDigit(i) {
			i++
		}
		end := i
		if i+1 < len(b) && b[i] == '.' && isDigit(i+1) {
			i++
			for isDigit(i) {
				i++
			}
			end = i
		}
		lit := string(b[start:end])
		if start > 0 && b[start-1] == '.' && !isDigit(start-2) {
			start--
			lit = "0" + string(b[start:end])
		}
		neg := start > 0 && b[start-1] == '-' && (start == 1 || strings.ContainsRune(" \t\n([", rune(b[start-2])))
		decimals := 0
		if dot := strings.IndexByte(lit, '.'); dot >= 0 {
			decimals = len(lit) - dot - 1
			lit = lit[:dot] + lit[dot+1:]
		}
		n, err := strconv.ParseInt(lit, 10, 64)
		if err != nil || decimals > MaxDecimals {
			out = append(out, parsedNumber{decimals: MaxDecimals + 1})
			continue
		}
		if neg {
			n = -n
		}
		out = append(out, parsedNumber{scaled: n, decimals: decimals})
	}
	return out
}

func numberAllowed(n parsedNumber, allowed []Fact) bool {
	if n.decimals > MaxDecimals {
		return false
	}
	for _, f := range allowed {
		for _, val := range f.Values {
			if val.Unit == UnitUTC || val.den == 0 {
				continue
			}
			if roundRat(val.num, val.den, n.decimals) == n.scaled {
				return true
			}
		}
	}
	return false
}
