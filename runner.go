package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	requestLimit   = "Request limit reached."
	timeLimit      = "Time limit reached; waiting for in-flight requests to finish."
	spendLimit     = "Estimated spend target reached."
	stopPressed    = "Stop pressed; waiting for in-flight requests to finish so usage is recorded."
	storageFailure = "Stopped because local results could not be written; usage already received is kept in memory."
)

const maxLogs = 100

type statistics struct {
	Usage
	Started    int64   `json:"requests_started"`
	Completed  int64   `json:"requests_completed"`
	Failed     int64   `json:"requests_failed"`
	Active     int     `json:"active_requests"`
	Unknown    int64   `json:"unknown_usage_requests"`
	Spend      float64 `json:"estimated_spend"`
	CycleSpend float64 `json:"cycle_estimated_spend"`
	Initial    float64 `json:"initial_spend"`
	Target     float64 `json:"target_spend"`
	Progress   float64 `json:"progress"`
	Elapsed    float64 `json:"elapsed_seconds"`
	Oldest     float64 `json:"active_oldest_seconds"`
	RPM        float64 `json:"requests_per_minute"`
	TPS        float64 `json:"tokens_per_second"`
}

type logEntry struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
}

type runState struct {
	Running   bool       `json:"running"`
	Stopping  bool       `json:"stopping"`
	ID        string     `json:"run_id"`
	Started   *time.Time `json:"started_at"`
	Stopped   *time.Time `json:"stopped_at"`
	Reason    string     `json:"stop_reason"`
	Config    config     `json:"config"`
	Stats     statistics `json:"stats"`
	Logs      []logEntry `json:"logs"`
	LastError string     `json:"last_error"`
	Preview   string     `json:"output_preview"`
}

type teamState struct {
	runState
	Index        int        `json:"team_index"`
	Name         string     `json:"team_name"`
	KeyLabel     string     `json:"key_label"`
	Cycle        int        `json:"cycle"`
	SessionStats statistics `json:"session_stats"`
}

type dashboardState struct {
	runState
	Teams []teamState `json:"teams"`
}

type team struct {
	teamState
	key, root, dir string
	dispatch       []time.Time
	inFlight       map[int64]time.Time
	cooldown       time.Time
	reserved       float64
	estimate       float64
	errorStreak    int
	userStop       bool
	sessionStarted time.Time
	storeOK        bool
}

type runner struct {
	mu             sync.Mutex
	local          config
	root           string
	teams          []*team
	keys           []string
	sessionStarted time.Time
	closing        bool
	provide        func(context.Context, config, string, string) (responseResult, error)
}

func (r *runner) dashboard() dashboardState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stateLocked()
}

func timePtr(t time.Time) *time.Time { return &t }

func (t *team) snapshot(now time.Time) teamState {
	s := t.teamState
	s.Logs = slices.Clone(s.Logs)
	end := now
	if s.Stopped != nil {
		end = *s.Stopped
	}
	s.Stats.Elapsed = end.Sub(*s.Started).Seconds()
	s.Stats.Active = len(t.inFlight)
	for _, started := range t.inFlight {
		s.Stats.Oldest = max(s.Stats.Oldest, now.Sub(started).Seconds())
	}
	s.Stats.finish(s.Config)
	s.SessionStats.Active = s.Stats.Active
	s.SessionStats.Oldest = s.Stats.Oldest
	s.SessionStats.Elapsed = end.Sub(t.sessionStarted).Seconds()
	s.SessionStats.Spend = s.Stats.Spend
	s.SessionStats.finish(s.Config)
	return s
}

func (s *statistics) finish(c config) {
	s.Initial, s.Target = c.InitialSpend, c.TargetSpend
	if s.Target > 0 {
		s.Progress = min(1, (s.Initial+s.Spend)/s.Target)
	}
	if s.Elapsed > 0 {
		s.RPM = float64(s.Completed) * 60 / s.Elapsed
		s.TPS = float64(s.PromptTokens+s.CompletionTokens) / s.Elapsed
	}
}

