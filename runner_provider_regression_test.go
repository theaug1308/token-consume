package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestProviderFailureUnknownUsageClassification(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure *providerError
		want    bool
	}{
		{name: "transport", failure: nil, want: true},
		{name: "http-502", failure: &providerError{Status: 502}, want: true},
		{name: "http-429", failure: &providerError{Status: 429}, want: true},
		{name: "http-400-upstream-error", failure: &providerError{Status: 400, Code: "upstream_error"}, want: true},
		{name: "sse-invalid-prompt", failure: &providerError{Code: "invalid_prompt"}, want: false},
		{name: "http-401", failure: &providerError{Status: 401}, want: false},
		{name: "model-not-found", failure: &providerError{Status: 404, Code: "model_not_found"}, want: false},
		{name: "http-400-refusal", failure: &providerError{Status: 400}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := providerFailureMayHaveUnknownUsage(tc.failure); got != tc.want {
				t.Fatalf("unknown usage classification=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestHandleErrorDefinitiveConfigurationCodesBeforeStatusZero(t *testing.T) {
	for _, tc := range []struct {
		code, reason string
	}{
		{"invalid_prompt", "Gateway refused the request. Check the model, context and balance."},
		{"InVaLiD_PrOmPt", "Gateway refused the request. Check the model, context and balance."},
		{"invalid_request", "Gateway refused the request. Check the model, context and balance."},
		{"invalid_request_error", "Gateway refused the request. Check the model, context and balance."},
		{"context_length_exceeded", "Gateway refused the request. Check the model, context and balance."},
		{"invalid_parameter", "Gateway refused the request. Check the model, context and balance."},
		{"missing_required_parameter", "Gateway refused the request. Check the model, context and balance."},
		{"unsupported_parameter", "Gateway refused the request. Check the model, context and balance."},
		{"invalid_value", "Gateway refused the request. Check the model, context and balance."},
		{"unsupported_value", "Gateway refused the request. Check the model, context and balance."},
		{"invalid_api_key", "Gateway refused the request. Check the API key and permissions."},
		{"authentication_error", "Gateway refused the request. Check the API key and permissions."},
		{"permission_denied", "Gateway refused the request. Check the API key and permissions."},
		{"model_not_found", "model_not_found: check which models are available for this key."},
		{"insufficient_quota", "Group balance/billing error."},
	} {
		t.Run(tc.code, func(t *testing.T) {
			group := &team{teamState: teamState{runState: runState{Running: true, Reason: "Running", Config: config{MaxErrors: 10}}}, errorStreak: 1}
			r := &runner{}
			r.handleError(group, &providerError{Code: tc.code, Message: "fixture configuration failure"}, "fixture configuration failure")
			if !group.Stopping || group.Reason != tc.reason || !group.cooldown.IsZero() {
				t.Fatalf("definitive error must stop dispatch without backoff: stopping=%v reason=%q cooldown=%v", group.Stopping, group.Reason, group.cooldown)
			}
		})
	}
}

func TestHandleErrorTransientBackoffPreserved(t *testing.T) {
	for _, tc := range []struct {
		name         string
		failure      *providerError
		streak       int
		want         time.Duration
		keepCooldown bool
	}{
		{name: "transport", streak: 1, want: 2 * time.Second},
		{name: "unknown SSE code", failure: &providerError{Code: "new_provider_error"}, streak: 1, want: 2 * time.Second},
		{name: "configuration substring is insufficient", failure: &providerError{Code: "invalid_prompt_upstream_error"}, streak: 1, want: 2 * time.Second},
		{name: "server SSE code", failure: &providerError{Code: "server_error"}, streak: 2, want: 4 * time.Second},
		{name: "upstream SSE code", failure: &providerError{Code: "upstream_error"}, streak: 3, want: 8 * time.Second},
		{name: "HTTP 503", failure: &providerError{Status: 503}, streak: 4, want: 16 * time.Second},
		{name: "HTTP 500 cap", failure: &providerError{Status: 500}, streak: 5, want: 30 * time.Second},
		{name: "long streak cap", failure: &providerError{}, streak: 20, want: 30 * time.Second},
		{name: "HTTP 429 Retry-After", failure: &providerError{Status: 429, RetryAfter: 7 * time.Second}, streak: 5, want: 7 * time.Second},
		{name: "upstream code before HTTP 400", failure: &providerError{Status: 400, Code: "upstream_error"}, streak: 1, want: 2 * time.Second},
		{name: "too many requests code", failure: &providerError{Status: 400, Code: "too_many_requests"}, streak: 1, want: 2 * time.Second},
		{name: "rate limit code", failure: &providerError{Status: 400, Code: "rate_limit_exceeded"}, streak: 1, want: 2 * time.Second},
		{name: "longer cooldown survives", failure: &providerError{Status: 429, RetryAfter: time.Second}, streak: 1, keepCooldown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := &team{teamState: teamState{runState: runState{Running: true, Reason: "Running", Config: config{MaxErrors: 1}}}, errorStreak: tc.streak}
			if tc.keepCooldown {
				group.cooldown = time.Now().Add(time.Minute)
			}
			previous := group.cooldown
			before := time.Now()
			(&runner{}).handleError(group, tc.failure, "fixture transient failure")
			after := time.Now()
			if group.Stopping || group.Reason != "Running" {
				t.Fatalf("transient error stopped dispatch: %q", group.Reason)
			}
			if tc.keepCooldown {
				if !group.cooldown.Equal(previous) {
					t.Fatalf("cooldown shortened from %v to %v", previous, group.cooldown)
				}
			} else if group.cooldown.Before(before.Add(tc.want)) || group.cooldown.After(after.Add(tc.want)) {
				t.Fatalf("cooldown = %v; want %v after handling", group.cooldown, tc.want)
			}
		})
	}
}

func TestRunnerSSEConfigurationErrorsDrainWithoutRepeat(t *testing.T) {
	for _, event := range []struct {
		name, data string
	}{
		{"error", `{"type":"error","code":"invalid_prompt","message":"fixture configuration failure"}`},
		{"response.failed", `{"type":"response.failed","response":{"id":"fixture-failed","status":"failed","error":{"code":"invalid_prompt","message":"fixture configuration failure"},"usage":{"input_tokens":10,"output_tokens":1}}}`},
	} {
		t.Run(event.name, func(t *testing.T) {
			root := t.TempDir()
			twoActive, releaseError, releaseSuccess := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var errorOnce, successOnce sync.Once
			var requests atomic.Int64
			var cancelled atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				if request.URL.Path != "/v1/responses" || request.Header.Get("Authorization") != "Bearer regression-fake-key" {
					t.Error("incorrect fixture request")
				}
				n := requests.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if n == 2 {
					close(twoActive)
				}
				var release <-chan struct{}
				switch n {
				case 1:
					release = releaseError
				case 2:
					release = releaseSuccess
				default:
					fmt.Fprintf(w, "data: %s\n\n", event.data)
					return
				}
				select {
				case <-release:
				case <-request.Context().Done():
					cancelled.Store(true)
					return
				}
				if n == 1 {
					fmt.Fprint(w, "data: {\"type\":\"response.in_progress\",\"response\":{\"id\":\"fixture-failed\",\"status\":\"in_progress\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n")
					fmt.Fprintf(w, "data: %s\n\n", event.data)
				} else {
					fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"fixture-success\",\"status\":\"completed\",\"usage\":{\"input_tokens\":20,\"output_tokens\":2}}}\n\n")
				}
			}))
			cfg := defaults()
			cfg.BaseURL, cfg.Model = srv.URL, "fixture-model"
			cfg.Concurrency, cfg.InputTokens, cfg.MaxRequests, cfg.RequestTimeout = 2, 256, 10, 5
			cfg.AutoRepeat, cfg.StopOnTarget = true, false
			r := &runner{root: root, provide: callProvider}
			t.Cleanup(func() {
				r.stop()
				errorOnce.Do(func() { close(releaseError) })
				successOnce.Do(func() { close(releaseSuccess) })
				srv.Close()
				waitState(t, r, func(s dashboardState) bool { return !s.Running })
			})
			first, err := r.start(cfg, []string{"regression-fake-key"})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-twoActive:
			case <-time.After(2 * time.Second):
				t.Fatal("two fixture requests did not start")
			}
			r.mu.Lock()
			r.halt(r.teams[0], timeLimit)
			r.mu.Unlock()
			errorOnce.Do(func() { close(releaseError) })
			draining := waitState(t, r, func(s dashboardState) bool { return s.Stats.Failed == 1 && s.Stats.Active == 1 })
			if !draining.Running || !draining.Stopping || draining.Stats.Started != 2 || len(draining.Teams) != 1 || draining.Teams[0].Reason != "Gateway refused the request. Check the model, context and balance." {
				t.Fatalf("configuration error must replace time limit and keep the other request draining: %+v", draining.runState)
			}
			successOnce.Do(func() { close(releaseSuccess) })
			final := waitState(t, r, func(s dashboardState) bool { return !s.Running })
			if final.ID != first.ID || final.Reason != "Gateway refused the request. Check the model, context and balance." || final.Stats.Started != 2 || final.Stats.Completed != 1 || final.Stats.Failed != 1 || final.Stats.Active != 0 || final.Stats.Unknown != 0 || final.Stats.PromptTokens != 30 || final.Stats.CompletionTokens != 3 {
				t.Fatalf("drained results or cycle identity changed: %+v", final.runState)
			}
			if requests.Load() != 2 || cancelled.Load() {
				t.Fatalf("requests=%d cancelled=%v; expected two drained requests and no repeat", requests.Load(), cancelled.Load())
			}
		})
	}
}

