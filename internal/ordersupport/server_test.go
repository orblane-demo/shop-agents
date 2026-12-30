package ordersupport

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/orblane-demo/shop-agents/internal/model"
	"github.com/orblane-demo/shop-agents/internal/ordersmcp"
	"github.com/orblane-demo/shop-agents/internal/otel"
	"github.com/orblane-demo/shop-agents/internal/policy"
	"github.com/orblane-demo/shop-agents/internal/returnspolicy"
)

func TestOrderSupportEndToEndAndRedactedTraces(t *testing.T) {
	var traceBodies []string
	otlpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		traceBodies = append(traceBodies, string(b))
		w.WriteHeader(http.StatusOK)
	}))
	defer otlpSrv.Close()

	checkoutSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/orders/ord-30" {
			_ = json.NewEncoder(w).Encode(policy.Order{
				OrderID:   "ord-30",
				SKU:       "demo-widget-1",
				Quantity:  1,
				OrderDate: time.Now().UTC().AddDate(0, 0, -30).Format("2006-01-02"),
				Status:    "completed",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer checkoutSrv.Close()

	mcpSrv := httptest.NewServer(ordersmcp.NewHandler(ordersmcp.Config{
		CheckoutURL: checkoutSrv.URL,
		Release:     "test-sha",
		HTTPClient:  checkoutSrv.Client(),
		Exporter:    otel.NewExporter(otlpSrv.URL, "orders-mcp", "test-sha", otlpSrv.Client()),
	}))
	defer mcpSrv.Close()

	returnsSrv := httptest.NewServer(returnspolicy.NewHandler(returnspolicy.Config{
		Release:  "test-sha",
		Provider: model.NewProvider(model.Config{Mode: "recorded"}),
		Exporter: otel.NewExporter(otlpSrv.URL, "returns-policy", "test-sha", otlpSrv.Client()),
	}))
	defer returnsSrv.Close()

	supportSrv := httptest.NewServer(NewHandler(Config{
		OrdersMCPURL:     mcpSrv.URL + "/mcp",
		ReturnsPolicyURL: returnsSrv.URL,
		Release:          "test-sha",
		Provider:         model.NewProvider(model.Config{Mode: "recorded"}),
		Exporter:         otel.NewExporter(otlpSrv.URL, "order-support", "test-sha", otlpSrv.Client()),
	}))
	defer supportSrv.Close()

	question := "Can I return ord-30 on day 30?"
	payload, _ := json.Marshal(AskRequest{OrderID: "ord-30", Question: question})
	resp, err := supportSrv.Client().Post(supportSrv.URL+"/v1/support/ask", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("ask failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var out AskResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !out.OrderFound || !out.Allowed || out.RefundIssued || out.DelegatedTo != returnspolicy.AgentID {
		t.Fatalf("unexpected response: %+v", out)
	}
	if len(traceBodies) < 3 {
		t.Fatalf("expected at least 3 OTLP spans (order-support, orders-mcp, returns-policy), got %d", len(traceBodies))
	}
	joined := strings.Join(traceBodies, "\n")
	if strings.Contains(joined, question) || strings.Contains(joined, out.Answer) {
		t.Fatalf("OTLP traces leaked question or answer text")
	}
}
