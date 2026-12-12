//go:build cli || !windows

package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCLIUpstreamRecoveryKeepsSessionFailure(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"routing-loop", `{"error":{"code":"request_loop_detected","message":"` + routingLoopMessage + `"}}`},
		{"upstream-type-only", `{"error":{"type":"upstream_error","message":"Upstream request failed"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cliTestEnv(t)
			var calls atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Retry-After", "0.01")
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprint(w, tc.body)
					return
				}
				cliFixtureResponse(w)
			}))
			defer srv.Close()
			path := cliTestConfig(t, map[string]any{
				"base_url": srv.URL, "model": "fixture-model", "api_key": "fixture-key",
				"concurrency": 1, "input_tokens": 256, "max_requests": 1,
				"max_errors": 3, "auto_repeat": true, "request_timeout": 10,
				"stop_on_target": true, "initial_spend": 0, "target_spend": 0.0001,
				"input_price": 1, "cached_input_price": 1,
			})
			runs := t.TempDir()
			var out, diagnostics bytes.Buffer
			code := runCLI([]string{"run", "--config", path, "--runs", runs}, &out, &diagnostics, nil)
			states := cliReadSummaries(t, runs)
			if code != 1 || calls.Load() != 2 || len(states) != 2 || !strings.Contains(out.String(), "started=2 completed=1 failed=1") || !strings.Contains(out.String(), "tokens=110") {
				t.Fatalf("recovered CLI session lost its failure: exit=%d calls=%d stdout=%s stderr=%s", code, calls.Load(), out.String(), diagnostics.String())
			}
			var final teamState
			for _, state := range states {
				if state.Cycle == 2 {
					final = state
				}
			}
			if final.Stats.Failed != 0 || final.Stats.Unknown != 0 || final.SessionStats.Failed != 1 || final.SessionStats.Unknown != 1 || final.SessionStats.Completed != 1 || final.SessionStats.Started != 2 || final.Reason != spendLimit {
				t.Fatalf("incorrect final session totals: %+v", final)
			}
		})
	}
}

func TestCLIRoutingLoopThresholdStopsAutoRepeat(t *testing.T) {
	cliTestEnv(t)
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":{"code":"request_loop_detected","message":%q}}`, routingLoopMessage)
	}))
	defer srv.Close()
	path := cliTestConfig(t, map[string]any{
		"base_url": srv.URL, "model": "fixture-model", "api_key": "fixture-key",
		"concurrency": 1, "input_tokens": 256, "max_requests": 1,
		"max_errors": 1, "auto_repeat": true, "request_timeout": 10,
	})
	runs := t.TempDir()
	var out, diagnostics bytes.Buffer
	code := runCLI([]string{"run", "--config", path, "--runs", runs}, &out, &diagnostics, nil)
	states := cliReadSummaries(t, runs)
	if code != 1 || calls.Load() != 1 || len(states) != 1 || states[0].Reason != routingLoopLimit || states[0].Stats.Failed != 1 || states[0].Stats.Unknown != 1 || states[0].Stats.Active != 0 {
		t.Fatalf("threshold did not bound automatic repeat: exit=%d calls=%d states=%+v", code, calls.Load(), states)
	}
}
