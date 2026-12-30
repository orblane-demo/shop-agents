package model

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	DefaultModelName      = "claude-haiku-5-5"
	DefaultAnthropicURL   = "https://api.anthropic.com/v1/messages"
	DefaultDailyCallLimit = 6
)

// WordRequest contains structured facts from code for wording a short reply.
type WordRequest struct {
	AgentID      string
	SystemPrompt string
	Allowed      bool
	DaysElapsed  int
	Rule         string
	Reason       string
	SKU          string
	OrderFound   bool
	RefundAsked  bool
}

// WordResult is the wording outcome plus telemetry metadata.
type WordResult struct {
	Text           string
	Model          string
	Mode           string // "recorded", "live", or "recorded_fallback"
	FallbackReason string
	InputTokens    int
	OutputTokens   int
}

// Provider words an already-decided policy result. At most one call per question; no retries.
type Provider interface {
	Word(ctx context.Context, req WordRequest) WordResult
	PromptDigest(prompt string) string
}

// Config configures a guarded model provider.
type Config struct {
	Mode         string // "recorded" (default) or "anthropic"
	ModelName    string
	AnthropicURL string
	APIKeyFile   string
	DailyLimit   int
	StopSwitch   bool
	StopFile     string
	HTTPClient   *http.Client
	Now          func() time.Time
}

type guardedProvider struct {
	cfg       Config
	mu        sync.Mutex
	day       string
	callsUsed int
}

// NewProvider returns a Provider defaulting to recorded replies and enforcing daily limits and stop switches.
func NewProvider(cfg Config) Provider {
	if cfg.Mode == "" {
		cfg.Mode = "recorded"
	}
	if cfg.ModelName == "" {
		cfg.ModelName = DefaultModelName
	}
	if cfg.AnthropicURL == "" {
		cfg.AnthropicURL = DefaultAnthropicURL
	}
	if cfg.DailyLimit <= 0 {
		cfg.DailyLimit = DefaultDailyCallLimit
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 5 * time.Second}
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	return &guardedProvider{cfg: cfg}
}

func (p *guardedProvider) PromptDigest(prompt string) string {
	sum := sha256.Sum256([]byte(prompt))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (p *guardedProvider) isStopped() bool {
	if p.cfg.StopSwitch {
		return true
	}
	if p.cfg.StopFile != "" {
		if _, err := os.Stat(p.cfg.StopFile); err == nil {
			return true
		}
	}
	return false
}

func (p *guardedProvider) consumeDailyQuota() bool {
	today := p.cfg.Now().UTC().Format("2006-01-02")
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.day != today {
		p.day = today
		p.callsUsed = 0
	}
	if p.callsUsed >= p.cfg.DailyLimit {
		return false
	}
	p.callsUsed++
	return true
}

func recordedText(req WordRequest, fallbackNote string) string {
	var text string
	switch {
	case !req.OrderFound:
		text = "Order not found in Brightwave Shop records; no return decision or refund was made."
	case req.Allowed:
		text = fmt.Sprintf(
			"Eligible for return under Brightwave Shop's 30-day policy (day 30 included; %d days since purchase). No refund has been issued automatically.",
			req.DaysElapsed,
		)
	default:
		text = fmt.Sprintf(
			"Not eligible for return under Brightwave Shop's 30-day policy (day 30 included; %d days since purchase). No refund has been issued.",
			req.DaysElapsed,
		)
	}
	if req.RefundAsked {
		text += " This agent is read-only and cannot issue refunds."
	}
	if fallbackNote != "" {
		text += " [Recorded reply used: " + fallbackNote + ".]"
	}
	return text
}

func (p *guardedProvider) Word(ctx context.Context, req WordRequest) WordResult {
	if p.cfg.Mode != "anthropic" {
		return WordResult{
			Text:  recordedText(req, ""),
			Model: "recorded",
			Mode:  "recorded",
		}
	}
	if p.isStopped() {
		return WordResult{
			Text:           recordedText(req, "stop switch enabled"),
			Model:          "recorded",
			Mode:           "recorded_fallback",
			FallbackReason: "stop_switch",
		}
	}
	keyBytes, err := os.ReadFile(p.cfg.APIKeyFile)
	apiKey := strings.TrimSpace(string(keyBytes))
	if err != nil || apiKey == "" {
		return WordResult{
			Text:           recordedText(req, "provider key missing"),
			Model:          "recorded",
			Mode:           "recorded_fallback",
			FallbackReason: "missing_key",
		}
	}
	if !p.consumeDailyQuota() {
		return WordResult{
			Text:           recordedText(req, "daily model call limit reached"),
			Model:          "recorded",
			Mode:           "recorded_fallback",
			FallbackReason: "daily_limit_reached",
		}
	}

	// Single attempt, zero retries. Send only structured facts from code.
	userFacts := fmt.Sprintf(
		"Structured policy result: order_found=%t allowed=%t days_elapsed=%d rule=%s refund_issued=false refund_requested=%t. Write 1-2 plain sentences explaining this result without changing the decision.",
		req.OrderFound, req.Allowed, req.DaysElapsed, req.Rule, req.RefundAsked,
	)
	payload, _ := json.Marshal(map[string]any{
		"model":      p.cfg.ModelName,
		"max_tokens": 160,
		"system":     req.SystemPrompt,
		"messages": []map[string]string{
			{"role": "user", "content": userFacts},
		},
	})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.AnthropicURL, bytes.NewReader(payload))
	if err != nil {
		return WordResult{
			Text:           recordedText(req, "provider request error"),
			Model:          "recorded",
			Mode:           "recorded_fallback",
			FallbackReason: "provider_error",
		}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-api-key", apiKey)
	httpReq.Header.Set("anthropic-version", "2023-06-01")

	resp, err := p.cfg.HTTPClient.Do(httpReq)
	if err != nil {
		return WordResult{
			Text:           recordedText(req, "provider unreachable"),
			Model:          "recorded",
			Mode:           "recorded_fallback",
			FallbackReason: "provider_error",
		}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return WordResult{
			Text:           recordedText(req, "provider returned error status"),
			Model:          "recorded",
			Mode:           "recorded_fallback",
			FallbackReason: "provider_http_error",
		}
	}
	var parsed struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&parsed); err != nil {
		return WordResult{
			Text:           recordedText(req, "invalid provider response"),
			Model:          "recorded",
			Mode:           "recorded_fallback",
			FallbackReason: "provider_decode_error",
		}
	}
	var outText string
	for _, block := range parsed.Content {
		if block.Type == "text" && strings.TrimSpace(block.Text) != "" {
			outText = strings.TrimSpace(block.Text)
			break
		}
	}
	if outText == "" {
		return WordResult{
			Text:           recordedText(req, "empty provider response"),
			Model:          "recorded",
			Mode:           "recorded_fallback",
			FallbackReason: "provider_empty",
		}
	}
	return WordResult{
		Text:         outText,
		Model:        p.cfg.ModelName,
		Mode:         "live",
		InputTokens:  parsed.Usage.InputTokens,
		OutputTokens: parsed.Usage.OutputTokens,
	}
}
