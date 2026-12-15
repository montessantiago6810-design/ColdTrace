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
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// PromptVersion names the system prompt in prompts/. A changed prompt gets
// a new file and version; every draft stores both the version and the
// SHA-256 of the text that was sent.
const PromptVersion = "incident-summary.v1"

//go:embed prompts/incident-summary.v1.txt
var promptV1 string

// Prompt returns the system prompt text and its SHA-256 (hex).
func Prompt() (string, string) {
	sum := sha256.Sum256([]byte(promptV1))
	return promptV1, hex.EncodeToString(sum[:])
}

// Request is one summary request: the system prompt and the envelope JSON
// as the only user message. The model gets no tools.
type Request struct {
	System   string
	Envelope []byte
	// Facts is the decoded envelope, for summarizers that work locally.
	Facts Envelope
}

// Response is the model's raw answer and its accounting.
type Response struct {
	Content          []byte
	Model            string
	PromptTokens     int
	CompletionTokens int
}

// Summarizer drafts a summary. Errors mean no answer at all (outage,
// timeout, refused request); an answer that breaks the rules is returned
// as is and rejected by Validate.
type Summarizer interface {
	// Provider names the adapter: mock, hosted or local.
	Provider() string
	Summarize(ctx context.Context, req Request) (Response, error)
}

// ErrUnavailable wraps every failure to get an answer from the model.
var ErrUnavailable = errors.New("ai: model unavailable")

// Mock is a deterministic summarizer for local runs and tests: it restates
// the episodes, gaps and non-passing rule results of the envelope using
// their own fact texts, so its drafts always pass validation.
type Mock struct{}

// MockModel is the model name stored for mock drafts.
const MockModel = "coldtrace-mock-summarizer-1"

// Provider implements Summarizer.
func (Mock) Provider() string { return "mock" }

// Summarize implements Summarizer.
func (Mock) Summarize(ctx context.Context, req Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	c := Content{Timeline: []TimelineEntry{}, OpenQuestions: []string{}, Limitations: []string{}}
	var episodes, gaps, flagged []string
	for _, f := range req.Facts.Facts {
		switch {
		case f.Kind == KindEpisode:
			episodes = append(episodes, f.ID)
			c.Timeline = append(c.Timeline, TimelineEntry{FactID: f.ID, Text: f.Text})
		case f.Kind == KindGap:
			gaps = append(gaps, f.ID)
			c.Timeline = append(c.Timeline, TimelineEntry{FactID: f.ID, Text: f.Text})
		case f.Kind == KindRule && !strings.Contains(f.Text, ": within limit"):
			flagged = append(flagged, f.ID)
			c.Timeline = append(c.Timeline, TimelineEntry{FactID: f.ID, Text: f.Text})
		}
	}
	if len(c.Timeline) > MaxTimeline {
		c.Timeline = c.Timeline[:MaxTimeline]
	}
	var b strings.Builder
	b.WriteString("Draft from computed facts [CASE] [PROFILE].")
	switch len(episodes) {
	case 0:
		b.WriteString(" No excursion episode was found.")
	default:
		b.WriteString(" Excursion episodes: " + cite(episodes) + ".")
	}
	if len(gaps) > 0 {
		b.WriteString(" Data gaps (unknown time): " + cite(gaps) + ".")
		c.Limitations = append(c.Limitations, "Temperatures during the data gaps are unknown.")
	}
	if len(flagged) > 0 {
		b.WriteString(" Rules not within limit: " + cite(flagged) + ".")
	}
	c.Summary = b.String()
	c.OpenQuestions = append(c.OpenQuestions, "What happened to the load while the temperature was out of range?")
	c.Limitations = append(c.Limitations, "The draft restates computed facts only; it makes no product decision.")
	raw, err := json.Marshal(c)
	if err != nil {
		return Response{}, err
	}
	return Response{Content: raw, Model: MockModel, PromptTokens: len(req.Envelope) / 4, CompletionTokens: len(raw) / 4}, nil
}

func cite(ids []string) string {
	if len(ids) > 12 {
		ids = ids[:12]
	}
	return "[" + strings.Join(ids, "] [") + "]"
}

// HTTP calls an OpenAI-compatible /chat/completions endpoint: a hosted
// provider or a local model server. Timeouts come from the context.
type HTTP struct {
	// Kind is "hosted" or "local" (stored with each draft).
	Kind    string
	BaseURL string
	Model   string
	APIKey  string
	Client  *http.Client
}

// MaxResponseBytes bounds the provider's answer.
const MaxResponseBytes = 1 << 20

// Provider implements Summarizer.
func (h *HTTP) Provider() string { return h.Kind }

type chatRequest struct {
	Model          string        `json:"model"`
	Messages       []chatMessage `json:"messages"`
	Temperature    float64       `json:"temperature"`
	ResponseFormat struct {
		Type string `json:"type"`
	} `json:"response_format"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message      chatMessage `json:"message"`
		FinishReason string      `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

// Summarize implements Summarizer. Errors never include the answer text.
func (h *HTTP) Summarize(ctx context.Context, req Request) (Response, error) {
	return h.complete(ctx, req.System, string(req.Envelope))
}

// complete sends one system and one user message and returns the first
// choice. The model gets no tools.
func (h *HTTP) complete(ctx context.Context, system, user string) (Response, error) {
	body := chatRequest{Model: h.Model, Temperature: 0, Messages: []chatMessage{
		{Role: "system", Content: system}, {Role: "user", Content: user},
	}}
	body.ResponseFormat.Type = "json_object"
	payload, err := json.Marshal(body)
	if err != nil {
		return Response{}, err
	}
	endpoint, err := url.JoinPath(h.BaseURL, "chat/completions")
	if err != nil {
		return Response{}, fmt.Errorf("%w: bad base URL", ErrUnavailable)
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return Response{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	hreq.Header.Set("Content-Type", "application/json")
	if h.APIKey != "" {
		hreq.Header.Set("Authorization", "Bearer "+h.APIKey)
	}
	client := h.Client
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	// Never follow redirects: they would carry the API key elsewhere.
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(hreq)
	if err != nil {
		return Response{}, fmt.Errorf("%w: request failed", ErrUnavailable)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return Response{}, fmt.Errorf("%w: reading the answer failed", ErrUnavailable)
	}
	if resp.StatusCode != http.StatusOK {
		return Response{}, fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}
	if len(raw) > MaxResponseBytes {
		return Response{}, fmt.Errorf("%w: answer too large", ErrUnavailable)
	}
	var cr chatResponse
	if err := json.Unmarshal(raw, &cr); err != nil || len(cr.Choices) == 0 {
		return Response{}, fmt.Errorf("%w: not a chat completion", ErrUnavailable)
	}
	model := cr.Model
	if model == "" {
		model = h.Model
	}
	return Response{
		Content: []byte(cr.Choices[0].Message.Content), Model: model,
		PromptTokens: cr.Usage.PromptTokens, CompletionTokens: cr.Usage.CompletionTokens,
	}, nil
}
