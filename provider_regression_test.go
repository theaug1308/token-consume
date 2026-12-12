package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestProviderURLNormalizesEndpointSuffixes(t *testing.T) {
	for _, prefix := range []string{"", "/gateway"} {
		for _, suffix := range []string{"", "/", "/v1", "/v1/", "/v1/responses", "/v1/responses/", "/v1/models", "/v1/models/", "/v1/chat/completions", "/v1/chat/completions///"} {
			base := "http://127.0.0.1:12345" + prefix + suffix
			for _, resource := range []string{"responses", "models"} {
				want := "http://127.0.0.1:12345" + prefix + "/v1/" + resource
				if got := providerURL(base, resource); got != want {
					t.Errorf("providerURL(%q, %q) = %q; want %q", base, resource, got, want)
				}
			}
		}
	}
}

func TestProviderChatCompletionsBaseUsesResponsesAPI(t *testing.T) {
	for _, suffix := range []string{"/v1/chat/completions", "/v1/chat/completions/"} {
		t.Run(suffix, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer regression-fake-key" {
					t.Error("missing fixture authorization")
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/gateway/v1/responses":
					if r.Method != http.MethodPost {
						t.Errorf("response method = %s; want POST", r.Method)
					}
					var payload map[string]any
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Errorf("decode response request: %v", err)
					}
					if payload["model"] != "fixture-model" || payload["input"] == nil || payload["messages"] != nil || payload["max_output_tokens"] != float64(32) || payload["stream"] != false || payload["store"] != false {
						t.Errorf("expected Responses API payload, got %+v", payload)
					}
					fmt.Fprint(w, `{"id":"fixture-response","status":"completed","output_text":"READY","usage":{"input_tokens":2,"output_tokens":1}}`)
				case "/gateway/v1/models":
					if r.Method != http.MethodGet {
						t.Errorf("models method = %s; want GET", r.Method)
					}
					fmt.Fprint(w, `{"data":[{"id":"fixture-z"},{"id":"fixture-a"},{"id":"fixture-z"}]}`)
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			cfg := config{BaseURL: srv.URL + "/gateway" + suffix, Model: "fixture-model", UserAgent: "regression-test", RequestTimeout: 3, OutputTokens: 32}
			result, err := callProvider(context.Background(), cfg, "regression-fake-key", "Reply READY")
			if err != nil || result.ID != "fixture-response" || result.Text != "READY" || result.Usage == nil {
				t.Fatalf("Responses API result = %+v, error = %v", result, err)
			}
			models, err := fetchModels(context.Background(), cfg, "regression-fake-key")
			if err != nil || !reflect.DeepEqual(models, []string{"fixture-a", "fixture-z"}) {
				t.Fatalf("models = %v, error = %v", models, err)
			}
		})
	}
}

func TestProviderJSONRequiresTerminalResponseStatus(t *testing.T) {
	for _, raw := range []string{
		`{"id":"fixture","usage":{"input_tokens":10,"output_tokens":1}}`,
		`{"id":"fixture","status":"queued","usage":{"input_tokens":10,"output_tokens":1}}`,
		`{"id":"fixture","status":"in_progress","usage":{"input_tokens":10,"output_tokens":1}}`,
	} {
		t.Run(raw, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, raw)
			}))
			defer srv.Close()
			cfg := config{BaseURL: srv.URL, Model: "fixture-model", RequestTimeout: 3, Stream: false}
			result, err := callProvider(context.Background(), cfg, "regression-fake-key", "fixture prompt")
			if err == nil || result.Status == "completed" {
				t.Fatalf("nonterminal JSON response was accepted: %+v", result)
			}
		})
	}
}

func TestUsageRejectsInvalidTokenCounts(t *testing.T) {
	for _, usage := range []map[string]any{
		{"input_tokens": float64(1.5), "output_tokens": float64(1)},
		{"input_tokens": float64(1), "output_tokens": float64(1e30)},
		{"input_tokens": float64(10), "output_tokens": float64(1), "input_tokens_details": map[string]any{"cached_tokens": float64(1.5)}},
		{"input_tokens": float64(10), "output_tokens": float64(1), "output_tokens_details": map[string]any{"reasoning_tokens": float64(-1)}},
	} {
		if got := usageOf(usage); got != nil {
			t.Errorf("invalid usage was accepted: %+v", got)
		}
	}
	if got := usageOf(map[string]any{"input_tokens": float64(10), "output_tokens": float64(2),
		"input_tokens_details":  map[string]any{"cached_tokens": float64(4)},
		"output_tokens_details": map[string]any{"reasoning_tokens": float64(1)}}); got == nil || *got != (Usage{10, 2, 4, 1}) {
		t.Fatalf("valid usage was rejected: %+v", got)
	}
}

func TestProviderSSEConfigurationErrorsPreserveCodeAndUsage(t *testing.T) {
	for _, event := range []struct {
		name, data string
	}{
		{"error", `{"type":"error","code":"invalid_prompt","message":"fixture configuration failure"}`},
		{"response.failed", `{"type":"response.failed","response":{"id":"fixture-response","status":"failed","error":{"code":"invalid_prompt","message":"fixture configuration failure"},"usage":{"input_tokens":10,"output_tokens":1}}}`},
	} {
		t.Run(event.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer regression-fake-key" {
					t.Error("incorrect fixture request")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"type\":\"response.in_progress\",\"response\":{\"id\":\"fixture-response\",\"status\":\"in_progress\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n")
				fmt.Fprintf(w, "data: %s\n\n", event.data)
			}))
			defer srv.Close()
			cfg := config{BaseURL: srv.URL, Model: "fixture-model", RequestTimeout: 3, Stream: true}
			result, err := callProvider(context.Background(), cfg, "regression-fake-key", "fixture prompt")
			var failure *providerError
			if !errors.As(err, &failure) || failure.Status != 0 || failure.Code != "invalid_prompt" || failure.Message != "fixture configuration failure" {
				t.Fatalf("expected SSE provider error with explicit code and status 0; got %v", err)
			}
			if result.ID != "fixture-response" || result.Text != "partial" || result.Usage == nil || result.Usage.PromptTokens != 10 || result.Usage.CompletionTokens != 1 {
				t.Fatalf("partial result was lost: %+v", result)
			}
			if event.name == "response.failed" && result.Status != "failed" {
				t.Errorf("terminal status = %q; want failed", result.Status)
			}
		})
	}
}
