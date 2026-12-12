//go:build cli && !windows

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func testCLIExecutableBrokenPipe(t *testing.T, exe string) {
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
	cmd := exec.Command(exe, "run", "--config", path, "--runs", runs, "--log-interval", "1s")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	defer func() {
		select {
		case <-done:
		default:
			_ = cmd.Process.Kill()
			<-done
		}
	}()
	select {
	case <-active:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not start")
	}
	_ = pipe.Close()
	select {
	case <-done:
		t.Fatal("closed stdout killed request before drain")
	case <-time.After(1300 * time.Millisecond):
	}
	release <- struct{}{}
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("closed stdout did not drain")
	}
	states := cliReadSummaries(t, runs)
	if cmd.ProcessState.ExitCode() != 1 || requests.Load() != 1 || len(states) != 1 || states[0].Stats.Completed != 1 || states[0].Stats.PromptTokens != 100 {
		t.Fatalf("broken pipe lost usage or exit status: exit=%d requests=%d", cmd.ProcessState.ExitCode(), requests.Load())
	}
}

func testCLIExecutableSignals(t *testing.T, exe string) {
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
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
			cmd := exec.Command(exe, "run", "--config", path, "--runs", runs, "--log-interval", "1s")
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { _ = cmd.Wait(); close(done) }()
			defer func() {
				select {
				case <-done:
				default:
					_ = cmd.Process.Kill()
					<-done
				}
			}()
			select {
			case <-active:
			case <-time.After(3 * time.Second):
				t.Fatal("request did not start")
			}
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
				t.Fatal("signal cancelled in-flight generation")
			case <-time.After(200 * time.Millisecond):
			}
			release <- struct{}{}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("signal did not drain and exit")
			}
			if cmd.ProcessState.ExitCode() != cliSignalCode(sig) || requests.Load() != 1 {
				t.Fatalf("signal exit=%d requests=%d log=%s", cmd.ProcessState.ExitCode(), requests.Load(), out.String())
			}
			s := cliReadSummaries(t, runs)
			if len(s) != 1 || s[0].Stats.Completed != 1 || s[0].Stats.PromptTokens != 100 || s[0].Reason != stopPressed {
				t.Fatal("signal lost summary/usage")
			}
		})
	}
}