func TestRunnerTransientFailureDispatchesNewSequence(t *testing.T) {
	cfg := defaults()
	cfg.MaxRequests, cfg.Concurrency, cfg.InputTokens = 2, 1, 256
	cfg.AutoRepeat, cfg.StopOnTarget = false, false
	prompts := make(chan string, 2)
	var calls atomic.Int64
	r := &runner{root: t.TempDir(), provide: func(_ context.Context, _ config, key, prompt string) (responseResult, error) {
		if key != "regression-fake-key" {
			t.Error("unexpected fixture key")
		}
		prompts <- prompt
		if calls.Add(1) == 1 {
			return responseResult{}, &providerError{Code: "upstream_error", Message: "fixture transient failure", RetryAfter: 20 * time.Millisecond}
		}
		return responseResult{Status: "completed", Usage: &Usage{PromptTokens: 1}}, nil
	}}
	if _, err := r.start(cfg, []string{"regression-fake-key"}); err != nil {
		t.Fatal(err)
	}
	final := waitState(t, r, func(s dashboardState) bool { return !s.Running })
	if calls.Load() != 2 || final.Stats.Started != 2 || final.Stats.Failed != 1 || final.Stats.Completed != 1 || final.Reason != requestLimit {
		t.Fatalf("transient failure should continue to a new request: %+v, calls=%d", final.runState, calls.Load())
	}
	first, second := <-prompts, <-prompts
	if !strings.Contains(first, "Reference "+final.ID+".1\n") || !strings.Contains(second, "Reference "+final.ID+".2\n") {
		t.Fatal("transient failure retried the same request sequence")
	}
}
