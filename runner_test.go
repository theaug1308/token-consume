package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func waitState(t *testing.T, r *runner, check func(dashboardState) bool) dashboardState {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s := r.dashboard()
		if check(s) {
			return s
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("unexpected state", r.dashboard().Reason)
	return dashboardState{}
}

func TestRepeatPreservesSpend(t *testing.T) {
	cfg := defaults()
	cfg.MaxRequests, cfg.Concurrency, cfg.InputTokens = 1, 1, 256
	cfg.StopOnTarget, cfg.InitialSpend, cfg.TargetSpend, cfg.InputPrice = true, 0, 2, 10000
	r := &runner{root: t.TempDir(), provide: func(context.Context, config, string, string) (responseResult, error) {
		return responseResult{Usage: &Usage{PromptTokens: 100}}, nil
	}}
	if _, err := r.start(cfg, []string{"fixture-key"}); err != nil {
		t.Fatal(err)
	}
	final := waitState(t, r, func(s dashboardState) bool { return !s.Running })
	if final.Stats.Spend != 2 || final.Reason != spendLimit {
		t.Fatal(final.Stats.Spend, final.Reason)
	}
	files, err := filepath.Glob(filepath.Join(r.root, "team-1", "*", "summary.json"))
	if err != nil || len(files) != 2 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		var report teamState
		if err != nil || json.Unmarshal(data, &report) != nil || report.Running || report.Stopping || report.Stats.CycleSpend != 1 {
			t.Fatalf("invalid final report %v: %s", err, data)
		}
	}
}

func TestRepeatPreservesRPM(t *testing.T) {
	cfg := defaults()
	cfg.MaxRequests, cfg.RPMLimit, cfg.Concurrency, cfg.InputTokens = 1, 1, 1, 256
	r := &runner{root: t.TempDir(), provide: func(context.Context, config, string, string) (responseResult, error) {
		return responseResult{Usage: &Usage{PromptTokens: 100}}, nil
	}}
	first, err := r.start(cfg, []string{"fixture-key"})
	if err != nil {
		t.Fatal(err)
	}
	next := waitState(t, r, func(s dashboardState) bool { return s.ID != first.ID })
	if next.Stats.Started != 0 {
		t.Fatal("rate limit reset in next cycle")
	}
	r.stop()
	waitState(t, r, func(s dashboardState) bool { return !s.Running })
}

func TestFatalResponsePreventsTimeRepeat(t *testing.T) {
	cfg := defaults()
	cfg.Concurrency, cfg.InputTokens = 1, 256
	active, release := make(chan struct{}), make(chan struct{})
	r := &runner{root: t.TempDir(), provide: func(context.Context, config, string, string) (responseResult, error) {
		close(active)
		<-release
		return responseResult{}, &providerError{Status: 401, Message: "fixture-key"}
	}}
	first, err := r.start(cfg, []string{"fixture-key"})
	if err != nil {
		t.Fatal(err)
	}
	<-active
	r.mu.Lock()
	r.halt(r.teams[0], timeLimit)
	r.mu.Unlock()
	close(release)
	final := waitState(t, r, func(s dashboardState) bool { return !s.Running })
	if final.ID != first.ID || !strings.Contains(final.Reason, "Gateway refused") || strings.Contains(final.LastError, "fixture-key") {
		t.Fatal("fatal auth must stop repeat and redact the key")
	}
}

func TestRunnerStartGateStopsBeforeDispatch(t *testing.T) {
	cfg := defaults()
	cfg.Concurrency, cfg.MaxRequests, cfg.AutoRepeat = 2, 1, false
	called := make(chan struct{}, 1)
	r := &runner{root: t.TempDir(), provide: func(context.Context, config, string, string) (responseResult, error) {
		called <- struct{}{}
		return responseResult{Status: "completed", Usage: &Usage{PromptTokens: 1}}, nil
	}}
	if _, err := r.startBeforeDispatch(cfg, []string{"fixture-a", "fixture-b"}, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	final := waitState(t, r, func(s dashboardState) bool { return !s.Running })
	if len(final.Teams) != 2 {
		t.Fatalf("expected both prepared teams, got %d", len(final.Teams))
	}
	select {
	case <-called:
		t.Fatal("start gate dispatched a request after stop")
	default:
	}
	paths, err := filepath.Glob(filepath.Join(r.root, "team-*", "*", "summary.json"))
	if err != nil || len(paths) != 2 {
		t.Fatalf("expected a saved summary per team: %d %v", len(paths), err)
	}
	for _, team := range final.Teams {
		if team.Reason != stopPressed || team.Stats.Started != 0 || team.Stats.Active != 0 {
			t.Fatalf("unexpected gated team state: %+v", team.runState)
		}
	}
}

func TestCredentialRedactionCoversConfigStateAndSummary(t *testing.T) {
	short, long := "fixture-secret", "fixture-secret-extension"
	if got := redact(long+"|"+short, []string{short, long}); got != "[REDACTED]|[REDACTED]" {
		t.Fatalf("overlapping credentials were not fully redacted: %q", got)
	}
	cfg := defaults()
	cfg.BaseURL = "http://gateway.invalid/" + long
	cfg.Model, cfg.UserAgent = short, long
	cfg.InputStrategy, cfg.Task, cfg.ReasoningEffort = short, long, short
	cfg.CustomPrompt, cfg.Concurrency, cfg.MaxRequests, cfg.AutoRepeat = "private prompt", 1, 1, false
	r := &runner{local: cfg, root: t.TempDir(), provide: func(context.Context, config, string, string) (responseResult, error) {
		return responseResult{Status: "completed", Usage: &Usage{PromptTokens: 1}}, nil
	}}
	state, err := r.start(cfg, []string{short, long})
	if err != nil {
		t.Fatal(err)
	}
	final := waitState(t, r, func(s dashboardState) bool { return !s.Running })
	if len(state.Teams) != 2 || len(final.Teams) != 2 {
		t.Fatal("expected one independent team per credential")
	}
	for _, c := range append([]config{final.Config}, final.Teams[0].Config, final.Teams[1].Config) {
		for _, key := range []string{short, long} {
			if strings.Contains(c.BaseURL+c.Model+c.UserAgent+c.InputStrategy+c.Task+c.ReasoningEffort, key) {
				t.Fatal("credential leaked in public config state")
			}
		}
		if c.CustomPrompt != "" {
			t.Fatal("private prompt should remain omitted from public config")
		}
	}
	paths, err := filepath.Glob(filepath.Join(r.root, "team-*", "*", "summary.json"))
	if err != nil || len(paths) != 2 {
		t.Fatalf("expected one summary per team: %d %v", len(paths), err)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{short, long} {
			if strings.Contains(string(data), key) {
				t.Fatal("credential leaked in team summary")
			}
		}
	}
}
