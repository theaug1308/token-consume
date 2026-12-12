package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSessionStatisticsSurviveAutoRepeat(t *testing.T) {
	cfg := defaults()
	cfg.MaxRequests, cfg.Concurrency, cfg.InputTokens = 1, 1, 256
	cfg.StopOnTarget, cfg.InitialSpend, cfg.TargetSpend, cfg.InputPrice, cfg.CachedPrice = true, 0, 2, 10000, 10000
	r := &runner{root: t.TempDir(), provide: func(context.Context, config, string, string) (responseResult, error) {
		return responseResult{Usage: &Usage{PromptTokens: 100, CompletionTokens: 10, CachedTokens: 20, ReasoningTokens: 3}, Status: "completed"}, nil
	}}
	if _, err := r.start(cfg, []string{"fixture-session-key"}); err != nil {
		t.Fatal(err)
	}
	final := waitState(t, r, func(s dashboardState) bool { return !s.Running })
	team := final.Teams[0]
	if team.Cycle != 2 || team.Stats.Completed != 1 || team.Stats.PromptTokens != 100 || team.SessionStats.Started != 2 || team.SessionStats.Completed != 2 ||
		team.SessionStats.PromptTokens != 200 || team.SessionStats.CompletionTokens != 20 || team.SessionStats.CachedTokens != 40 || team.SessionStats.ReasoningTokens != 6 ||
		team.SessionStats.Spend != 2 || team.SessionStats.Active != 0 || team.SessionStats.Elapsed < team.Stats.Elapsed {
		t.Fatalf("cycle/session contract failed: %+v", team)
	}
	paths, err := filepath.Glob(filepath.Join(r.root, "team-1", "*", "summary.json"))
	if err != nil || len(paths) != 2 {
		t.Fatal("wrong summaries", err)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		var s teamState
		if err != nil || json.Unmarshal(data, &s) != nil || s.SessionStats.Completed != int64(s.Cycle) || s.SessionStats.PromptTokens != int64(s.Cycle)*100 {
			t.Fatal("persisted cumulative stats are incomplete")
		}
	}
}
