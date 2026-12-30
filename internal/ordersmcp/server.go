package ordersmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/orblane-demo/shop-agents/internal/metrics"
	"github.com/orblane-demo/shop-agents/internal/otel"
	"github.com/orblane-demo/shop-agents/internal/policy"
)

// GetOrderInput is the validated input schema for the read-only get_order tool.
type GetOrderInput struct {
	OrderID string `json:"order_id" jsonschema:"Brightwave Shop test order identifier (ord-...)"`
}

// GetOrderOutput is the read-only order metadata returned by get_order.
type GetOrderOutput struct {
	Found     bool   `json:"found"`
	OrderID   string `json:"orderId"`
	SKU       string `json:"sku,omitempty"`
	Quantity  int    `json:"quantity,omitempty"`
	OrderDate string `json:"orderDate,omitempty"`
	Status    string `json:"status,omitempty"`
}

type traceContextKey struct{}

type traceContext struct {
	traceID      string
	parentSpanID string
}

// Config configures the orders-mcp Streamable HTTP server.
type Config struct {
	CheckoutURL string
	Release     string
	HTTPClient  *http.Client
	Exporter    *otel.Exporter
	Metrics     *metrics.Registry
}

// NewHandler creates the HTTP mux serving GET /healthz and MCP Streamable HTTP on /mcp.
func NewHandler(cfg Config) http.Handler {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 3 * time.Second}
	}
	if cfg.Release == "" {
		cfg.Release = "dev"
	}
	checkoutBase := strings.TrimRight(cfg.CheckoutURL, "/")

	server := mcp.NewServer(&mcp.Implementation{
		Name:    "orders-mcp",
		Version: cfg.Release,
	}, nil)

	destructive := false
	openWorld := false
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_order",
		Description: "Read-only lookup of a Brightwave Shop test order by order_id. Returns orderDate, sku, quantity, and status.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Get test order",
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			DestructiveHint: &destructive,
			OpenWorldHint:   &openWorld,
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input GetOrderInput) (*mcp.CallToolResult, GetOrderOutput, error) {
		started := time.Now().UTC()
		outcome := "ok"
		defer func() {
			tc, _ := ctx.Value(traceContextKey{}).(traceContext)
			_ = cfg.Exporter.Export(context.Background(), otel.SpanData{
				TraceID:      tc.traceID,
				ParentSpanID: tc.parentSpanID,
				Name:         "mcp.tool.get_order",
				StartTime:    started,
				EndTime:      time.Now().UTC(),
				AgentID:      "mcp_server:orders-mcp",
				Tool:         "get_order",
				Outcome:      outcome,
				Mode:         "tool",
				Release:      cfg.Release,
			})
		}()

		if !policy.IsValidOrderID(input.OrderID) {
			outcome = "invalid_order_id"
			return nil, GetOrderOutput{Found: false, OrderID: ""}, nil
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, checkoutBase+"/orders/"+input.OrderID, nil)
		if err != nil {
			outcome = "upstream_error"
			return nil, GetOrderOutput{}, fmt.Errorf("build checkout request: %w", err)
		}
		resp, err := cfg.HTTPClient.Do(req)
		if err != nil {
			outcome = "upstream_unreachable"
			return nil, GetOrderOutput{}, fmt.Errorf("lookup order: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode == http.StatusNotFound {
			outcome = "order_not_found"
			return nil, GetOrderOutput{Found: false, OrderID: input.OrderID}, nil
		}
		if resp.StatusCode != http.StatusOK {
			outcome = fmt.Sprintf("upstream_http_%d", resp.StatusCode)
			return nil, GetOrderOutput{}, fmt.Errorf("checkout lookup returned HTTP %d", resp.StatusCode)
		}

		var order policy.Order
		if err := json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&order); err != nil {
			outcome = "decode_error"
			return nil, GetOrderOutput{}, fmt.Errorf("decode order: %w", err)
		}
		return nil, GetOrderOutput{
			Found:     true,
			OrderID:   order.OrderID,
			SKU:       order.SKU,
			Quantity:  order.Quantity,
			OrderDate: order.OrderDate,
			Status:    order.Status,
		}, nil
	})

	streamable := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		started := time.Now()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"service":    "orders-mcp",
			"status":     "ok",
			"release":    cfg.Release,
			"recordedAt": time.Now().UTC().Format(time.RFC3339),
		})
		if cfg.Metrics != nil {
			cfg.Metrics.Observe(http.MethodGet, "/healthz", http.StatusOK, time.Since(started))
		}
	})
	mux.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		traceID, parentID, ok := otel.ParseTraceparent(r.Header.Get("traceparent"))
		if !ok {
			traceID = otel.NewTraceID()
		}
		ctx := context.WithValue(r.Context(), traceContextKey{}, traceContext{
			traceID:      traceID,
			parentSpanID: parentID,
		})
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		streamable.ServeHTTP(rec, r.WithContext(ctx))
		if cfg.Metrics != nil {
			cfg.Metrics.Observe(r.Method, "/mcp", rec.status, time.Since(started))
		}
	}))
	return mux
}

// statusRecorder keeps the status code the MCP handler wrote, for the request metric.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}
