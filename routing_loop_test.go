package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const routingLoopMessage = "loop detected: request looped back from upstream ext-channel#7(route.fixture.invalid)"
const routingLoopLimit = "Upstream routing loop: consecutive error limit reached."

func routingLoopFailure() *providerError {
	return &providerError{Status: 400, Code: "request_loop_detected", Message: "HTTP 400: " + routingLoopMessage, RetryAfter: time.Millisecond}
}

func TestProviderRoutingLoopErrorEnvelopes(t *testing.T) {
	for _, tc := range []struct {
		name, raw, code string
		loop, unknown   bool
	}{
		{"observed-code", `{"error":{"code":"request_loop_detected","message":"` + routingLoopMessage + `"}}`, "request_loop_detected", true, true},
		{"top-level", `{"message":"` + routingLoopMessage + `"}`, "", true, true},
		{"plain-text", routingLoopMessage, "", true, true},
		{"nested-without-code", `{"error":{"type":"api_error","message":"` + routingLoopMessage + `"}}`, "", true, true},
		{"observed-upstream-type", `{"error":{"type":"upstream_error","message":"Upstream request failed"}}`, "upstream_error", false, true},
		{"explicit-code-wins", `{"error":{"code":"invalid_prompt","type":"upstream_error","message":"` + routingLoopMessage + `"}}`, "invalid_prompt", false, false},
		{"ordinary-bad-request", `{"error":{"type":"invalid_request_error","message":"Bad parameter"}}`, "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				if req.Method != http.MethodPost || req.URL.Path != "/v1/responses" || req.Header.Get("Authorization") != "Bearer fixture-key" {
					t.Error("incorrect fixture request")
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "7")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, tc.raw)
			}))
			defer srv.Close()
			cfg := defaults()
			cfg.BaseURL, cfg.RequestTimeout = srv.URL, 3
			_, err := callProvider(context.Background(), cfg, "fixture-key", "fixture input")
			var failure *providerError
			if !errors.As(err, &failure) || failure.Status != 400 || failure.Code != tc.code || failure.RetryAfter != 7*time.Second {
				t.Fatalf("lost provider error fields: %v", err)
			}
			if failure.isUpstreamRoutingLoop() != tc.loop || providerFailureMayHaveUnknownUsage(failure) != tc.unknown || calls.Load() != 1 {
				t.Fatalf("classification or no-resend contract failed: loop=%v unknown=%v calls=%d", failure.isUpstreamRoutingLoop(), providerFailureMayHaveUnknownUsage(failure), calls.Load())
			}
		})
	}
}

