//go:build cli || !windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
)

const cliHelp = `Token Consume CLI — independent Responses API workload teams

Usage:
  token-consume run     --config FILE [options]
  token-consume preview --config FILE [options]
  token-consume models  --config FILE [options]
  token-consume --help

Commands:
  run       Start immediately, without an interactive confirmation.
  preview   Compute context size and estimates locally; no network requests.
  models    GET /v1/models for every configured team; no generation requests.

Options (after the command):
  --config FILE       Required JSON settings file; never read an implicit file.
  --runs DIR          Results directory (default: ./runs).
  --workers N         Override concurrency, 1–64 workers PER TEAM.
  --no-auto-repeat    Override auto_repeat to false (recommended for a first run).
  --dry-run           With run, perform preview instead of starting a workload.
  --log-interval D    Progress interval, 1s–1h (default: 10s).
  --help, -h          Show this help.

Paths, including relative --config and --runs, resolve against the process
working directory, not the executable or config file directory. Preview/models
never create result directories. JSON fields use the existing runner settings;
unknown fields are rejected. Omitted settings use the shared runner defaults,
including auto_repeat=true, so use --no-auto-repeat for bounded operation.

Credentials: SOL_API_KEY, then XINGCHI_API_KEY, then api_keys/api_key in FILE.
Comma/newline-separated keys are supported; duplicates are removed. Every key
is an independent team with the full worker count and its own limits. There is
no key command-line flag: use an environment variable or a mode-0600 file to
avoid putting keys in shell history or process arguments. Preview needs no key.

SIGINT / Ctrl+C and SIGTERM stop NEW dispatch, then drain requests already in
flight until completion or request_timeout (10–900 seconds). Repeated signals
keep draining. Usage, responses, events and summary are saved per team/cycle at
RUNS/team-N/RUN-ID/. No failed request is automatically resent. Cached/reasoning
tokens are subsets of input/output and are never added twice.

Logs are timestamped plain lines on stdout, suitable for SSH, files and journald;
diagnostics go to stderr. Session totals include all auto-repeat cycles. Full
per-request details remain in events.jsonl. Exit codes:
  0   Completed / preview / models succeeded.
  1   Operational failure (including any failed/unknown-usage request or storage).
  2   Invalid arguments, config, or missing/invalid credentials; no generation.
  130 SIGINT drained successfully. 143 SIGTERM drained successfully.
Operational failures take precedence over signal exit codes.

Examples:
  ./token-consume preview --config ./config.json --workers 1 --no-auto-repeat
  ./token-consume models --config ./config.json
  ./token-consume run --config ./config.json --runs ./runs --workers 2 --no-auto-repeat
  ./token-consume run --config ./config.json --dry-run
  ./token-consume run --config /opt/token-consume/config.json --runs /var/lib/token-consume/runs
`

type cliOptions struct {
	command, settings, runs string
	workers                 int
	noRepeat, dryRun        bool
	interval                time.Duration
}

func parseCLI(args []string) (cliOptions, bool, error) {
	var o cliOptions
	if len(args) == 0 {
		return o, false, errors.New("choose run, preview or models; use --help for examples")
	}
	if args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return o, true, nil
	}
	o.command = args[0]
	if o.command != "run" && o.command != "preview" && o.command != "models" {
		return o, false, errors.New("unknown command; choose run, preview or models")
	}
	fs := flag.NewFlagSet("token-consume "+o.command, flag.ContinueOnError)
	// The flag package can echo invalid values, which might contain credentials.
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.settings, "config", "", "settings JSON")
	fs.StringVar(&o.runs, "runs", "runs", "results directory")
	fs.IntVar(&o.workers, "workers", 0, "workers per team")
	fs.BoolVar(&o.noRepeat, "no-auto-repeat", false, "disable auto-repeat")
	fs.BoolVar(&o.dryRun, "dry-run", false, "local preview")
	fs.DurationVar(&o.interval, "log-interval", 10*time.Second, "progress interval")
	if err := fs.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return o, true, nil
	} else if err != nil || fs.NArg() != 0 {
		return o, false, errors.New("invalid arguments; put options after the command and use --help for supported options")
	}
	if strings.TrimSpace(o.settings) == "" || strings.TrimSpace(o.runs) == "" {
		return o, false, errors.New("--config FILE is required and --runs must not be empty")
	}
	var workersSet bool
	fs.Visit(func(f *flag.Flag) { workersSet = workersSet || f.Name == "workers" })
	if workersSet && (o.workers < 1 || o.workers > 64) {
		return o, false, errors.New("--workers must be 1–64 for every team")
	}
	if o.interval < time.Second || o.interval > time.Hour {
		return o, false, errors.New("--log-interval must be between 1s and 1h")
	}
	if o.dryRun && o.command != "run" {
		return o, false, errors.New("--dry-run is an alias for preview when used with run")
	}
	if o.dryRun {
		o.command = "preview"
	}
	var err error
	o.settings, err = filepath.Abs(o.settings)
	if err == nil {
		o.runs, err = filepath.Abs(o.runs)
	}
	if err != nil {
		return o, false, errors.New("cannot resolve config/results paths against the working directory")
	}
	return o, false, nil
}

