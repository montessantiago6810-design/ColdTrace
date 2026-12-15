package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPSummarizerSpeaksChatCompletions(t *testing.T) {
	var got chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("path %s auth %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"model":"m-2024","choices":[{"message":{"role":"assistant","content":"{\"summary\":\"x\"}"}}],` +
			`"usage":{"prompt_tokens":120,"completion_tokens":30}}`))
	}))
	defer srv.Close()

	h := &HTTP{Kind: "hosted", BaseURL: srv.URL + "/v1", Model: "m", APIKey: "sk-test"}
	resp, err := h.Summarize(context.Background(), Request{System: "sys", Envelope: []byte(`{"facts":[]}`)})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Content) != `{"summary":"x"}` || resp.Model != "m-2024" || resp.PromptTokens != 120 || resp.CompletionTokens != 30 {
		t.Fatalf("%+v", resp)
	}
	if got.Model != "m" || got.Temperature != 0 || got.ResponseFormat.Type != "json_object" || len(got.Messages) != 2 ||
		got.Messages[0].Role != "system" || got.Messages[1].Content != `{"facts":[]}` {
		t.Fatalf("request %+v", got)
	}
}

func TestHTTPSummarizerFailures(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"status": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "secret upstream detail", http.StatusBadGateway)
		},
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.example/steal", http.StatusTemporaryRedirect)
		},
		"not json":   func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"no choices": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"choices":[]}`)) },
		"too large": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat(" ", MaxResponseBytes+10)))
		},
		"slow": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		},
	}
	for name, handler := range cases {
		srv := httptest.NewServer(handler)
		h := &HTTP{Kind: "local", BaseURL: srv.URL, Model: "m"}
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		_, err := h.Summarize(ctx, Request{})
		cancel()
		srv.Close()
		if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "secret upstream") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
