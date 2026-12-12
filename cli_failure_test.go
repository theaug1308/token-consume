//go:build cli || !windows

package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type cliBlockedWriter struct {
	blocked chan struct{}
	release chan struct{}
}

func (w *cliBlockedWriter) Write(data []byte) (int, error) {
	select {
	case w.blocked <- struct{}{}:
	default:
	}
	<-w.release
	return len(data), nil
}

func TestCLIBlockedOutputDoesNotBlockSignalDrain(t *testing.T) {
	cliTestEnv(t)
	active, release := make(chan struct{}, 1), make(chan struct{})
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		active <- struct{}{}
		<-release
		cliFixtureResponse(w)
	}))
	defer srv.Close()
	defer close(release)
	path := cliTestConfig(t, map[string]any{"base_url": srv.URL, "api_key": "fake-team-one", "concurrency": 1, "input_tokens": 256, "max_requests": 1, "auto_repeat": true, "request_timeout": 10})
	runs := t.TempDir()
	writer := &cliBlockedWriter{blocked: make(chan struct{}, 1), release: make(chan struct{})}
	defer close(writer.release)
	var diagnostics bytes.Buffer
	signals, done := make(chan os.Signal, 1), make(chan int, 1)
	go func() {
		done <- runCLI([]string{"run", "--config", path, "--runs", runs}, writer, &diagnostics, signals)
	}()
	select {
	case <-active:
	case <-time.After(3 * time.Second):
		t.Fatal("generation did not start with a blocked log sink")
	}
	<-writer.blocked
	signals <- syscall.SIGTERM
	// Keep generation active briefly so stop is processed before a repeat cycle.
	select {
	case <-done:
		t.Fatal("exited without draining")
	case <-time.After(200 * time.Millisecond):
	}
	release <- struct{}{}
	select {
	case code := <-done:
		if code != 1 { // The blocked output is an operational failure.
			t.Fatal("blocked sink must fail after drain", code)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("blocked stdout prevented signal/drain/exit")
	}
	if requests.Load() != 1 {
		t.Fatal("signal did not stop dispatch")
	}
	cliAssertArtifacts(t, runs, 1, 1)
}

func TestCLIDrainTimeoutRecordsUnknownUsage(t *testing.T) {
	cliTestEnv(t)
	active := make(chan struct{}, 1)
	release := make(chan struct{})
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		active <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	path := cliTestConfig(t, map[string]any{"base_url": srv.URL, "api_key": "fake-team-one", "concurrency": 1, "input_tokens": 256, "request_timeout": 10, "max_requests": 2, "auto_repeat": true})
	runs := t.TempDir()
	var out, diagnostics bytes.Buffer
	signals, done := make(chan os.Signal, 1), make(chan int, 1)
	go func() {
		done <- runCLI([]string{"run", "--config", path, "--runs", runs, "--log-interval", "1s"}, &out, &diagnostics, signals)
	}()
	select {
	case <-active:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not start")
	}
	signals <- syscall.SIGTERM
	select {
	case code := <-done:
		if code != 1 {
			t.Fatal("timeout/unknown usage must take precedence over signal", code)
		}
	case <-time.After(13 * time.Second):
		t.Fatal("request timeout did not bound drain; stdout=", out.String(), "stderr=", diagnostics.String())
	}
	s := cliReadSummaries(t, runs)
	if requests.Load() != 1 || len(s) != 1 || s[0].Stats.Unknown != 1 || s[0].Stats.Failed != 1 || s[0].Stats.Active != 0 || !strings.Contains(out.String(), "draining") {
		t.Fatal("timeout did not save unknown usage exactly once")
	}
}

