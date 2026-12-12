//go:build cli || !windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the real entry point, flags, os.Exit and file persistence. The Linux
// version of this same suite also sends real SIGINT/SIGTERM (see platform files).
func TestCLIExecutable(t *testing.T) {
	cliTestEnv(t)
	exe := filepath.Join(t.TempDir(), "token-consume")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	build := exec.Command("go", "build", "-tags", "cli", "-o", exe, ".")
	if data, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, data)
	}
	var generation, models atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			models.Add(1)
			fmt.Fprint(w, `{"data":[{"id":"mock-runtime"}]}`)
		case "/v1/responses":
			generation.Add(1)
			cliFixtureResponse(w)
		default:
			t.Error("unexpected endpoint", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	path := cliTestConfig(t, map[string]any{"base_url": srv.URL + "/v1/chat/completions", "api_keys": []string{"fake-team-one", "fake-team-two"}, "model": "mock-runtime", "input_tokens": 256, "output_tokens": 16, "concurrency": 1, "max_requests": 1, "auto_repeat": true})
	work := t.TempDir()
	run := func(want int, args ...string) string {
		t.Helper()
		cmd := exec.Command(exe, args...)
		cmd.Dir = work
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill() // Only the isolated fake-gateway test child.
			<-done
			t.Fatal("CLI subprocess timed out")
		}
		if cmd.ProcessState.ExitCode() != want {
			t.Fatalf("exit=%d want=%d output=%s", cmd.ProcessState.ExitCode(), want, out.String())
		}
		return out.String()
	}
	run(0, "--help")
	run(2, "run", "--config", filepath.Join(work, "missing.json"))
	run(0, "preview", "--config", path, "--runs", "preview-runs")
	run(0, "run", "--config", path, "--dry-run")
	if generation.Load() != 0 || models.Load() != 0 {
		t.Fatal("preview executable contacted provider")
	}
	if out := run(0, "models", "--config", path); !strings.Contains(out, "model=mock-runtime") || models.Load() != 2 || generation.Load() != 0 {
		t.Fatal("models executable failed")
	}
	out := run(0, "run", "--config", path, "--runs", "relative-runs", "--workers", "1", "--no-auto-repeat", "--log-interval", "1s")
	if generation.Load() != 2 || !strings.Contains(out, "tokens=220 cached=80 reasoning=6") || strings.Contains(out, "fake-team-") {
		t.Fatal("real CLI usage/limit/privacy failed")
	}
	cliAssertArtifacts(t, filepath.Join(work, "relative-runs"), 2, 2)
	if _, err := os.Stat(filepath.Join(work, "preview-runs")); !os.IsNotExist(err) {
		t.Fatal("preview executable wrote results")
	}
	t.Run("signals", func(t *testing.T) { testCLIExecutableSignals(t, exe) })
	t.Run("closed-stdout", func(t *testing.T) { testCLIExecutableBrokenPipe(t, exe) })
}

func cliReadSummaries(t *testing.T, root string) []teamState {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(root, "team-*", "*", "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	var result []teamState
	for _, path := range paths {
		data, err := os.ReadFile(path)
		var s teamState
		if err != nil || json.Unmarshal(data, &s) != nil {
			t.Fatal("invalid subprocess summary", err)
		}
		result = append(result, s)
	}
	return result
}
