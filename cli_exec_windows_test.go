//go:build cli && windows

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// CTRL_BREAK is delivered as os.Interrupt by Go. A helper attaches only to the
// isolated test child's new console; it never signals the developer's console.
func TestCLIConsoleSignalHelper(t *testing.T) {
	if os.Getenv("TOKEN_CONSUME_TEST_CONSOLE_HELPER") != "1" {
		return
	}
	pid, err := strconv.Atoi(os.Getenv("TOKEN_CONSUME_TEST_CHILD_PID"))
	if err != nil || pid <= 0 {
		os.Exit(2)
	}
	dll := syscall.NewLazyDLL("kernel32.dll")
	dll.NewProc("FreeConsole").Call()
	ok, _, _ := dll.NewProc("AttachConsole").Call(uintptr(pid))
	if ok == 0 {
		os.Exit(3)
	}
	ok, _, _ = dll.NewProc("GenerateConsoleCtrlEvent").Call(1, uintptr(pid))
	if ok == 0 {
		os.Exit(4)
	}
	// Do not detach until Windows has dispatched the event asynchronously.
	time.Sleep(100 * time.Millisecond)
	os.Exit(0)
}

func testCLIExecutableBrokenPipe(t *testing.T, exe string) {
	t.Skip("SIGPIPE executable test is Linux/Unix-only; blocked-writer drain is tested on every OS")
}

func testCLIExecutableSignals(t *testing.T, exe string) {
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
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x10 | 0x200, HideWindow: true}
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
	helper := exec.Command(os.Args[0], "-test.run=^TestCLIConsoleSignalHelper$")
	helper.Env = append(os.Environ(), "TOKEN_CONSUME_TEST_CONSOLE_HELPER=1", "TOKEN_CONSUME_TEST_CHILD_PID="+strconv.Itoa(cmd.Process.Pid))
	if data, err := helper.CombinedOutput(); err != nil {
		t.Fatalf("console signal helper failed: %v %s", err, data)
	}
	select {
	case <-done:
		t.Fatal("interrupt cancelled an in-flight request")
	case <-time.After(200 * time.Millisecond):
	}
	release <- struct{}{}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("interrupt did not drain and exit")
	}
	if cmd.ProcessState.ExitCode() != 130 || requests.Load() != 1 || !strings.Contains(out.String(), "draining") {
		t.Fatalf("signal exit=%d requests=%d log=%s", cmd.ProcessState.ExitCode(), requests.Load(), out.String())
	}
	s := cliReadSummaries(t, runs)
	if len(s) != 1 || s[0].Stats.Completed != 1 || s[0].Stats.PromptTokens != 100 || s[0].Reason != stopPressed {
		t.Fatal("interrupt lost summary/usage")
	}
}
