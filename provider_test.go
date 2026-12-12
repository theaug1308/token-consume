package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProviderStreamAndPartialUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer mock-key" {
			t.Error("incorrect request")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":3,\"input_tokens_details\":{\"cached_tokens\":2}}}}\n\n")
	}))
	defer srv.Close()
	cfg := config{BaseURL: srv.URL, Model: "mock", UserAgent: "test", RequestTimeout: 3, OutputTokens: 32, Stream: true}
	result, err := callProvider(context.Background(), cfg, "mock-key", "hi")
	if err != nil || result.Text != "ok" || result.Usage == nil || result.Usage.CachedTokens != 2 {
		t.Fatalf("unexpected result %+v %v", result, err)
	}
}

func TestProviderRateLimitAndRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3")
		http.Error(w, `{"error":{"message":"limited","code":"rate_limit_exceeded"}}`, 429)
	}))
	defer srv.Close()
	cfg := config{BaseURL: srv.URL, RequestTimeout: 3}
	_, err := callProvider(context.Background(), cfg, "mock-key", "hi")
	p, ok := err.(*providerError)
	if !ok || p.Status != 429 || p.RetryAfter.Seconds() != 3 || p.Code != "rate_limit_exceeded" {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestProviderDoneWithoutCompletionPreservesPartialUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.in_progress\",\"response\":{\"status\":\"in_progress\",\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := config{BaseURL: srv.URL, RequestTimeout: 3, Stream: true}
	result, err := callProvider(context.Background(), cfg, "mock-key", "hi")
	if err == nil || result.Usage == nil || result.Usage.PromptTokens != 10 {
		t.Fatalf("expected partial usage and stream error, got %+v, %v", result, err)
	}
}
