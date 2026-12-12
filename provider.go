package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Usage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	CachedTokens     int64 `json:"cached_tokens"`
	ReasoningTokens  int64 `json:"reasoning_tokens"`
}
type responseResult struct {
	Usage            *Usage
	Text, ID, Status string
}
type providerError struct {
	Status        int
	Code, Message string
	RetryAfter    time.Duration
	Cause         error
}

func (e *providerError) Error() string { return e.Message }
func (e *providerError) Unwrap() error { return e.Cause }

func (e *providerError) isUpstreamRoutingLoop() bool {
	if e == nil || e.Status != http.StatusBadRequest {
		return false
	}
	// Explicit configuration or authentication codes take precedence over text.
	code := strings.ToLower(e.Code)
	if code == "request_loop_detected" {
		return true
	}
	if code != "" && code != "upstream_error" {
		return false
	}
	message := strings.TrimSpace(strings.ToLower(e.Message))
	message = strings.TrimPrefix(message, "http 400: ")
	return strings.HasPrefix(message, "loop detected: request looped back from upstream ")
}

func providerURL(base, resource string) string {
	base = strings.TrimRight(base, "/")
	for _, suffix := range []string{"/v1/responses", "/v1/models", "/v1/chat/completions"} {
		base = strings.TrimSuffix(base, suffix)
	}
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	return base + "/" + resource
}

var providerClient = &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}

func requestProvider(ctx context.Context, cfg config, key, resource string, body []byte) (*http.Response, error) {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, providerURL(cfg.BaseURL, resource), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("User-Agent", cfg.UserAgent)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
	resp, err := providerClient.Do(req)
	if err != nil {
		return nil, &providerError{Message: err.Error(), Cause: err}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
	var v map[string]any
	json.Unmarshal(raw, &v)
	msg, code := extractError(v)
	if msg == "" {
		msg = string(raw)
	}
	retry := time.Duration(0)
	if n, err := strconv.ParseFloat(resp.Header.Get("Retry-After"), 64); err == nil && n > 0 {
		retry = time.Duration(n * float64(time.Second))
	}
	if retry > 300*time.Second {
		retry = 300 * time.Second
	}
	return nil, &providerError{Status: resp.StatusCode, Code: code, Message: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, msg), RetryAfter: retry}
}
func extractError(v map[string]any) (string, string) {
	if v == nil {
		return "", ""
	}
	e, ok := v["error"].(map[string]any)
	if !ok {
		e = v
	}
	msg, _ := e["message"].(string)
	code, _ := e["code"].(string)
	if kind, _ := e["type"].(string); code == "" && strings.EqualFold(kind, "upstream_error") {
		code = "upstream_error"
	}
	if msg == "" {
		msg = code
	}
	return msg, code
}
func usageInteger(value any) (int64, bool) {
	n, ok := value.(float64)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n >= float64(1<<63) || math.Trunc(n) != n {
		return 0, false
	}
	return int64(n), true
}

func optionalUsageInteger(m map[string]any, key string) (int64, bool) {
	if m == nil {
		return 0, true
	}
	value, exists := m[key]
	if !exists {
		return 0, true
	}
	return usageInteger(value)
}

