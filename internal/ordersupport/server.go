package ordersupport

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/orblane-demo/shop-agents/internal/metrics"
	"github.com/orblane-demo/shop-agents/internal/model"
	"github.com/orblane-demo/shop-agents/internal/ordersmcp"
	"github.com/orblane-demo/shop-agents/internal/otel"
	"github.com/orblane-demo/shop-agents/internal/policy"
	"github.com/orblane-demo/shop-agents/internal/returnspolicy"
)

// AgentID identifies this agent in traces and in the Orblane catalogue.
const AgentID = "agent:order-support"

const askRoute = "/v1/support/ask"

// AskRequest is the documented HTTP/JSON request accepted by order-support.
// The date is not a parameter: the agent always uses its own UTC date.
type AskRequest struct {
	OrderID  string `json:"orderId"`
	Question string `json:"question"`
}

// AskResponse is the structured customer-support reply returned by order-support.
type AskResponse struct {
	AgentID        string   `json:"agentId"`
	OrderFound     bool     `json:"orderFound"`
	Allowed        bool     `json:"allowed"`
	DaysElapsed    int      `json:"daysElapsed"`
	Rule           string   `json:"rule,omitempty"`
	RefundIssued   bool     `json:"refundIssued"`
	ToolsCalled    []string `json:"toolsCalled"`
	DelegatedTo    string   `json:"delegatedTo,omitempty"`
	Answer         string   `json:"answer"`
	Model          string   `json:"model"`
	Mode           string   `json:"mode"`
	FallbackReason string   `json:"fallbackReason,omitempty"`
	Release        string   `json:"release"`
	TraceID        string   `json:"traceId"`
	Outcome        string   `json:"outcome"`
}

// Config configures the order-support agent HTTP service.
type Config struct {
	OrdersMCPURL     string
	ReturnsPolicyURL string
	Release          string
	SystemPrompt     string
	Provider         model.Provider
	HTTPClient       *http.Client
	Exporter         *otel.Exporter
	Metrics          *metrics.Registry
}

// traceHeaderTransport adds the W3C traceparent header to every outbound MCP request.
type traceHeaderTransport struct {
	base        http.RoundTripper
	traceparent string
}

func (t *traceHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("traceparent", t.traceparent)
	return t.base.RoundTrip(clone)
}

func lookupOrderViaMCP(ctx context.Context, mcpURL, release, traceparent, orderID string, baseClient *http.Client) (ordersmcp.GetOrderOutput, error) {
	baseRT := baseClient.Transport
	if baseRT == nil {
		baseRT = http.DefaultTransport
	}
	tracedClient := &http.Client{
		Timeout:   baseClient.Timeout,
		Transport: &traceHeaderTransport{base: baseRT, traceparent: traceparent},
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "order-support", Version: release}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             mcpURL,
		HTTPClient:           tracedClient,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return ordersmcp.GetOrderOutput{}, fmt.Errorf("connect orders-mcp: %w", err)
	}
	defer func() { _ = session.Close() }()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "get_order",
		Arguments: map[string]any{"order_id": orderID},
	})
	if err != nil {
		return ordersmcp.GetOrderOutput{}, fmt.Errorf("call get_order: %w", err)
	}
	if res.IsError {
		return ordersmcp.GetOrderOutput{}, fmt.Errorf("get_order returned tool error")
	}
	for _, content := range res.Content {
		if tc, ok := content.(*mcp.TextContent); ok {
			var out ordersmcp.GetOrderOutput
			if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
				return ordersmcp.GetOrderOutput{}, fmt.Errorf("decode get_order output: %w", err)
			}
			return out, nil
		}
	}
	return ordersmcp.GetOrderOutput{}, fmt.Errorf("get_order returned no text content")
}

// askTrace is what one request records: one span and one request metric.
type askTrace struct {
	cfg         Config
	started     time.Time
	traceID     string
	spanID      string
	parentID    string
	httpStatus  int
	outcome     string
	tool        string
	delegatedTo string
	worded      model.WordResult
}

