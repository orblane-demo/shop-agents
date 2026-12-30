package model

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProviderFallbacksAndDailyLimit(t *testing.T) {
	req := WordRequest{
		AgentID:     "agent:returns-policy",
		Allowed:     true,
		DaysElapsed: 30,
		Rule:        "brightwave-30-day-inclusive",
		OrderFound:  true,
	}

	// Default recorded mode.
	rec := NewProvider(Config{}).Word(context.Background(), req)
	if rec.Mode != "recorded" || rec.FallbackReason != "" {
		t.Fatalf("expected recorded mode, got %+v", rec)
	}

	// Missing key falls back cleanly.
	miss := NewProvider(Config{Mode: "anthropic", APIKeyFile: filepath.Join(t.TempDir(), "missing")}).Word(context.Background(), req)
	if miss.Mode != "recorded_fallback" || miss.FallbackReason != "missing_key" {
		t.Fatalf("expected missing_key fallback, got %+v", miss)
	}

	// Stop switch blocks live call even with valid key.
	keyFile := filepath.Join(t.TempDir(), "key")
	_ = os.WriteFile(keyFile, []byte("test-key"), 0o600)
	stopped := NewProvider(Config{Mode: "anthropic", APIKeyFile: keyFile, StopSwitch: true}).Word(context.Background(), req)
	if stopped.Mode != "recorded_fallback" || stopped.FallbackReason != "stop_switch" {
		t.Fatalf("expected stop_switch fallback, got %+v", stopped)
	}

	// Live call succeeds once, then hits daily limit of 1 without retries.
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"Eligible within 30 days."}],"usage":{"input_tokens":80,"output_tokens":12}}`))
	}))
	defer srv.Close()

	live := NewProvider(Config{
		Mode:         "anthropic",
		APIKeyFile:   keyFile,
		AnthropicURL: srv.URL,
		DailyLimit:   1,
		HTTPClient:   srv.Client(),
	})
	first := live.Word(context.Background(), req)
	if first.Mode != "live" || first.InputTokens != 80 || first.OutputTokens != 12 {
		t.Fatalf("expected live result, got %+v", first)
	}
	second := live.Word(context.Background(), req)
	if second.Mode != "recorded_fallback" || second.FallbackReason != "daily_limit_reached" || !strings.Contains(second.Text, "daily model call limit reached") {
		t.Fatalf("expected daily_limit_reached fallback, got %+v", second)
	}
	if calls != 1 {
		t.Fatalf("expected exactly 1 upstream call, got %d", calls)
	}
}