// Read only the explicitly named file; unlike the desktop edition a missing file
// must never silently fall back to the large default workload.
func loadCLIConfig(o cliOptions) (config, []string, error) {
	cfg := defaults()
	f, err := os.Open(o.settings)
	if err != nil {
		return cfg, nil, errors.New("cannot open --config file; check that it exists and is readable")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 128*1024+1))
	if err != nil || len(data) > 128*1024 {
		return cfg, nil, errors.New("cannot read config or file exceeds 128 KiB")
	}
	data = bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	if len(data) == 0 || data[0] != '{' {
		return cfg, nil, errors.New("config must be a JSON object")
	}
	var shape struct {
		config
		Key  string          `json:"api_key"`
		Keys json.RawMessage `json:"api_keys"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&shape) != nil || decoder.Decode(new(any)) != io.EOF {
		return cfg, nil, errors.New("invalid config JSON: check field names, types, and trailing content")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return cfg, nil, errors.New("invalid config JSON object")
	}
	for _, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return cfg, nil, errors.New("config fields must not be null; omit a field to use its default")
		}
	}
	// The strict decoder above rejects unknown fields. Merge into the shared
	// defaults here, but defer validation until after CLI overrides are applied.
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, nil, errors.New("invalid config JSON: check field names and types")
	}
	local, err := credentials(data)
	if err != nil {
		return cfg, nil, err
	}
	keys := effectiveKeys(nil, local)
	if err := validateKeys(keys); err != nil {
		return cfg, nil, err
	}
	if o.workers != 0 {
		cfg.Concurrency = o.workers
	}
	if o.noRepeat {
		cfg.AutoRepeat = false
	}
	if err := cfg.validate(); err != nil {
		return cfg, nil, err
	}
	if o.command == "run" && cfg.Model == "" {
		return cfg, nil, errors.New("model must not be empty for run")
	}
	if o.command != "preview" && len(keys) == 0 {
		return cfg, nil, errors.New("set SOL_API_KEY or XINGCHI_API_KEY, or api_keys/api_key in config")
	}
	return cfg, keys, nil
}

type cliLogger struct {
	out  io.Writer
	keys []string
	err  error
}

func (l *cliLogger) line(format string, args ...any) {
	message := redact(fmt.Sprintf(format, args...), l.keys)
	message = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, message)
	if !l.failed() {
		_, l.err = fmt.Fprintf(l.out, "%s %s\n", time.Now().Format(time.RFC3339), message)
	}
}

func (l *cliLogger) failed() bool {
	if l.err == nil {
		if output, ok := l.out.(interface{ Err() error }); ok {
			l.err = output.Err()
		}
	}
	return l.err != nil
}

func cliBrief(value string, keys []string) string {
	text := []rune(redact(value, keys))
	if len(text) > 240 {
		return string(text[:240]) + "... (see events.jsonl)"
	}
	return string(text)
}

func runCLI(args []string, out, errOut io.Writer, signals <-chan os.Signal) int {
	output, diagnostics := newCLIOutput(out), newCLIOutput(errOut)
	code := runCLICore(args, output, diagnostics, signals)
	if output.finish() != nil {
		fmt.Fprintln(diagnostics, "error: progress output failed or blocked; inspect saved team results")
		code = 1
	}
	if diagnostics.finish() != nil {
		code = 1
	}
	return code
}

func cliSignalCode(sig os.Signal) int {
	if sig == syscall.SIGTERM {
		return 143
	}
	return 130
}

func runCLICore(args []string, out, errOut io.Writer, signals <-chan os.Signal) int {
	o, help, err := parseCLI(args)
	if help {
		if _, err := fmt.Fprint(out, cliHelp); err != nil {
			return 1
		}
		return 0
	}
	if err != nil {
		fmt.Fprintln(errOut, "error:", err)
		return 2
	}
	cfg, keys, err := loadCLIConfig(o)
	if err != nil {
		// Shared config errors contain field names/ranges, never file contents.
		fmt.Fprintln(errOut, "error:", err)
		return 2
	}
	l := &cliLogger{out: out, keys: keys}
	select {
	case sig := <-signals:
		l.line("stopped before start; no requests dispatched")
		return cliSignalCode(sig)
	default:
	}
	if o.command == "preview" {
		// Do not emit config text or key labels. Preview is entirely local.
		l.line("preview config=%s runs=%s teams=%d workers_per_team=%d auto_repeat=%t model=%s request_timeout=%ds max_requests_per_cycle=%d max_minutes_per_cycle=%g",
			o.settings, o.runs, len(keys), cfg.Concurrency, cfg.AutoRepeat, cfg.Model, cfg.RequestTimeout, cfg.MaxRequests, cfg.MaxMinutes)
		p := previewConfig(cfg)
		l.line("context input_characters=%v input_tokens_estimate=%v output_cap=%d estimated_request_spend=%v; actual counters use provider usage",
			p["input_characters"], p["input_tokens_estimate"], cfg.OutputTokens, p["estimated_request_spend"])
		if l.failed() {
			return 1
		}
		return 0
	}
	if o.command == "models" {
		return cliModels(cfg, keys, l, signals)
	}
	return cliWorkload(o, cfg, keys, l, errOut, signals)
}

type cliModelsResult struct {
	models []string
	err    error
}

type cliModelsFetcher func(context.Context, config, string) ([]string, error)

func cliModels(cfg config, keys []string, l *cliLogger, signals <-chan os.Signal) int {
	return cliModelsWithFetcher(cfg, keys, l, signals, fetchModels)
}

func cliModelsWithFetcher(cfg config, keys []string, l *cliLogger, signals <-chan os.Signal, fetch cliModelsFetcher) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	failed := false
	pollSignal := func() os.Signal {
		select {
		case sig := <-signals:
			return sig
		default:
			return nil
		}
	}
	for i, key := range keys {
		if sig := pollSignal(); sig != nil {
			l.line("model lookup stopped; no generation requests")
			if failed || l.failed() {
				return 1
			}
			return cliSignalCode(sig)
		}
		resultCh := make(chan cliModelsResult, 1)
		go func() {
			models, err := fetch(ctx, cfg, key)
			resultCh <- cliModelsResult{models: models, err: err}
		}()
		var result cliModelsResult
		select {
		case result = <-resultCh:
			if sig := pollSignal(); sig != nil {
				cancel()
				if result.err != nil && !errors.Is(result.err, context.Canceled) {
					l.line("team=%d models error=%s", i+1, cliBrief(result.err.Error(), keys))
					failed = true
				}
				l.line("model lookup stopped; no generation requests")
				if failed || l.failed() {
					return 1
				}
				return cliSignalCode(sig)
			}
		case sig := <-signals:
			cancel() // A models lookup is safe to cancel; it is not generation.
			result = <-resultCh
			if result.err != nil && !errors.Is(result.err, context.Canceled) {
				l.line("team=%d models error=%s", i+1, cliBrief(result.err.Error(), keys))
				failed = true
			}
			l.line("model lookup stopped; no generation requests")
			if failed || l.failed() {
				return 1
			}
			return cliSignalCode(sig)
		}
		if result.err != nil {
			l.line("team=%d models error=%s", i+1, cliBrief(result.err.Error(), keys))
			failed = true
			continue
		}
		l.line("team=%d models=%d", i+1, len(result.models))
		for _, model := range result.models {
			l.line("team=%d model=%s", i+1, model)
		}
	}
	if sig := pollSignal(); sig != nil {
		l.line("model lookup stopped; no generation requests")
		if failed || l.failed() {
			return 1
		}
		return cliSignalCode(sig)
	}
	if failed || l.failed() {
		return 1
	}
	return 0
}

func cliTeamStatus(t teamState) string {
	if t.Running {
		if t.Stopping {
			return "draining"
		}
		return "running"
	}
	if cliTeamFailed(t) {
		return "failed"
	}
	return "finished"
}

func cliTeamFailed(t teamState) bool {
	return t.SessionStats.Failed > 0 || t.SessionStats.Unknown > 0 || t.LastError != "" ||
		(!t.Running && t.Reason != requestLimit && t.Reason != timeLimit && t.Reason != spendLimit && t.Reason != stopPressed)
}

func cliProgress(l *cliLogger, state dashboardState) {
	var total statistics
	for _, t := range state.Teams {
		s := t.SessionStats
		total.addUsage(s.Usage)
		total.Started += s.Started
		total.Completed += s.Completed
		total.Failed += s.Failed
		total.Unknown += s.Unknown
		total.Active += s.Active
		total.Spend += s.Spend
	}
	status := "finished"
	if state.Running {
		status = "running"
		if state.Stopping {
			status = "draining"
		}
	}
	l.line("total status=%s started=%d completed=%d failed=%d active=%d unknown_usage=%d input=%d output=%d tokens=%d cached=%d reasoning=%d estimated_spend=%g",
		status, total.Started, total.Completed, total.Failed, total.Active, total.Unknown, total.PromptTokens, total.CompletionTokens,
		total.PromptTokens+total.CompletionTokens, total.CachedTokens, total.ReasoningTokens, total.Spend)
	for _, t := range state.Teams {
		s := t.SessionStats
		l.line("team=%d cycle=%d status=%s started=%d completed=%d failed=%d active=%d oldest=%.0fs unknown_usage=%d input=%d output=%d tokens=%d reason=%s last_error=%s run_id=%s",
			t.Index+1, t.Cycle, cliTeamStatus(t), s.Started, s.Completed, s.Failed, s.Active, s.Oldest, s.Unknown,
			s.PromptTokens, s.CompletionTokens, s.PromptTokens+s.CompletionTokens, t.Reason, cliBrief(t.LastError, l.keys), t.ID)
	}
}

func cliWorkload(o cliOptions, cfg config, keys []string, l *cliLogger, errOut io.Writer, signals <-chan os.Signal) int {
	l.line("starting config=%s runs=%s teams=%d workers_per_team=%d auto_repeat=%t request_timeout=%ds max_requests_per_cycle=%d max_minutes_per_cycle=%g",
		o.settings, o.runs, len(keys), cfg.Concurrency, cfg.AutoRepeat, cfg.RequestTimeout, cfg.MaxRequests, cfg.MaxMinutes)
	if l.failed() {
		fmt.Fprintln(errOut, "error: cannot write progress log; no requests dispatched")
		return 1
	}
	r := &runner{local: cfg, root: o.runs, provide: callProvider}
	var startupSignal os.Signal
	state, err := r.startBeforeDispatch(cfg, keys, func() bool {
		select {
		case sig := <-signals:
			startupSignal = sig
			return false
		default:
			return true
		}
	})
	if err != nil {
		fmt.Fprintln(errOut, "error:", redact(err.Error(), keys))
		return 1
	}
	// Poll only for lifecycle changes; progress is emitted at the chosen interval.
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	progress := time.NewTicker(o.interval)
	defer progress.Stop()
	last := make(map[int]string)
	for _, t := range state.Teams {
		last[t.Index] = cliTeamStatus(t)
	}
	stopCode, logFailed := 0, false
	if startupSignal != nil {
		stopCode = cliSignalCode(startupSignal)
		l.line("signal=%s during startup; draining teams without dispatch", startupSignal)
	}
	cliProgress(l, state)
	for state.Running {
		if l.failed() && !logFailed {
			logFailed = true
			fmt.Fprintln(errOut, "error: cannot write progress log; draining before exit")
			state = r.stop()
		}
		select {
		case sig := <-signals:
			if stopCode == 0 {
				stopCode = cliSignalCode(sig)
				state = r.stop()
				l.line("signal=%s draining: new dispatch stopped; waiting for %d active requests to finish or time out (request_timeout=%ds)", sig, state.Stats.Active, cfg.RequestTimeout)
				cliProgress(l, state)
			}
		case <-progress.C:
			state = r.dashboard()
			cliProgress(l, state)
		case <-poll.C:
			state = r.dashboard()
			for _, t := range state.Teams {
				status := cliTeamStatus(t)
				if status != last[t.Index] {
					l.line("team=%d cycle=%d status=%s active=%d reason=%s last_error=%s", t.Index+1, t.Cycle, cliTeamStatus(t), t.Stats.Active, t.Reason, cliBrief(t.LastError, l.keys))
					last[t.Index] = status
				}
			}
		}
	}
	cliProgress(l, state)
	failed := logFailed || l.failed()
	for _, t := range state.Teams {
		failed = failed || cliTeamFailed(t)
	}
	code := stopCode
	if failed {
		code = 1
	}
	l.line("exit=%d results=%s (team-N/run-id/events.jsonl, response-NNNNNN.txt, summary.json)", code, o.runs)
	if l.failed() {
		return 1
	}
	return code
}

func main() {
	configureCLISignals()
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	code := runCLI(os.Args[1:], os.Stdout, os.Stderr, signals)
	signal.Stop(signals)
	os.Exit(code)
}
