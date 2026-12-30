package main

import (
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/orblane-demo/shop-agents/internal/metrics"
	"github.com/orblane-demo/shop-agents/internal/model"
	"github.com/orblane-demo/shop-agents/internal/ordersupport"
	"github.com/orblane-demo/shop-agents/internal/otel"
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
		return "Explain Brightwave Shop return decisions plainly without changing the policy decision."
	}
	return string(b)
}

func main() {
	port := envOr("PORT", "8092")
	metricsPort := envOr("METRICS_PORT", "9092")
	release := envOr("RELEASE", "dev")
	promptPath := envOr("PROMPT_FILE", "/app/prompts/order-support.prompt.md")
	mcpURL := envOr("ORDERS_MCP_URL", "http://orders-mcp.shop-live.svc.cluster.local:8090/mcp")
	returnsURL := envOr("RETURNS_POLICY_URL", "http://returns-policy.shop-live.svc.cluster.local:8091")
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

	reg := metrics.NewRegistry("order-support", release)
	go func() {
		srv := &http.Server{
			Addr:              ":" + metricsPort,
			Handler:           metrics.NewMux(reg),
			ReadHeaderTimeout: 5 * time.Second,
		}
		log.Printf("order-support metrics listening on :%s", metricsPort)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("metrics server failed: %v", err)
		}
	}()

	handler := ordersupport.NewHandler(ordersupport.Config{
		OrdersMCPURL:     mcpURL,
		ReturnsPolicyURL: returnsURL,
		Release:          release,
		SystemPrompt:     readPrompt(promptPath),
		Provider:         provider,
		Exporter:         otel.NewExporter(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"), "order-support", release, nil),
		Metrics:          reg,
	})
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("order-support listening on :%s", port)
	log.Fatal(srv.ListenAndServe())
}
