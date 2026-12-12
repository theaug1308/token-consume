//go:build cli || !windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func cliTestConfig(t *testing.T, values map[string]any) string {
	t.Helper()
	data, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func cliTestEnv(t *testing.T) {
	t.Helper()
	t.Setenv("SOL_API_KEY", "")
	t.Setenv("XINGCHI_API_KEY", "")
}

func TestCLIArgumentsAndValidation(t *testing.T) {
	cliTestEnv(t)
	for _, args := range [][]string{
		nil, {"bogus-secret-command"}, {"run"}, {"run", "--config", ""},
		{"run", "--config", "settings.json", "--workers", "0"},
		{"run", "--config", "settings.json", "--workers", "65"},
		{"run", "--config", "settings.json", "--workers", "private-invalid-value"},
		{"run", "--config", "settings.json", "--log-interval", "0s"},
		{"run", "--config", "settings.json", "--log-interval", "2h"},
		{"models", "--config", "settings.json", "--dry-run"},
		{"run", "--config", "settings.json", "unexpected-private-argument"},
	} {
		var out, errOut bytes.Buffer
		if code := runCLI(args, &out, &errOut, nil); code != 2 {
			t.Errorf("invalid arguments returned %d", code)
		}
		if strings.Contains(errOut.String(), "private") || strings.Contains(errOut.String(), "bogus-secret") {
			t.Fatal("flag diagnostic leaked argument text")
		}
	}
	for _, args := range [][]string{{"--help"}, {"run", "--help"}, {"models", "-h"}} {
		var out, errOut bytes.Buffer
		if code := runCLI(args, &out, &errOut, nil); code != 0 || !strings.Contains(out.String(), "working directory") || !strings.Contains(out.String(), "SIGTERM") {
			t.Fatalf("help code/content: %d", code)
		}
	}
	for _, raw := range []string{
		`null`, `[]`, `{"workers":2}`, `{"concurrency":"private-value"}`,
		`{"auto_repeat":null}`, `{"max_requests":null}`, `{"api_keys":null}`,
		`{"api_keys":{"private-key":true}}`, `{"concurrency":65}`, `{} {}`,
	} {
		path := filepath.Join(t.TempDir(), "invalid.json")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		var out, errOut bytes.Buffer
		if code := runCLI([]string{"preview", "--config", path}, &out, &errOut, nil); code != 2 || strings.Contains(errOut.String(), "private-") {
			t.Fatalf("invalid config code/privacy: %d", code)
		}
	}
	for _, values := range []map[string]any{{}, {"model": "", "api_key": "fake"}} {
		var out, errOut bytes.Buffer
		if code := runCLI([]string{"run", "--config", cliTestConfig(t, values)}, &out, &errOut, nil); code != 2 {
			t.Fatal("missing key or model must fail before start", code)
		}
	}
	var out, errOut bytes.Buffer
	if code := runCLI([]string{"run", "--config", filepath.Join(t.TempDir(), "missing.json")}, &out, &errOut, nil); code != 2 {
		t.Fatal("missing file silently used defaults")
	}
}