func providerFailureMayHaveUnknownUsage(failure *providerError) bool {
	if failure == nil {
		return true
	}
	code := strings.ToLower(failure.Code)
	switch code {
	case "model_not_found", "invalid_api_key", "authentication_error", "permission_denied",
		"invalid_prompt", "invalid_request", "invalid_request_error", "context_length_exceeded",
		"invalid_parameter", "missing_required_parameter", "unsupported_parameter", "invalid_value", "unsupported_value":
		return false
	}
	if strings.Contains(code, "billing") || strings.Contains(code, "insufficient") {
		return false
	}
	if failure.isUpstreamRoutingLoop() || code == "upstream_error" || code == "too_many_requests" || (strings.Contains(code, "rate") && strings.Contains(code, "limit")) {
		return true
	}
	switch failure.Status {
	case 400, 401, 402, 403, 404, 405, 413, 422:
		return false
	default:
		return true
	}
}

func (s *statistics) addUsage(u Usage) {
	s.PromptTokens += u.PromptTokens
	s.CompletionTokens += u.CompletionTokens
	s.ReasoningTokens += u.ReasoningTokens
	s.CachedTokens += u.CachedTokens
}

func (r *runner) stateLocked() dashboardState {
	dash := dashboardState{runState: runState{Config: r.publicConfig(r.local), Reason: "Not run yet", Logs: []logEntry{}}, Teams: []teamState{}}
	if len(r.teams) == 0 {
		dash.Stats.finish(dash.Config)
		return dash
	}
	dash.Started, dash.ID, dash.Config = timePtr(r.sessionStarted), r.teams[0].ID, r.publicConfig(r.teams[0].Config)
	now := time.Now()
	allDraining := true
	for _, team := range r.teams {
		t := team.snapshot(now)
		t.Config = r.publicConfig(t.Config)
		dash.Teams = append(dash.Teams, t)
		dash.Running = dash.Running || t.Running
		allDraining = allDraining && (!t.Running || t.Stopping)
		if t.Stopped != nil && (dash.Stopped == nil || t.Stopped.After(*dash.Stopped)) {
			dash.Stopped = t.Stopped
		}
		if dash.LastError == "" {
			dash.LastError = t.LastError
		}
		if dash.Preview == "" {
			dash.Preview = t.Preview
		}
		dash.Logs = append(dash.Logs, t.Logs...)
		dash.Stats.addUsage(t.Stats.Usage)
		dash.Stats.Started += t.Stats.Started
		dash.Stats.Completed += t.Stats.Completed
		dash.Stats.Failed += t.Stats.Failed
		dash.Stats.Unknown += t.Stats.Unknown
		dash.Stats.Active += t.Stats.Active
		dash.Stats.Spend += t.Stats.Spend
		dash.Stats.CycleSpend += t.Stats.CycleSpend
		dash.Stats.Elapsed = max(dash.Stats.Elapsed, t.Stats.Elapsed)
		dash.Stats.Oldest = max(dash.Stats.Oldest, t.Stats.Oldest)
	}
	dash.Reason = r.teams[0].Reason
	if dash.Running {
		dash.Stopped, dash.Reason = nil, "Running"
	}
	dash.Stopping = dash.Running && allDraining
	dash.Stats.finish(dash.Config)
	slices.SortStableFunc(dash.Logs, func(a, b logEntry) int { return a.Time.Compare(b.Time) })
	dash.Logs = dash.Logs[max(0, len(dash.Logs)-maxLogs):]
	return dash
}

func (t *team) openCycle(now time.Time) error {
	if err := os.MkdirAll(t.root, 0700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(t.root, now.Format("20060102-150405")+"-")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), nil, 0600); err != nil {
		return err
	}
	t.dir, t.ID = dir, filepath.Base(dir)
	t.Cycle++
	if t.sessionStarted.IsZero() {
		t.sessionStarted = now
	}
	t.Started, t.Stopped = timePtr(now), nil
	t.Reason, t.LastError, t.Preview = "Running", "", ""
	t.Running, t.Stopping, t.storeOK = true, false, true
	t.Stats = statistics{Spend: t.Stats.Spend}
	t.inFlight = make(map[int64]time.Time)
	return nil
}