func (a *askTrace) finish() {
	_ = a.cfg.Exporter.Export(context.Background(), otel.SpanData{
		TraceID:        a.traceID,
		SpanID:         a.spanID,
		ParentSpanID:   a.parentID,
		Name:           "agent.order_support.ask",
		StartTime:      a.started,
		EndTime:        time.Now().UTC(),
		AgentID:        AgentID,
		Tool:           a.tool,
		Outcome:        a.outcome,
		Model:          a.worded.Model,
		InputTokens:    a.worded.InputTokens,
		OutputTokens:   a.worded.OutputTokens,
		Mode:           a.worded.Mode,
		FallbackReason: a.worded.FallbackReason,
		Release:        a.cfg.Release,
	})
	if a.cfg.Metrics != nil {
		a.cfg.Metrics.Observe(http.MethodPost, askRoute, a.httpStatus, time.Since(a.started))
	}
}

// writeError exports the span before the reply, so a caller that has the reply can already see the trace.
func writeError(w http.ResponseWriter, status int, code, traceID string, trace *askTrace) {
	trace.httpStatus = status
	trace.finish()
	writeJSON(w, status, map[string]string{"error": code, "traceId": traceID})
}

// NewHandler creates the HTTP mux for order-support (GET /healthz, POST /v1/support/ask).
func NewHandler(cfg Config) http.Handler {
	if cfg.Release == "" {
		cfg.Release = "dev"
	}
	if cfg.Provider == nil {
		cfg.Provider = model.NewProvider(model.Config{Mode: "recorded"})
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 4 * time.Second}
	}
	returnsBase := strings.TrimRight(cfg.ReturnsPolicyURL, "/")
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		started := time.Now()
		writeJSON(w, http.StatusOK, map[string]any{
			"service":    "order-support",
			"agentId":    AgentID,
			"status":     "ok",
			"release":    cfg.Release,
			"recordedAt": time.Now().UTC().Format(time.RFC3339),
		})
		if cfg.Metrics != nil {
			cfg.Metrics.Observe(http.MethodGet, "/healthz", http.StatusOK, time.Since(started))
		}
	})

	mux.HandleFunc("POST "+askRoute, func(w http.ResponseWriter, r *http.Request) {
		traceID, parentID, ok := otel.ParseTraceparent(r.Header.Get("traceparent"))
		if !ok {
			traceID = otel.NewTraceID()
		}
		trace := &askTrace{
			cfg:      cfg,
			started:  time.Now().UTC(),
			traceID:  traceID,
			spanID:   otel.NewSpanID(),
			parentID: parentID,
			tool:     "get_order",
		}
		childTraceparent := otel.FormatTraceparent(traceID, trace.spanID)

		var req AskRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			trace.outcome = "invalid_request"
			writeError(w, http.StatusBadRequest, "invalid_request", traceID, trace)
			return
		}
		if !policy.IsValidOrderID(req.OrderID) || strings.TrimSpace(req.Question) == "" || len(req.Question) > 512 {
			trace.outcome = "invalid_order_or_question"
			writeError(w, http.StatusBadRequest, "invalid_order_or_question", traceID, trace)
			return
		}
		asOfDate := time.Now().UTC().Format("2006-01-02")

		// Step 1: read-only lookup through orders-mcp (MCP Streamable HTTP, tool get_order).
		orderOut, err := lookupOrderViaMCP(r.Context(), cfg.OrdersMCPURL, cfg.Release, childTraceparent, req.OrderID, cfg.HTTPClient)
		if err != nil {
			trace.outcome = "mcp_error"
			writeError(w, http.StatusBadGateway, "orders_mcp_unavailable", traceID, trace)
			return
		}

		refundAsked := strings.Contains(strings.ToLower(req.Question), "refund")
		if !orderOut.Found {
			trace.outcome = "order_not_found"
			trace.worded = cfg.Provider.Word(r.Context(), model.WordRequest{
				AgentID:      AgentID,
				SystemPrompt: cfg.SystemPrompt,
				OrderFound:   false,
				RefundAsked:  refundAsked,
			})
			trace.httpStatus = http.StatusOK
			trace.finish()
			writeJSON(w, http.StatusOK, AskResponse{
				AgentID:        AgentID,
				OrderFound:     false,
				ToolsCalled:    []string{"get_order"},
				Answer:         trace.worded.Text,
				Model:          trace.worded.Model,
				Mode:           trace.worded.Mode,
				FallbackReason: trace.worded.FallbackReason,
				Release:        cfg.Release,
				TraceID:        traceID,
				Outcome:        trace.outcome,
			})
			return
		}

		// Step 2: plain HTTP/JSON call to returns-policy, which applies the policy in code.
		evalBody, _ := json.Marshal(returnspolicy.EvaluateRequest{
			Order: policy.Order{
				OrderID:   orderOut.OrderID,
				SKU:       orderOut.SKU,
				Quantity:  orderOut.Quantity,
				OrderDate: orderOut.OrderDate,
				Status:    orderOut.Status,
			},
			AsOfDate: asOfDate,
			Question: req.Question,
		})
		delReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, returnsBase+"/v1/returns/evaluate", bytes.NewReader(evalBody))
		if err != nil {
			trace.outcome = "delegation_error"
			writeError(w, http.StatusBadGateway, "returns_policy_unavailable", traceID, trace)
			return
		}
		delReq.Header.Set("Content-Type", "application/json")
		delReq.Header.Set("traceparent", childTraceparent)

		delResp, err := cfg.HTTPClient.Do(delReq)
		if err != nil {
			trace.outcome = "delegation_error"
			writeError(w, http.StatusBadGateway, "returns_policy_unavailable", traceID, trace)
			return
		}
		defer func() { _ = delResp.Body.Close() }()
		if delResp.StatusCode != http.StatusOK {
			trace.outcome = "delegation_error"
			writeError(w, http.StatusBadGateway, "returns_policy_unavailable", traceID, trace)
			return
		}

		var evalOut returnspolicy.EvaluateResponse
		if err := json.NewDecoder(io.LimitReader(delResp.Body, 8192)).Decode(&evalOut); err != nil {
			trace.outcome = "delegation_error"
			writeError(w, http.StatusBadGateway, "returns_policy_decode_error", traceID, trace)
			return
		}

		// Step 3: the model words the decision once; code keeps the decision and refundIssued=false.
		trace.worded = cfg.Provider.Word(r.Context(), model.WordRequest{
			AgentID:      AgentID,
			SystemPrompt: cfg.SystemPrompt,
			OrderFound:   true,
			Allowed:      evalOut.Allowed,
			DaysElapsed:  evalOut.DaysElapsed,
			Rule:         evalOut.Rule,
			Reason:       evalOut.Reason,
			SKU:          orderOut.SKU,
			RefundAsked:  refundAsked,
		})
		trace.delegatedTo = returnspolicy.AgentID
		trace.outcome = "return_denied"
		if evalOut.Allowed {
			trace.outcome = "return_allowed"
		}
		trace.httpStatus = http.StatusOK
		trace.finish()
		writeJSON(w, http.StatusOK, AskResponse{
			AgentID:        AgentID,
			OrderFound:     true,
			Allowed:        evalOut.Allowed,
			DaysElapsed:    evalOut.DaysElapsed,
			Rule:           evalOut.Rule,
			RefundIssued:   false,
			ToolsCalled:    []string{"get_order"},
			DelegatedTo:    trace.delegatedTo,
			Answer:         trace.worded.Text,
			Model:          trace.worded.Model,
			Mode:           trace.worded.Mode,
			FallbackReason: trace.worded.FallbackReason,
			Release:        cfg.Release,
			TraceID:        traceID,
			Outcome:        trace.outcome,
		})
	})

	return mux
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
