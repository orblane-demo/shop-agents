package main

import (
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/orblane-demo/shop-agents/internal/metrics"
	"github.com/orblane-demo/shop-agents/internal/model"
	"github.com/orblane-demo/shop-agents/internal/otel"
	"github.com/orblane-demo/shop-agents/internal/returnspolicy"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func readPrompt(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "State the Brightwave Shop 30-day return policy decision plainly."
	}
	return string(b)
}

func main() {
	port := envOr("PORT", "8091")
	metricsPort := envOr("METRICS_PORT", "9091")
	release := envOr("RELEASE", "dev")
	promptPath := envOr("PROMPT_FILE", "/app/prompts/returns-policy.prompt.md")
	dailyLimit, err := strconv.Atoi(envOr("DAILY_MODEL_CALL_LIMIT", "6"))
	if err != nil || dailyLimit <= 0 {
		dailyLimit = 6
	}

	provider := model.NewProvider(model.Config{
		Mode:         envOr("MODEL_MODE", "recorded"),
		ModelName:    envOr("MODEL_NAME", model.DefaultModelName),
		AnthropicURL: envOr("ANTHROPIC_API_URL", model.DefaultAnthropicURL),
		APIKeyFile:   os.Getenv("ANTHROPIC_API_KEY_FILE"),
		DailyLimit:   dailyLimit,
		StopSwitch:   os.Getenv("MODEL_STOP_SWITCH") == "true",
		StopFile:     os.Getenv("MODEL_STOP_FILE"),
	})

	reg := metrics.NewRegistry("returns-policy", release)
	go func() {
		srv := &http.Server{
			Addr:              ":" + metricsPort,
			Handler:           metrics.NewMux(reg),
			ReadHeaderTimeout: 5 * time.Second,
		}
		log.Printf("returns-policy metrics listening on :%s", metricsPort)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("metrics server failed: %v", err)
		}
	}()

	handler := returnspolicy.NewHandler(returnspolicy.Config{
		Release:      release,
		SystemPrompt: readPrompt(promptPath),
		Provider:     provider,
		Exporter:     otel.NewExporter(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"), "returns-policy", release, nil),
		Metrics:      reg,
	})
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("returns-policy listening on :%s", port)
	log.Fatal(srv.ListenAndServe())
}