func TestCLIStorageFailureAfterUsageStopsRepeat(t *testing.T) {
	cliTestEnv(t)
	active, release := make(chan struct{}, 1), make(chan struct{})
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		active <- struct{}{}
		<-release
		cliFixtureResponse(w)
	}))
	defer srv.Close()
	defer close(release)
	path := cliTestConfig(t, map[string]any{"base_url": srv.URL, "api_key": "fake-team-one", "concurrency": 1, "input_tokens": 256, "max_requests": 1, "auto_repeat": true})
	runs := t.TempDir()
	var out, diagnostics bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- runCLI([]string{"run", "--config", path, "--runs", runs}, &out, &diagnostics, nil) }()
	select {
	case <-active:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not start")
	}
	dirs, err := filepath.Glob(filepath.Join(runs, "team-1", "*"))
	if err != nil || len(dirs) != 1 {
		t.Fatal("missing cycle directory")
	}
	// Occupy only this test's intended summary path, without deleting any file.
	if err := os.Mkdir(filepath.Join(dirs[0], "summary.json"), 0700); err != nil {
		t.Fatal(err)
	}
	release <- struct{}{}
	select {
	case code := <-done:
		if code != 1 {
			t.Fatal("storage failure should be operational error", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("storage failure did not stop repeat")
	}
	events, err := os.ReadFile(filepath.Join(dirs[0], "events.jsonl"))
	if requests.Load() != 1 || err != nil || !bytes.Contains(events, []byte(`"prompt_tokens":100`)) || !strings.Contains(out.String(), "tokens=110") || !strings.Contains(out.String(), "local results could not be written") {
		t.Fatal("storage failure lost received usage or repeated workload")
	}
}

func TestCLIAmbiguousProviderFailuresRecordUnknownUsage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		code   string
	}{
		{name: "http-504", status: http.StatusGatewayTimeout, code: "gateway_timeout"},
		{name: "http-400-upstream-error", status: http.StatusBadRequest, code: "upstream_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cliTestEnv(t)
			var requests atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				fmt.Fprintf(w, `{"error":{"code":%q,"message":"fixture upstream failure"}}`, tc.code)
			}))
			defer srv.Close()
			path := cliTestConfig(t, map[string]any{
				"base_url": srv.URL, "api_key": "fake-team", "model": "fixture-model",
				"concurrency": 1, "input_tokens": 256, "max_requests": 1,
				"request_timeout": 10, "auto_repeat": false,
			})
			runs := t.TempDir()
			var out, errOut bytes.Buffer
			if code := runCLI([]string{"run", "--config", path, "--runs", runs}, &out, &errOut, nil); code != 1 {
				t.Fatalf("ambiguous provider failure exit=%d, stderr=%s", code, errOut.String())
			}
			states := cliReadSummaries(t, runs)
			if requests.Load() != 1 || len(states) != 1 || states[0].Stats.Failed != 1 || states[0].Stats.Unknown != 1 || states[0].Stats.Completed != 0 {
				t.Fatalf("ambiguous usage was not preserved: requests=%d summaries=%+v", requests.Load(), states)
			}
		})
	}
}

func TestCLIEarlierFailedCycleRemainsInSessionResult(t *testing.T) {
	cliTestEnv(t)
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"upstream_error\",\"message\":\"temporary\"},\"usage\":{\"input_tokens\":100,\"output_tokens\":10}}}\n\n")
			return
		}
		cliFixtureResponse(w)
	}))
	defer srv.Close()
	path := cliTestConfig(t, map[string]any{"base_url": srv.URL, "api_key": "fake-team-one", "concurrency": 1, "input_tokens": 256, "max_requests": 1, "auto_repeat": true,
		"stop_on_target": true, "initial_spend": 0, "target_spend": 0.0002, "input_price": 1, "cached_input_price": 1})
	runs := t.TempDir()
	var out, diagnostics bytes.Buffer
	code := runCLI([]string{"run", "--config", path, "--runs", runs}, &out, &diagnostics, nil)
	states := cliReadSummaries(t, runs)
	if code != 1 || requests.Load() != 2 || len(states) != 2 || !strings.Contains(out.String(), "started=2 completed=1 failed=1") || !strings.Contains(out.String(), "tokens=220") {
		t.Fatalf("earlier failure lost across repeat: code=%d requests=%d log=%s", code, requests.Load(), out.String())
	}
	var final teamState
	for _, s := range states {
		if s.Cycle == 2 {
			final = s
		}
	}
	if final.Stats.Failed != 0 || final.SessionStats.Failed != 1 || final.SessionStats.Completed != 1 || final.SessionStats.PromptTokens != 200 {
		t.Fatal("cycle vs session failure contract changed")
	}
}
