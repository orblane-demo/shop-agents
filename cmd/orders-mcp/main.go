package main

import (
	"log"
	"net/http"
	"os"
	"time"

	"github.com/orblane-demo/shop-agents/internal/metrics"
	"github.com/orblane-demo/shop-agents/internal/ordersmcp"
	"github.com/orblane-demo/shop-agents/internal/otel"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	port := envOr("PORT", "8090")
	metricsPort := envOr("METRICS_PORT", "9090")
	release := envOr("RELEASE", "dev")
	checkoutURL := envOr("CHECKOUT_API_URL", "http://checkout-api.shop-live.svc.cluster.local:8081")
	otlpEndpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")

	reg := metrics.NewRegistry("orders-mcp", release)
	go func() {
		srv := &http.Server{
			Addr:              ":" + metricsPort,
			Handler:           metrics.NewMux(reg),
			ReadHeaderTimeout: 5 * time.Second,
		}
		log.Printf("orders-mcp metrics listening on :%s", metricsPort)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("metrics server failed: %v", err)
		}
	}()

	handler := ordersmcp.NewHandler(ordersmcp.Config{
		CheckoutURL: checkoutURL,
		Release:     release,
		Exporter:    otel.NewExporter(otlpEndpoint, "orders-mcp", release, nil),
		Metrics:     reg,
	})
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("orders-mcp listening on :%s", port)
	log.Fatal(srv.ListenAndServe())
}
