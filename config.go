package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/url"
	"os"
	"strings"
	"unicode"
)

type config struct {
	BaseURL         string  `json:"base_url"`
	Model           string  `json:"model"`
	UserAgent       string  `json:"user_agent"`
	Concurrency     int     `json:"concurrency"`
	InputTokens     int     `json:"input_tokens"`
	OutputTokens    int     `json:"output_tokens"`
	MaxRequests     int     `json:"max_requests"`
	MaxMinutes      float64 `json:"max_minutes"`
	RPMLimit        int     `json:"rpm_limit"`
	InitialSpend    float64 `json:"initial_spend"`
	TargetSpend     float64 `json:"target_spend"`
	InputPrice      float64 `json:"input_price"`
	CachedPrice     float64 `json:"cached_input_price"`
	OutputPrice     float64 `json:"output_price"`
	InputStrategy   string  `json:"input_strategy"`
	Task            string  `json:"task"`
	CustomPrompt    string  `json:"custom_prompt,omitempty"`
	ReasoningEffort string  `json:"reasoning_effort"`
	Stream          bool    `json:"stream"`
	StopOnTarget    bool    `json:"stop_on_target"`
	AutoRepeat      bool    `json:"auto_repeat"`
	MaxErrors       int     `json:"max_errors"`
	RequestTimeout  int     `json:"request_timeout"`
}

func defaults() config {
	return config{
		BaseURL: "https://api.xingchiapi.com", Model: "gpt-6.1-sol", UserAgent: "cursor/1.2",
		Concurrency: 8, InputTokens: 32768, OutputTokens: 512, MaxRequests: 1000, MaxMinutes: 120,
		RPMLimit: 300, InitialSpend: 4.37, TargetSpend: 15000, InputStrategy: "varied", Task: "technical",
		CustomPrompt: "Reply with exactly READY. Do not add anything else.", ReasoningEffort: "xhigh",
		Stream: true, AutoRepeat: true, MaxErrors: 10, RequestTimeout: 900,
	}
}

func (c config) public() config {
	c.CustomPrompt = ""
	return c
}

func (c *config) validate() error {
	c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	u, err := url.Parse(c.BaseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("gateway URL must use HTTP(S) without credentials, a query, or a fragment")
	}
	c.Model = strings.TrimSpace(c.Model)
	if len(c.Model) > 200 || strings.IndexFunc(c.Model, unicode.IsControl) >= 0 {
		return errors.New("invalid model name")
	}
	if c.UserAgent == "" || len(c.UserAgent) > 300 || strings.IndexFunc(c.UserAgent, func(r rune) bool { return r < 32 || r > 126 }) >= 0 {
		return errors.New("invalid User-Agent")
	}
	for _, field := range []struct {
		name             string
		value, low, high float64
	}{
		{"concurrency", float64(c.Concurrency), 1, 64}, {"input_tokens", float64(c.InputTokens), 256, 200000},
		{"output_tokens", float64(c.OutputTokens), 16, 65536}, {"max_requests", float64(c.MaxRequests), 1, 1000000},
		{"max_minutes", c.MaxMinutes, .1, 10080}, {"rpm_limit", float64(c.RPMLimit), 1, 100000},
		{"request_timeout", float64(c.RequestTimeout), 10, 900}, {"max_errors", float64(c.MaxErrors), 1, 100},
		{"initial_spend", c.InitialSpend, 0, 1e15}, {"target_spend", c.TargetSpend, 0, 1e15},
		{"input_price", c.InputPrice, 0, 1e15}, {"cached_input_price", c.CachedPrice, 0, 1e15}, {"output_price", c.OutputPrice, 0, 1e15},
	} {
		if field.value < field.low || field.value > field.high {
			return fmt.Errorf("%s must be between %g and %g", field.name, field.low, field.high)
		}
	}
	if c.StopOnTarget && (c.TargetSpend <= c.InitialSpend || c.InputPrice+c.CachedPrice+c.OutputPrice == 0) {
		return errors.New("stopping at a spend target requires token prices and a target above the initial spend")
	}
	if c.InputStrategy != "fixed" && c.InputStrategy != "varied" {
		return errors.New("input_strategy must be fixed or varied")
	}
	if c.Task != "technical" && c.Task != "fiction" && c.Task != "data" {
		return errors.New("invalid task")
	}
	switch c.ReasoningEffort {
	case "default", "none", "minimal", "low", "medium", "high", "xhigh":
	default:
		return errors.New("invalid reasoning_effort")
	}
	if len([]rune(c.CustomPrompt)) > 24000 {
		return errors.New("custom_prompt is too long")
	}
	return nil
}