func TestCLIConfigAndCredentialPrecedence(t *testing.T) {
	cliTestEnv(t)
	path := cliTestConfig(t, map[string]any{"api_keys": []string{"local-a", "local-a", "local-b"}, "concurrency": 3, "auto_repeat": true})
	o, _, err := parseCLI([]string{"run", "--config", path, "--workers", "2", "--no-auto-repeat"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sol, xingchi string
		want         []string
	}{
		{"", "", []string{"local-a", "local-b"}},
		{"", "xing-a\nxing-b", []string{"xing-a", "xing-b"}},
		{"sol-a,sol-a\nsol-b", "xing-a", []string{"sol-a", "sol-b"}},
	} {
		t.Setenv("SOL_API_KEY", tc.sol)
		t.Setenv("XINGCHI_API_KEY", tc.xingchi)
		cfg, keys, err := loadCLIConfig(o)
		if err != nil || strings.Join(keys, ",") != strings.Join(tc.want, ",") || cfg.Concurrency != 2 || cfg.AutoRepeat || cfg.InputTokens != defaults().InputTokens {
			t.Fatalf("override/precedence mismatch: config workers=%d repeat=%t err=%v", cfg.Concurrency, cfg.AutoRepeat, err)
		}
	}
	// Direct credentials remain the shared UI contract, even though CLI omits a key flag.
	if keys := effectiveKeys([]string{"entered"}, []string{"local"}); len(keys) != 1 || keys[0] != "entered" {
		t.Fatal("direct credential precedence changed")
	}
	t.Setenv("SOL_API_KEY", "contains space")
	if _, _, err := loadCLIConfig(o); err == nil {
		t.Fatal("invalid effective key accepted")
	}
	rel, _, err := parseCLI([]string{"preview", "--config", "config.json", "--runs", "output"})
	cwd, _ := os.Getwd()
	if err != nil || rel.settings != filepath.Join(cwd, "config.json") || rel.runs != filepath.Join(cwd, "output") {
		t.Fatal("relative paths must use working directory")
	}
}

func TestCLIWorkerOverrideIsAppliedBeforeValidation(t *testing.T) {
	cliTestEnv(t)
	path := cliTestConfig(t, map[string]any{"api_key": "fake-key", "concurrency": 0, "max_requests": 1})
	o, _, err := parseCLI([]string{"preview", "--config", path, "--workers", "2"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := loadCLIConfig(o)
	if err != nil || cfg.Concurrency != 2 {
		t.Fatalf("worker override did not replace invalid config value: concurrency=%d err=%v", cfg.Concurrency, err)
	}
	o, _, err = parseCLI([]string{"preview", "--config", path})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadCLIConfig(o); err == nil {
		t.Fatal("invalid config concurrency should fail without an override")
	}
}

func TestCLIPreviewAndModelsNoGeneration(t *testing.T) {
	cliTestEnv(t)
	var modelsCalls, generation atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" && r.Method == "GET" {
			modelsCalls.Add(1)
			if r.Header.Get("Authorization") == "Bearer fake-b" {
				http.Error(w, `{"error":{"message":"bad fake-b Bearer fake-a","code":"invalid_api_key"}}`, 401)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"mock-b"},{"id":"mock-a"},{"id":"mock-a"}]}`)
			return
		}
		generation.Add(1)
		http.Error(w, "generation forbidden", 500)
	}))
	defer srv.Close()
	runs := filepath.Join(t.TempDir(), "untouched")
	path := cliTestConfig(t, map[string]any{"base_url": srv.URL + "/v1/chat/completions", "api_keys": []string{"fake-a", "fake-b"}, "input_tokens": 256})
	for _, args := range [][]string{{"preview", "--config", path, "--runs", runs}, {"run", "--config", path, "--dry-run", "--runs", runs}} {
		var out, errOut bytes.Buffer
		if code := runCLI(args, &out, &errOut, nil); code != 0 || !strings.Contains(out.String(), "input_tokens_estimate=256") {
			t.Fatalf("preview failed: %d %s", code, errOut.String())
		}
	}
	if modelsCalls.Load() != 0 || generation.Load() != 0 {
		t.Fatal("preview performed network IO")
	}
	var out, errOut bytes.Buffer
	if code := runCLI([]string{"models", "--config", path, "--runs", runs}, &out, &errOut, nil); code != 1 {
		t.Fatal("one refusing team must fail models command", code)
	}
	if modelsCalls.Load() != 2 || generation.Load() != 0 || !strings.Contains(out.String(), "model=mock-a") || strings.Contains(out.String(), "fake-a") || strings.Contains(out.String(), "fake-b") {
		t.Fatal("models request/privacy contract")
	}
	if _, err := os.Stat(runs); !os.IsNotExist(err) {
		t.Fatal("preview/models created run results")
	}
}

func TestCLIModelsSignalExitPreservesConcurrentProviderError(t *testing.T) {
	signals := make(chan os.Signal, 1)
	started := make(chan struct{})
	fetch := func(ctx context.Context, _ config, _ string) ([]string, error) {
		close(started)
		<-ctx.Done()
		return nil, fmt.Errorf("fixture HTTP 503")
	}
	var out bytes.Buffer
	l := &cliLogger{out: &out, keys: []string{"fake-key"}}
	done := make(chan int, 1)
	go func() { done <- cliModelsWithFetcher(defaults(), []string{"fake-key"}, l, signals, fetch) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("models lookup did not start")
	}
	signals <- syscall.SIGTERM
	select {
	case code := <-done:
		if code != 1 || !strings.Contains(out.String(), "fixture HTTP 503") {
			t.Fatalf("concurrent provider error was masked: exit=%d log=%s", code, out.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("models lookup did not cancel")
	}
}

func TestCLIModelsSignalAfterFinalSuccessReturnsSignalCode(t *testing.T) {
	signals := make(chan os.Signal, 1)
	started, release := make(chan struct{}), make(chan struct{})
	fetch := func(context.Context, config, string) ([]string, error) {
		close(started)
		<-release
		return []string{"fixture-model"}, nil
	}
	var out bytes.Buffer
	l := &cliLogger{out: &out}
	done := make(chan int, 1)
	go func() { done <- cliModelsWithFetcher(defaults(), []string{"fake-key"}, l, signals, fetch) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("models lookup did not start")
	}
	signals <- syscall.SIGINT
	close(release)
	select {
	case code := <-done:
		if code != 130 || !strings.Contains(out.String(), "model lookup stopped") {
			t.Fatalf("final lookup hid a signal: exit=%d log=%s", code, out.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("models command did not finish")
	}
}

func cliFixtureResponse(w http.ResponseWriter) {
	cliFixtureResponseWithText(w, "READY. fixture-output")
}

func cliFixtureResponseWithText(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	delta, _ := json.Marshal(text)
	fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%s}\n\n", delta)
	fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"response-fixture\",\"status\":\"completed\",\"usage\":{\"input_tokens\":100,\"output_tokens\":10,\"input_tokens_details\":{\"cached_tokens\":40},\"output_tokens_details\":{\"reasoning_tokens\":3}}}}\n\n")
}

func TestCLIMultiTeamWorkersDrainAndSavedUsage(t *testing.T) {
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			cliTestEnv(t)
			started := make(chan string, 8)
			release := make(chan struct{})
			var generation atomic.Int64
			var cancelled atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				generation.Add(1)
				started <- r.Header.Get("Authorization")
				select {
				case <-release:
				case <-r.Context().Done():
					cancelled.Store(true)
					return
				}
				cliFixtureResponseWithText(w, "READY. fake-team-one fake-team-two")
			}))
			defer srv.Close()
			var once sync.Once
			free := func() { once.Do(func() { close(release) }) }
			defer free()
			path := cliTestConfig(t, map[string]any{"base_url": srv.URL, "model": "mock", "api_keys": []string{"fake-team-one", "fake-team-two"}, "concurrency": 2, "input_tokens": 256, "max_requests": 20, "request_timeout": 10, "auto_repeat": true})
			runs := t.TempDir()
			var out, errOut bytes.Buffer
			signals := make(chan os.Signal, 4)
			done := make(chan int, 1)
			go func() {
				done <- runCLI([]string{"run", "--config", path, "--runs", runs, "--log-interval", "1s"}, &out, &errOut, signals)
			}()
			counts := map[string]int{}
			for i := 0; i < 4; i++ {
				select {
				case key := <-started:
					counts[key]++
				case <-time.After(3 * time.Second):
					t.Fatal("all workers of every team were not dispatched")
				}
			}
			if counts["Bearer fake-team-one"] != 2 || counts["Bearer fake-team-two"] != 2 {
				t.Fatal("workers were divided across keys")
			}
			signals <- sig
			signals <- sig // repeated stop must keep draining
			select {
			case code := <-done:
				t.Fatalf("exited before in-flight requests finished: %d", code)
			case <-time.After(200 * time.Millisecond):
			}
			free()
			select {
			case code := <-done:
				if code != cliSignalCode(sig) {
					t.Fatalf("signal exit code %d; stderr=%s", code, errOut.String())
				}
			case <-time.After(3 * time.Second):
				t.Fatal("did not drain")
			}
			if generation.Load() != 4 || cancelled.Load() || !strings.Contains(out.String(), "draining") || !strings.Contains(out.String(), "tokens=440 cached=160 reasoning=12") {
				t.Fatal("drain dispatch/usage/log contract failed")
			}
			cliAssertArtifacts(t, runs, 2, 4)
			for _, key := range []string{"fake-team-one", "fake-team-two"} {
				if strings.Contains(out.String()+errOut.String(), key) {
					t.Fatal("key in logs")
				}
			}
		})
	}
}

func cliAssertArtifacts(t *testing.T, runs string, teams int, completed int64) {
	t.Helper()
	summaries, err := filepath.Glob(filepath.Join(runs, "team-*", "*", "summary.json"))
	if err != nil || len(summaries) != teams {
		t.Fatal("wrong number of team summaries", len(summaries), err)
	}
	var total statistics
	for _, path := range summaries {
		data, err := os.ReadFile(path)
		var s teamState
		if err != nil || json.Unmarshal(data, &s) != nil || s.Running || s.Stopping || s.Stats.Active != 0 || s.SessionStats.Active != 0 {
			t.Fatal("invalid saved summary")
		}
		total.addUsage(s.Stats.Usage)
		total.Completed += s.Stats.Completed
		if s.Stats.Completed != s.SessionStats.Completed || s.SessionStats.PromptTokens != s.Stats.PromptTokens || s.Cycle != 1 {
			t.Fatal("single cycle session stats mismatch")
		}
		if err := filepath.WalkDir(filepath.Dir(path), func(name string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			data, err := os.ReadFile(name)
			if err == nil && (bytes.Contains(data, []byte("fake-team-one")) || bytes.Contains(data, []byte("fake-team-two"))) {
				t.Error("key leaked in artifact")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		events, err := os.ReadFile(filepath.Join(filepath.Dir(path), "events.jsonl"))
		if err != nil || !bytes.Contains(events, []byte(`"event":"request"`)) {
			t.Fatal("missing request events")
		}
	}
	if total.Completed != completed || total.PromptTokens != completed*100 || total.CompletionTokens != completed*10 || total.CachedTokens != completed*40 || total.ReasoningTokens != completed*3 {
		t.Fatalf("provider usage was not saved exactly: %+v", total)
	}
}

func TestCLITeamFailureIsolation(t *testing.T) {
	cliTestEnv(t)
	var bad, good atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer fake-team-one" {
			bad.Add(1)
			http.Error(w, `{"error":{"code":"invalid_api_key","message":"refused fake-team-one"}}`, 401)
			return
		}
		good.Add(1)
		cliFixtureResponse(w)
	}))
	defer srv.Close()
	path := cliTestConfig(t, map[string]any{"base_url": srv.URL, "model": "mock", "api_keys": []string{"fake-team-one", "fake-team-two"}, "concurrency": 1, "input_tokens": 256, "max_requests": 2, "auto_repeat": false})
	var out, errOut bytes.Buffer
	runs := t.TempDir()
	code := runCLI([]string{"run", "--config", path, "--runs", runs}, &out, &errOut, nil)
	if code != 1 || bad.Load() != 1 || good.Load() != 2 || !strings.Contains(out.String(), "failed=1") || strings.Contains(out.String()+errOut.String(), "fake-team-one") {
		t.Fatalf("team failure isolation code=%d bad=%d good=%d", code, bad.Load(), good.Load())
	}
	cliAssertArtifacts(t, runs, 2, 2)
}

func TestCLIModelsSignalAfterTeamFailure(t *testing.T) {
	cliTestEnv(t)
	active := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer fake-team-one" {
			http.Error(w, `{"error":{"code":"invalid_api_key","message":"refused"}}`, 401)
			return
		}
		active <- struct{}{}
		<-r.Context().Done()
	}))
	defer srv.Close()
	path := cliTestConfig(t, map[string]any{"base_url": srv.URL, "api_keys": []string{"fake-team-one", "fake-team-two"}})
	signals := make(chan os.Signal, 1)
	var out, errOut bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- runCLI([]string{"models", "--config", path}, &out, &errOut, signals) }()
	select {
	case <-active:
	case <-time.After(3 * time.Second):
		t.Fatal("second team models lookup did not start")
	}
	signals <- syscall.SIGTERM
	select {
	case code := <-done:
		if code != 1 {
			t.Fatal("operational error must take precedence over signal", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("models lookup did not cancel")
	}
}

func TestCLIStartupStorageFailureNoGeneration(t *testing.T) {
	cliTestEnv(t)
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1) }))
	defer srv.Close()
	path := cliTestConfig(t, map[string]any{"base_url": srv.URL, "api_key": "fake", "auto_repeat": false})
	runs := filepath.Join(t.TempDir(), "regular-file")
	if err := os.WriteFile(runs, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := runCLI([]string{"run", "--config", path, "--runs", runs}, &out, &errOut, nil); code != 1 || requests.Load() != 0 {
		t.Fatal("storage failure sent generation", code)
	}
}