func usageOf(v any) *Usage {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	inputValue, exists := m["input_tokens"]
	if !exists {
		inputValue, exists = m["prompt_tokens"]
	}
	if !exists {
		return nil
	}
	in, ok := usageInteger(inputValue)
	if !ok {
		return nil
	}
	outputValue, exists := m["output_tokens"]
	if !exists {
		outputValue, exists = m["completion_tokens"]
	}
	if !exists {
		return nil
	}
	out, ok := usageInteger(outputValue)
	if !ok {
		return nil
	}
	a, _ := m["input_tokens_details"].(map[string]any)
	if a == nil {
		a, _ = m["prompt_tokens_details"].(map[string]any)
	}
	b, _ := m["output_tokens_details"].(map[string]any)
	if b == nil {
		b, _ = m["completion_tokens_details"].(map[string]any)
	}
	cached, ok := optionalUsageInteger(a, "cached_tokens")
	if !ok {
		return nil
	}
	reasoning, ok := optionalUsageInteger(b, "reasoning_tokens")
	if !ok || cached > in || reasoning > out {
		return nil
	}
	return &Usage{in, out, cached, reasoning}
}
func responseFields(v map[string]any, r *responseResult) {
	if id, ok := v["id"].(string); ok {
		r.ID = id
	}
	if status, ok := v["status"].(string); ok {
		r.Status = status
	}
	if usage := usageOf(v["usage"]); usage != nil {
		r.Usage = usage
	}
	if r.Text != "" {
		return
	}
	if text, ok := v["output_text"].(string); ok {
		r.Text = text
		return
	}
	output, _ := v["output"].([]any)
	var parts []string
	for _, item := range output {
		m, _ := item.(map[string]any)
		content, _ := m["content"].([]any)
		for _, p := range content {
			part, _ := p.(map[string]any)
			if s, ok := part["text"].(string); ok {
				parts = append(parts, s)
			}
		}
	}
	r.Text = strings.Join(parts, "\n")
}
func callProvider(ctx context.Context, cfg config, key, prompt string) (result responseResult, retErr error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.RequestTimeout)*time.Second)
	defer cancel()
	var content any = prompt
	if cfg.Stream {
		content = []map[string]string{{"type": "input_text", "text": prompt}}
	}
	body := map[string]any{"model": cfg.Model, "input": []any{map[string]any{"role": "user", "content": content}}, "max_output_tokens": cfg.OutputTokens, "stream": cfg.Stream, "store": false}
	if cfg.ReasoningEffort != "default" && cfg.ReasoningEffort != "" {
		body["reasoning"] = map[string]string{"effort": cfg.ReasoningEffort}
	}
	data, _ := json.Marshal(body)
	resp, err := requestProvider(ctx, cfg, key, "responses", data)
	if err != nil {
		return result, err
	}
	defer resp.Body.Close()
	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "event-stream") {
		data, err = io.ReadAll(io.LimitReader(resp.Body, 32*1024*1024+1))
		if err != nil {
			return result, &providerError{Message: err.Error(), Cause: err}
		}
		if len(data) > 32*1024*1024 {
			return result, &providerError{Message: "Response exceeds 32 MB"}
		}
		var v map[string]any
		if err := json.Unmarshal(data, &v); err != nil || v == nil {
			return result, &providerError{Message: "Invalid response JSON", Cause: err}
		}
		responseFields(v, &result)
		msg, code := extractError(v)
		if v["error"] != nil {
			if msg == "" {
				msg = "Provider response included an error"
			}
			return result, &providerError{Message: msg, Code: code}
		}
		switch result.Status {
		case "completed", "incomplete":
			return result, nil
		case "failed", "cancelled":
			if msg == "" {
				msg = "Response status " + result.Status
			}
			return result, &providerError{Message: msg, Code: code}
		default:
			return result, &providerError{Message: "Response did not reach a terminal status"}
		}
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 4096), 4*1024*1024)
	var lines []string
	var output strings.Builder
	var eventBytes int
	var terminal bool
	defer func() {
		if output.Len() > 0 {
			result.Text = strings.ToValidUTF8(output.String(), "")
		}
	}()
	process := func() (bool, error) {
		if len(lines) == 0 {
			return false, nil
		}
		data := strings.Join(lines, "\n")
		lines = nil
		eventBytes = 0
		if strings.TrimSpace(data) == "[DONE]" {
			return true, nil
		}
		var event map[string]any
		if json.Unmarshal([]byte(data), &event) != nil {
			return true, &providerError{Message: "Invalid SSE JSON"}
		}
		kind, _ := event["type"].(string)
		if kind == "response.output_text.delta" {
			s, _ := event["delta"].(string)
			output.WriteString(s[:min(len(s), 2*1024*1024-output.Len())])
		}
		if kind == "error" {
			msg, code := extractError(event)
			return true, &providerError{Message: msg, Code: code}
		}
		if v, ok := event["response"].(map[string]any); ok {
			responseFields(v, &result)
			switch kind {
			case "response.completed", "response.incomplete", "response.failed", "response.cancelled":
				terminal = true
				result.Status = strings.TrimPrefix(kind, "response.")
				if kind == "response.failed" || kind == "response.cancelled" {
					msg, code := extractError(v)
					return true, &providerError{Message: msg, Code: code}
				}
				return true, nil
			}
		}
		return false, nil
	}
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			done, e := process()
			if done {
				if e == nil && !terminal {
					e = &providerError{Message: "Stream ended before completion"}
				}
				return result, e
			}
		} else if strings.HasPrefix(line, "data:") {
			eventBytes += len(line)
			if eventBytes > 8*1024*1024 {
				return result, &providerError{Message: "SSE event exceeds 8 MB"}
			}
			lines = append(lines, strings.TrimLeft(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := scanner.Err(); err != nil {
		return result, &providerError{Message: err.Error(), Cause: err}
	}
	if len(lines) > 0 {
		done, e := process()
		if done && terminal {
			return result, e
		}
		if e != nil {
			return result, e
		}
	}
	return result, &providerError{Message: "Stream ended before completion"}
}
func fetchModels(ctx context.Context, cfg config, key string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := requestProvider(ctx, cfg, key, "models", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var v struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&v); err != nil {
		return nil, &providerError{Message: err.Error(), Cause: err}
	}
	seen := map[string]bool{}
	var result []string
	for _, item := range v.Data {
		if item.ID != "" && !seen[item.ID] {
			result = append(result, item.ID)
			seen[item.ID] = true
		}
	}
	sort.Strings(result)
	return result, nil
}
