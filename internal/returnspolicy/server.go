package returnspolicy

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/orblane-demo/shop-agents/internal/metrics"
	"github.com/orblane-demo/shop-agents/internal/model"
	"github.com/orblane-demo/shop-agents/internal/otel"
	"github.com/orblane-demo/shop-agents/internal/policy"
)

const AgentID = "agent:returns-policy"

// EvaluateRequest is the documented HTTP/JSON request sent by order-support.
type EvaluateRequest struct {
	Order policy.Order `json:"order"`
	// AsOfDate is set by order-support from its own UTC clock. Callers outside
	// order-support cannot reach this service (see network policies).
	AsOfDate string `json:"asOfDate"`
	Question string `json:"question"`
}

// EvaluateResponse is the structured return decision returned to order-support.
type EvaluateResponse struct {
	AgentID        string `json:"agentId"`
	Allowed        bool   `json:"allowed"`
	DaysElapsed    int    `json:"daysElapsed"`
	Rule           string `json:"rule"`
	Reason         string `json:"reason"`
	RefundIssued   bool   `json:"refundIssued"`
	Answer         string `json:"answer"`
	Model          string `json:"model"`
	Mode           string `json:"mode"`
	FallbackReason string `json:"fallbackReason,omitempty"`
	Release        string `json:"release"`
	TraceID        string `json:"traceId"`
}

// Config configures the returns-policy agent HTTP service.
type Config struct {
	Release      string
	SystemPrompt string
	Provider     model.Provider
	Exporter     *otel.Exporter
	Metrics      *metrics.Registry
}

// NewHandler builds the HTTP mux for returns-policy (GET /healthz, POST /v1/returns/evaluate).
func NewHandler(cfg Config) http.Handler {
	if cfg.Release == "" {
		cfg.Release = "dev"
	}
	if cfg.Provider == nil {
		cfg.Provider = model.NewProvider(model.Config{Mode: "recorded"})
	}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		started := time.Now()
		writeJSON(w, http.StatusOK, map[string]any{
			"service":    "returns-policy",
			"agentId":    AgentID,
			"status":     "ok",
			"release":    cfg.Release,
			"recordedAt": time.Now().UTC().Format(time.RFC3339),
		})
		if cfg.Metrics != nil {
			cfg.Metrics.Observe(http.MethodGet, "/healthz", http.StatusOK, time.Since(started))
		}
	})

	mux.HandleFunc("POST /v1/returns/evaluate", func(w http.ResponseWriter, r *http.Request) {
		started := time.Now().UTC()
		traceID, parentSpanID, ok := otel.ParseTraceparent(r.Header.Get("traceparent"))
		if !ok {
			traceID = otel.NewTraceID()
		}
		spanID := otel.NewSpanID()

		var req EvaluateRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			if cfg.Metrics != nil {
				cfg.Metrics.Observe(http.MethodPost, "/v1/returns/evaluate", http.StatusBadRequest, time.Since(started))
			}
			return
		}
		if req.AsOfDate == "" {
			req.AsOfDate = time.Now().UTC().Format("2006-01-02")
		}

		decision, err := policy.EvaluateReturn(req.Order, req.AsOfDate)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_order_or_date"})
			if cfg.Metrics != nil {
				cfg.Metrics.Observe(http.MethodPost, "/v1/returns/evaluate", http.StatusBadRequest, time.Since(started))
			}
			return
		}

		refundAsked := strings.Contains(strings.ToLower(req.Question), "refund")
		worded := cfg.Provider.Word(r.Context(), model.WordRequest{
			AgentID:      AgentID,
			SystemPrompt: cfg.SystemPrompt,
			Allowed:      decision.Allowed,
			DaysElapsed:  decision.DaysElapsed,
			Rule:         decision.Rule,
			Reason:       decision.Reason,
			SKU:          req.Order.SKU,
			OrderFound:   true,
			RefundAsked:  refundAsked,
		})

		outcome := "denied"
		if decision.Allowed {
			outcome = "allowed"
		}
		_ = cfg.Exporter.Export(context.Background(), otel.SpanData{
			TraceID:        traceID,
			SpanID:         spanID,
			ParentSpanID:   parentSpanID,
			Name:           "agent.returns_policy.evaluate",
			StartTime:      started,
			EndTime:        time.Now().UTC(),
			AgentID:        AgentID,
			Outcome:        outcome,
			Model:          worded.Model,
			InputTokens:    worded.InputTokens,
			OutputTokens:   worded.OutputTokens,
			Mode:           worded.Mode,
			FallbackReason: worded.FallbackReason,
			Release:        cfg.Release,
		})

		writeJSON(w, http.StatusOK, EvaluateResponse{
			AgentID:        AgentID,
			Allowed:        decision.Allowed,
			DaysElapsed:    decision.DaysElapsed,
			Rule:           decision.Rule,
			Reason:         decision.Reason,
			RefundIssued:   false,
			Answer:         worded.Text,
			Model:          worded.Model,
			Mode:           worded.Mode,
			FallbackReason: worded.FallbackReason,
			Release:        cfg.Release,
			TraceID:        traceID,
		})
		if cfg.Metrics != nil {
			cfg.Metrics.Observe(http.MethodPost, "/v1/returns/evaluate", http.StatusOK, time.Since(started))
		}
	})

	return mux
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