func (r *runner) start(c config, keys []string) (dashboardState, error) {
	return r.startBeforeDispatch(c, keys, nil)
}

// startBeforeDispatch runs allowDispatch while holding the runner lock, after
// preparing all teams and before any worker can claim a request. A false result
// marks every team stopped so run() still writes the usual summaries.
func (r *runner) startBeforeDispatch(c config, keys []string, allowDispatch func() bool) (dashboardState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closing {
		return dashboardState{}, errors.New("the application is closing")
	}
	for _, t := range r.teams {
		if t.Running {
			return dashboardState{}, errors.New("teams are still running or draining")
		}
	}
	now := time.Now()
	var pending []*team
	for i, key := range keys {
		label := "••••"
		if len(key) > 4 {
			label += key[len(key)-4:]
		}
		t := &team{
			key: key, root: filepath.Join(r.root, fmt.Sprintf("team-%d", i+1)),
			teamState: teamState{runState: runState{Config: c, Logs: []logEntry{}}, Index: i, Name: fmt.Sprintf("Team %d", i+1), KeyLabel: label},
			estimate:  requestCost(c, Usage{PromptTokens: int64(c.InputTokens), CompletionTokens: int64(c.OutputTokens)}),
		}
		if err := t.openCycle(now); err != nil {
			return dashboardState{}, errors.New("cannot create results directory; no requests have been sent")
		}
		pending = append(pending, t)
	}
	r.teams, r.keys, r.sessionStarted = pending, slices.Clone(keys), now
	if allowDispatch != nil && !allowDispatch() {
		for _, t := range pending {
			t.userStop = true
			r.halt(t, stopPressed)
		}
	}
	for _, t := range pending {
		r.log(t, "info", fmt.Sprintf("%d workers · %s", c.Concurrency, c.Model))
		go r.run(t)
	}
	return r.stateLocked(), nil
}

func (r *runner) stop() dashboardState {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.teams {
		if t.Running {
			t.userStop = true
			r.halt(t, stopPressed)
		}
	}
	return r.stateLocked()
}

func (r *runner) closeIdle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.teams {
		if t.Running {
			return false
		}
	}
	r.closing = true
	return true
}

var bearer = regexp.MustCompile(`(?i)Bearer\s+[^\s"<>]+`)

func redact(value string, keys []string) string {
	if len(keys) > 0 {
		ordered := slices.Clone(keys)
		slices.SortFunc(ordered, func(a, b string) int {
			if len(a) != len(b) {
				return len(b) - len(a)
			}
			return strings.Compare(a, b)
		})
		pairs := make([]string, 0, 2*len(ordered))
		for _, key := range ordered {
			if key != "" {
				pairs = append(pairs, key, "[REDACTED]")
			}
		}
		if len(pairs) > 0 {
			value = strings.NewReplacer(pairs...).Replace(value)
		}
	}
	return bearer.ReplaceAllString(value, "Bearer [REDACTED]")
}

func (r *runner) publicConfig(c config) config {
	c = c.public()
	c.BaseURL = redact(c.BaseURL, r.keys)
	c.Model = redact(c.Model, r.keys)
	c.UserAgent = redact(c.UserAgent, r.keys)
	c.InputStrategy = redact(c.InputStrategy, r.keys)
	c.Task = redact(c.Task, r.keys)
	c.ReasoningEffort = redact(c.ReasoningEffort, r.keys)
	return c
}

func (r *runner) log(t *team, level, message string) {
	entry := logEntry{Time: time.Now(), Level: level, Message: t.Name + " · " + redact(message, r.keys)}
	t.Logs = append(t.Logs, entry)
	t.Logs = t.Logs[max(0, len(t.Logs)-maxLogs):]
	r.writeEvent(t, entry)
}