func TestRoutingLoopClassificationIsNarrow(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure *providerError
		want    bool
	}{
		{"nil", nil, false},
		{"code-with-different-wording", &providerError{Status: 400, Code: "REQUEST_LOOP_DETECTED", Message: "Routing failed"}, true},
		{"normalized-message", &providerError{Status: 400, Message: "  HTTP 400: LOOP DETECTED: REQUEST LOOPED BACK FROM UPSTREAM route.fixture.invalid  "}, true},
		{"upstream-code-with-signature", &providerError{Status: 400, Code: "upstream_error", Message: routingLoopMessage}, true},
		{"quoted-prompt", &providerError{Status: 400, Message: "Invalid prompt contains: " + routingLoopMessage}, false},
		{"unrelated-loop", &providerError{Status: 400, Message: "loop detected in client input"}, false},
		{"invalid-prompt", &providerError{Status: 400, Code: "invalid_prompt", Message: routingLoopMessage}, false},
		{"model", &providerError{Status: 400, Code: "model_not_found", Message: routingLoopMessage}, false},
		{"auth", &providerError{Status: 400, Code: "invalid_api_key", Message: routingLoopMessage}, false},
		{"billing", &providerError{Status: 400, Code: "insufficient_quota", Message: routingLoopMessage}, false},
		{"unknown-explicit-code", &providerError{Status: 400, Code: "new_client_error", Message: routingLoopMessage}, false},
		{"unauthorized-status", &providerError{Status: 401, Code: "request_loop_detected", Message: routingLoopMessage}, false},
		{"no-http-status", &providerError{Code: "request_loop_detected", Message: routingLoopMessage}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.failure.isUpstreamRoutingLoop(); got != tc.want {
				t.Fatalf("routing loop=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestRoutingLoopErrorLimitAndCooldown(t *testing.T) {
	for _, tc := range []struct {
		name        string
		streak, max int
		retry, want time.Duration
		stop, keep  bool
	}{
		{name: "explicit-one-error-limit", streak: 1, max: 1, stop: true},
		{name: "first", streak: 1, max: 3, want: 2 * time.Second},
		{name: "second", streak: 2, max: 3, want: 4 * time.Second},
		{name: "threshold", streak: 3, max: 3, stop: true},
		{name: "third-delay", streak: 3, max: 10, want: 8 * time.Second},
		{name: "fourth-delay", streak: 4, max: 10, want: 16 * time.Second},
		{name: "capped", streak: 8, max: 10, want: 30 * time.Second},
		{name: "retry-after", streak: 2, max: 3, retry: 7 * time.Second, want: 7 * time.Second},
		{name: "keep-longer-cooldown", streak: 1, max: 3, retry: time.Second, keep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := &team{teamState: teamState{runState: runState{Running: true, Reason: "Running", Config: config{MaxErrors: tc.max}}}, errorStreak: tc.streak}
			failure := routingLoopFailure()
			failure.RetryAfter = tc.retry
			if tc.keep {
				group.cooldown = time.Now().Add(time.Minute)
			}
			previous, before := group.cooldown, time.Now()
			(&runner{}).handleError(group, failure, failure.Message)
			after := time.Now()
			if group.Stopping != tc.stop {
				t.Fatalf("stopping=%v, want %v", group.Stopping, tc.stop)
			}
			if tc.stop {
				if group.Reason != routingLoopLimit || !group.cooldown.IsZero() {
					t.Fatalf("incorrect stop: reason=%q cooldown=%v", group.Reason, group.cooldown)
				}
			} else if tc.keep {
				if !group.cooldown.Equal(previous) {
					t.Fatal("shortened existing cooldown")
				}
			} else if group.cooldown.Before(before.Add(tc.want)) || group.cooldown.After(after.Add(tc.want)) {
				t.Fatalf("cooldown %v outside expected %v delay", group.cooldown, tc.want)
			}
		})
	}
}

func TestRoutingLoopAccountingPreservesPartialUsage(t *testing.T) {
	for _, usage := range []*Usage{nil, {PromptTokens: 20, CompletionTokens: 2, CachedTokens: 5, ReasoningTokens: 1}} {
		name := "unknown"
		if usage != nil {
			name = "known-partial-usage"
		}
		t.Run(name, func(t *testing.T) {
			cfg := defaults()
			cfg.MaxErrors, cfg.AutoRepeat = 3, false
			group := &team{root: t.TempDir(), teamState: teamState{runState: runState{Config: cfg}, Name: "Fixture"}}
			if err := group.openCycle(time.Now()); err != nil {
				t.Fatal(err)
			}
			group.inFlight[1] = time.Now()
			group.Stats.Started, group.SessionStats.Started = 1, 1
			r := &runner{}
			r.complete(group, 1, responseResult{Text: "partial result", Usage: usage}, routingLoopFailure())
			wantUnknown := int64(0)
			if usage == nil {
				wantUnknown = 1
			}
			if group.Stats.Failed != 1 || group.Stats.Unknown != wantUnknown || group.SessionStats.Unknown != wantUnknown || group.SessionStats.Failed != 1 || len(group.inFlight) != 0 {
				t.Fatalf("incorrect failed/unknown counts: cycle=%+v session=%+v", group.Stats, group.SessionStats)
			}
			if usage != nil && (group.Stats.Usage != *usage || group.SessionStats.Usage != *usage) {
				t.Fatal("lost valid partial usage")
			}
			text, err := os.ReadFile(filepath.Join(group.dir, "response-000001.txt"))
			if err != nil || string(text) != "partial result" {
				t.Fatal("lost partial response text")
			}
		})
	}
}

func TestRunnerRoutingLoopContinuesWithNewSequencesAndResetsStreak(t *testing.T) {
	cfg := defaults()
	cfg.MaxRequests, cfg.Concurrency, cfg.InputTokens, cfg.MaxErrors = 4, 1, 256, 2
	cfg.AutoRepeat, cfg.StopOnTarget = false, false
	prompts := make(chan string, 4)
	var calls atomic.Int64
	r := &runner{root: t.TempDir(), provide: func(_ context.Context, _ config, _, prompt string) (responseResult, error) {
		prompts <- prompt
		if calls.Add(1)%2 == 1 {
			return responseResult{}, routingLoopFailure()
		}
		return responseResult{Status: "completed", Usage: &Usage{PromptTokens: 10, CompletionTokens: 1}}, nil
	}}
	t.Cleanup(func() { r.stop(); waitState(t, r, func(s dashboardState) bool { return !s.Running }) })
	if _, err := r.start(cfg, []string{"fixture-key"}); err != nil {
		t.Fatal(err)
	}
	final := waitState(t, r, func(s dashboardState) bool { return !s.Running })
	if calls.Load() != 4 || final.Stats.Started != 4 || final.Stats.Failed != 2 || final.Stats.Unknown != 2 || final.Stats.Completed != 2 || final.Stats.PromptTokens != 20 || final.Reason != requestLimit {
		t.Fatalf("failed recovery or streak reset: %+v calls=%d", final.runState, calls.Load())
	}
	for seq := 1; seq <= 4; seq++ {
		if !strings.Contains(<-prompts, fmt.Sprintf("Reference %s.%d\n", final.ID, seq)) {
			t.Fatal("a failed request was resent or a sequence was skipped")
		}
	}
}

func TestRunnerRoutingLoopLimitSurvivesAutoRepeat(t *testing.T) {
	cfg := defaults()
	cfg.MaxRequests, cfg.Concurrency, cfg.InputTokens, cfg.MaxErrors = 1, 1, 256, 2
	cfg.AutoRepeat, cfg.StopOnTarget = true, false
	var calls atomic.Int64
	r := &runner{root: t.TempDir(), provide: func(context.Context, config, string, string) (responseResult, error) {
		calls.Add(1)
		return responseResult{}, routingLoopFailure()
	}}
	t.Cleanup(func() { r.stop(); waitState(t, r, func(s dashboardState) bool { return !s.Running }) })
	if _, err := r.start(cfg, []string{"fixture-key"}); err != nil {
		t.Fatal(err)
	}
	final := waitState(t, r, func(s dashboardState) bool { return !s.Running })
	group := final.Teams[0]
	if calls.Load() != 2 || group.Cycle != 2 || group.Reason != routingLoopLimit || group.SessionStats.Started != 2 || group.SessionStats.Failed != 2 || group.SessionStats.Unknown != 2 {
		t.Fatalf("repeat bypassed error bound: %+v calls=%d", group, calls.Load())
	}
}

func TestRunnerRoutingLoopLimitDrainsActiveRequest(t *testing.T) {
	cfg := defaults()
	cfg.Concurrency, cfg.InputTokens, cfg.MaxRequests, cfg.MaxErrors = 2, 256, 10, 1
	cfg.AutoRepeat, cfg.StopOnTarget = true, false
	twoActive, releaseError, releaseSuccess := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var errorOnce, successOnce sync.Once
	var calls atomic.Int64
	var cancelled atomic.Bool
	r := &runner{root: t.TempDir(), provide: func(ctx context.Context, _ config, _, _ string) (responseResult, error) {
		n := calls.Add(1)
		if n == 2 {
			close(twoActive)
		}
		release := releaseSuccess
		if n == 1 {
			release = releaseError
		}
		select {
		case <-ctx.Done():
			cancelled.Store(true)
			return responseResult{}, ctx.Err()
		case <-release:
		}
		if n == 1 {
			return responseResult{}, routingLoopFailure()
		}
		return responseResult{Status: "completed", Text: "drained result", Usage: &Usage{PromptTokens: 20, CompletionTokens: 2}}, nil
	}}
	t.Cleanup(func() {
		r.stop()
		errorOnce.Do(func() { close(releaseError) })
		successOnce.Do(func() { close(releaseSuccess) })
		waitState(t, r, func(s dashboardState) bool { return !s.Running })
	})
	first, err := r.start(cfg, []string{"fixture-key"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-twoActive:
	case <-time.After(2 * time.Second):
		t.Fatal("two requests did not start")
	}
	r.mu.Lock()
	r.halt(r.teams[0], timeLimit)
	r.mu.Unlock()
	errorOnce.Do(func() { close(releaseError) })
	draining := waitState(t, r, func(s dashboardState) bool { return s.Stats.Failed == 1 && s.Stats.Active == 1 })
	if !draining.Running || !draining.Stopping || draining.Teams[0].Reason != routingLoopLimit || draining.Stats.Started != 2 {
		t.Fatal("loop limit did not replace time limit while draining")
	}
	successOnce.Do(func() { close(releaseSuccess) })
	final := waitState(t, r, func(s dashboardState) bool { return !s.Running })
	if calls.Load() != 2 || cancelled.Load() || final.ID != first.ID || final.Teams[0].Cycle != 1 || final.Reason != routingLoopLimit || final.Stats.Active != 0 || final.Stats.Completed != 1 || final.Stats.Failed != 1 || final.Stats.Unknown != 1 || final.Stats.PromptTokens != 20 || final.Preview != "drained result" {
		t.Fatalf("lost drained result or repeated stopped cycle: %+v calls=%d", final.runState, calls.Load())
	}
}

func TestRunnerStopDuringRoutingLoopCooldown(t *testing.T) {
	cfg := defaults()
	cfg.Concurrency, cfg.InputTokens, cfg.MaxErrors = 1, 256, 10
	cfg.AutoRepeat, cfg.StopOnTarget = true, false
	var calls atomic.Int64
	r := &runner{root: t.TempDir(), provide: func(context.Context, config, string, string) (responseResult, error) {
		calls.Add(1)
		failure := routingLoopFailure()
		failure.RetryAfter = time.Minute
		return responseResult{}, failure
	}}
	t.Cleanup(func() { r.stop(); waitState(t, r, func(s dashboardState) bool { return !s.Running }) })
	if _, err := r.start(cfg, []string{"fixture-key"}); err != nil {
		t.Fatal(err)
	}
	waitState(t, r, func(s dashboardState) bool { return s.Stats.Failed == 1 })
	r.stop()
	final := waitState(t, r, func(s dashboardState) bool { return !s.Running })
	if calls.Load() != 1 || final.Reason != stopPressed || final.Stats.Unknown != 1 || final.Teams[0].Cycle != 1 {
		t.Fatal("stop did not interrupt cooldown without repeating")
	}
}