func splitKeys(values ...string) []string {
	var keys []string
	seen := map[string]bool{}
	for _, value := range values {
		for _, key := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
			key = strings.TrimSpace(key)
			if key != "" && !seen[key] {
				keys = append(keys, key)
				seen[key] = true
			}
		}
	}
	return keys
}

func credentials(data []byte) ([]string, error) {
	var fields struct {
		Key  string          `json:"api_key"`
		Keys json.RawMessage `json:"api_keys"`
	}
	if json.Unmarshal(data, &fields) != nil {
		return nil, errors.New("invalid API key configuration")
	}
	var values []string
	if len(fields.Keys) > 0 && json.Unmarshal(fields.Keys, &values) != nil {
		var text string
		if json.Unmarshal(fields.Keys, &text) != nil {
			return nil, errors.New("api_keys must be a list or a string")
		}
		values = []string{text}
	}
	if keys := splitKeys(values...); len(keys) > 0 {
		return keys, nil
	}
	return splitKeys(fields.Key), nil
}

func validateKeys(keys []string) error {
	if len(keys) > 100 {
		return errors.New("at most 100 API keys are supported")
	}
	for _, key := range keys {
		if strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
			return errors.New("API key contains invalid characters")
		}
	}
	return nil
}

func mergeConfig(c config, raw []byte) (config, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &c) != nil {
		return c, errors.New("invalid configuration JSON")
	}
	err := c.validate()
	return c, err
}

func loadLocal(path string) (config, []string, error) {
	cfg := defaults()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil, nil
	}
	if err != nil {
		return cfg, nil, err
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	cfg, err = mergeConfig(cfg, data)
	if err != nil {
		return cfg, nil, err
	}
	keys, err := credentials(data)
	if err == nil {
		err = validateKeys(keys)
	}
	return cfg, keys, err
}

func effectiveKeys(entered, local []string) []string {
	for _, keys := range [][]string{entered, splitKeys(os.Getenv("SOL_API_KEY")), splitKeys(os.Getenv("XINGCHI_API_KEY")), local} {
		if len(keys) > 0 {
			return keys
		}
	}
	return nil
}

func requestCost(c config, usage Usage) float64 {
	return (float64(usage.PromptTokens-usage.CachedTokens)*c.InputPrice +
		float64(usage.CachedTokens)*c.CachedPrice + float64(usage.CompletionTokens)*c.OutputPrice) / 1e6
}

func inputText(c config, sequence int64, cycle string) string {
	random := rand.New(rand.NewPCG(13, 42))
	if c.InputStrategy == "fixed" {
		sequence, cycle = 0, "fixed"
	} else {
		random = rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	}
	task := c.CustomPrompt
	if task == "" {
		task = map[string]string{
			"technical": "Summarize the engineering notes below and identify failure cases.",
			"fiction":   "Write a short fictional scene based on the reference records below.",
			"data":      "Describe the rules in the dataset below and flag inconsistent records.",
		}[c.Task]
	}
	var b strings.Builder
	size := c.InputTokens * 4
	b.Grow(size)
	fmt.Fprintf(&b, "%s\n\nReference %s.%d\n", task, cycle, sequence)
	words := [...]string{"harbor", "delta", "quartz", "vector", "lattice", "sensor", "relay", "archive", "cobalt", "canopy", "meridian", "engine", "orbit", "ledger", "signal", "transit"}
	for i := 0; b.Len() < size; i++ {
		fmt.Fprintf(&b, "Record %05d: %s is reviewing the %s migration. Capacity %d units; batch %04d; timeout %dms. Verify journal order and record latency and usage.\n",
			i, words[random.IntN(len(words))], words[random.IntN(len(words))], 64+random.IntN(9000), 1000+random.IntN(9000), 200+random.IntN(9000))
	}
	sub := b.String()[:size]
	return strings.ToValidUTF8(sub, "")
}

func previewConfig(c config) map[string]any {
	size := len(inputText(c, 0, "preview"))
	tokens := int64((size + 3) / 4)
	cost := requestCost(c, Usage{PromptTokens: tokens, CompletionTokens: int64(c.OutputTokens)})
	remaining := max(0, c.TargetSpend-c.InitialSpend)
	var count any
	if cost > 0 {
		count = math.Ceil(remaining / cost)
	}
	return map[string]any{"input_characters": size, "input_tokens_estimate": tokens, "estimated_request_spend": cost,
		"estimated_remaining_requests": count, "remaining_spend": remaining,
		"notice": "Context size is estimated from text length. Actual counters use provider usage."}
}