func (r *runner) writeEvent(t *team, event any) {
	if !t.storeOK {
		return
	}
	b, err := json.Marshal(event)
	if err == nil {
		var f *os.File
		f, err = os.OpenFile(filepath.Join(t.dir, "events.jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
		if err == nil {
			_, err = f.Write(append(b, '\n'))
			closeErr := f.Close()
			if err == nil {
				err = closeErr
			}
		}
	}
	if err != nil {
		r.storageError(t)
	}
}

func (r *runner) storageError(t *team) {
	t.storeOK, t.Stopping = false, true
	t.Reason, t.LastError = storageFailure, storageFailure
	t.Logs = append(t.Logs, logEntry{time.Now(), "error", storageFailure})
}

func (r *runner) halt(t *team, reason string) {
	if !t.Stopping || t.Reason == timeLimit {
		t.Stopping, t.Reason = true, reason
		r.log(t, "info", reason)
	}
}

func (r *runner) run(t *team) {
	for {
		var workers sync.WaitGroup
		for i := 0; i < t.Config.Concurrency; i++ {
			workers.Add(1)
			go func() {
				defer workers.Done()
				r.worker(t)
			}()
		}
		workers.Wait()
		if !r.finishCycle(t) {
			return
		}
	}
}

func (r *runner) finishCycle(t *team) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	t.Stopped = timePtr(now)
	if t.Reason == "Running" {
		t.Reason = requestLimit
	}
	r.log(t, "info", "Cycle finished · "+t.Reason)
	if t.storeOK {
		s := t.snapshot(now)
		s.Config = r.publicConfig(s.Config)
		s.Running, s.Stopping = false, false
		b, err := json.MarshalIndent(s, "", "  ")
		if err != nil || os.WriteFile(filepath.Join(t.dir, "summary.json"), b, 0600) != nil {
			r.storageError(t)
		}
	}
	if t.storeOK && !t.userStop && t.Config.AutoRepeat && (t.Reason == requestLimit || t.Reason == timeLimit) {
		if err := t.openCycle(now); err == nil {
			r.log(t, "info", "Auto-repeat · "+t.ID)
			return true
		}
		r.storageError(t)
	}
	t.Running, t.Stopping, t.key = false, false, ""
	return false
}

func (r *runner) claim(t *team) (int64, time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cfg := t.Config
	now := time.Now()
	if t.Stopping || t.Stats.Started >= int64(cfg.MaxRequests) {
		return 0, 0
	}
	if now.Sub(*t.Started).Minutes() >= cfg.MaxMinutes {
		r.halt(t, timeLimit)
		return 0, 0
	}
	spent := cfg.InitialSpend + t.Stats.Spend
	if cfg.StopOnTarget && spent >= cfg.TargetSpend {
		r.halt(t, spendLimit)
		return 0, 0
	}
	for len(t.dispatch) > 0 && now.Sub(t.dispatch[0]) >= time.Minute {
		t.dispatch = t.dispatch[1:]
	}
	if now.Before(t.cooldown) || len(t.dispatch) >= cfg.RPMLimit ||
		(cfg.StopOnTarget && len(t.inFlight) > 0 && spent+t.reserved+t.estimate >= cfg.TargetSpend) {
		return 0, 150 * time.Millisecond
	}
	t.Stats.Started++
	t.SessionStats.Started++
	seq := t.Stats.Started
	t.dispatch = append(t.dispatch, now)
	t.inFlight[seq] = now
	t.reserved += t.estimate
	return seq, 0
}

func (r *runner) worker(t *team) {
	for {
		seq, delay := r.claim(t)
		if delay != 0 {
			time.Sleep(delay)
			continue
		}
		if seq == 0 {
			return
		}
		res, err := r.provide(context.Background(), t.Config, t.key, inputText(t.Config, seq, t.ID))
		r.complete(t, seq, res, err)
	}
}

func (r *runner) complete(t *team, seq int64, res responseResult, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	elapsed := time.Since(t.inFlight[seq])
	delete(t.inFlight, seq)
	t.reserved = max(0, t.reserved-t.estimate)
	var failure *providerError
	errors.As(err, &failure)
	var cost any
	if res.Usage != nil {
		t.Stats.addUsage(*res.Usage)
		t.SessionStats.addUsage(*res.Usage)
		amount := requestCost(t.Config, *res.Usage)
		t.Stats.Spend += amount
		t.Stats.CycleSpend += amount
		cost = amount
	} else if err == nil || failure == nil || providerFailureMayHaveUnknownUsage(failure) {
		t.Stats.Unknown++
		t.SessionStats.Unknown++
	}
	if res.Text != "" {
		safe := redact(res.Text, r.keys)
		t.Preview = strings.ToValidUTF8(safe[max(0, len(safe)-3000):], "")
		if t.storeOK && os.WriteFile(filepath.Join(t.dir, fmt.Sprintf("response-%06d.txt", seq)), []byte(safe), 0600) != nil {
			r.storageError(t)
		}
	}
	var message, code string
	if err != nil {
		t.Stats.Failed++
		t.SessionStats.Failed++
		t.errorStreak++
		message = redact(err.Error(), r.keys)
		t.LastError = message
		r.log(t, "error", fmt.Sprintf("#%d · %s", seq, message))
		if failure != nil {
			code = redact(failure.Code, r.keys)
		}
		r.handleError(t, failure, message)
	} else {
		t.Stats.Completed++
		t.SessionStats.Completed++
		t.errorStreak = 0
		r.log(t, "info", fmt.Sprintf("#%d · %s · %.1fs", seq, res.Status, elapsed.Seconds()))
	}
	r.writeEvent(t, map[string]any{
		"time": time.Now(), "event": "request", "sequence": seq, "response_id": redact(res.ID, r.keys),
		"status": redact(res.Status, r.keys), "usage": res.Usage, "estimated_spend": cost,
		"elapsed_seconds": elapsed.Seconds(), "error": message, "error_code": code,
	})
	if t.Config.StopOnTarget && t.Config.InitialSpend+t.Stats.Spend >= t.Config.TargetSpend {
		r.halt(t, spendLimit)
	}
}

func (r *runner) handleError(t *team, failure *providerError, message string) {
	var code string
	var status int
	var retry time.Duration
	if failure != nil {
		code, status, retry = strings.ToLower(failure.Code), failure.Status, failure.RetryAfter
	}
	switch {
	case code == "model_not_found":
		r.halt(t, "model_not_found: check which models are available for this key.")
	case strings.Contains(code, "billing"), strings.Contains(code, "insufficient"), strings.Contains(strings.ToLower(message), "insufficient"):
		r.halt(t, "Group balance/billing error.")
	case status == 401 || status == 403 || code == "invalid_api_key" || code == "authentication_error" || code == "permission_denied":
		r.halt(t, "Gateway refused the request. Check the API key and permissions.")
	case code == "invalid_prompt" || code == "invalid_request" || code == "invalid_request_error" ||
		code == "context_length_exceeded" || code == "invalid_parameter" || code == "missing_required_parameter" ||
		code == "unsupported_parameter" || code == "invalid_value" || code == "unsupported_value":
		r.halt(t, "Gateway refused the request. Check the model, context and balance.")
	case failure.isUpstreamRoutingLoop() && t.errorStreak >= t.Config.MaxErrors:
		r.halt(t, "Upstream routing loop: consecutive error limit reached.")
	case failure.isUpstreamRoutingLoop() || status == 0 || status == 429 || (status >= 500 && status <= 599) || code == "upstream_error" ||
		code == "too_many_requests" || (strings.Contains(code, "rate") && strings.Contains(code, "limit")):
		if retry <= 0 {
			retry = min(30*time.Second, time.Duration(2<<min(t.errorStreak-1, 4))*time.Second)
		}
		until := time.Now().Add(retry)
		if until.After(t.cooldown) {
			t.cooldown = until
		}
	case status == 400 || status == 402 || status == 404 || status == 405 || status == 413 || status == 422:
		r.halt(t, "Gateway refused the request. Check the model, context and balance.")
	case t.errorStreak >= t.Config.MaxErrors:
		r.halt(t, "Consecutive error limit reached.")
	}
}
