package otel

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// SpanData carries only bounded structural telemetry fields.
// Question text, answer text, and HTTP headers are intentionally absent.
type SpanData struct {
	TraceID        string
	SpanID         string
	ParentSpanID   string
	Name           string
	StartTime      time.Time
	EndTime        time.Time
	AgentID        string
	Tool           string
	Outcome        string
	Model          string
	InputTokens    int
	OutputTokens   int
	Mode           string
	FallbackReason string
	Release        string
}

// Exporter sends OTLP/HTTP JSON trace batches to a private receiver.
type Exporter struct {
	endpoint    string
	serviceName string
	release     string
	client      *http.Client
}

// NewExporter creates an OTLP/HTTP JSON exporter. An empty endpoint disables network export cleanly.
func NewExporter(endpoint, serviceName, release string, client *http.Client) *Exporter {
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Second}
	}
	trimmed := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if trimmed != "" && !strings.HasSuffix(trimmed, "/v1/traces") {
		trimmed += "/v1/traces"
	}
	if release == "" {
		release = "dev"
	}
	return &Exporter{
		endpoint:    trimmed,
		serviceName: serviceName,
		release:     release,
		client:      client,
	}
}

func randomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// NewTraceID generates a 16-byte W3C trace ID.
func NewTraceID() string { return randomHex(16) }

// NewSpanID generates an 8-byte W3C span ID.
func NewSpanID() string { return randomHex(8) }

// ParseTraceparent extracts traceID and parentSpanID from a W3C traceparent header.
func ParseTraceparent(header string) (traceID, parentSpanID string, ok bool) {
	parts := strings.Split(strings.TrimSpace(header), "-")
	if len(parts) != 4 || len(parts[1]) != 32 || len(parts[2]) != 16 {
		return "", "", false
	}
	if _, err := hex.DecodeString(parts[1]); err != nil {
		return "", "", false
	}
	if _, err := hex.DecodeString(parts[2]); err != nil {
		return "", "", false
	}
	return strings.ToLower(parts[1]), strings.ToLower(parts[2]), true
}

// FormatTraceparent formats a W3C traceparent header value.
func FormatTraceparent(traceID, spanID string) string {
	return fmt.Sprintf("00-%s-%s-01", traceID, spanID)
}

type kv struct {
	Key   string   `json:"key"`
	Value anyValue `json:"value"`
}

type anyValue struct {
	StringValue *string `json:"stringValue,omitempty"`
	IntValue    *string `json:"intValue,omitempty"`
}

func strAttr(k, v string) kv {
	return kv{Key: k, Value: anyValue{StringValue: &v}}
}

func intAttr(k string, v int64) kv {
	s := fmt.Sprintf("%d", v)
	return kv{Key: k, Value: anyValue{IntValue: &s}}
}

// Export sends one span as standard OTLP/HTTP JSON (ExportTraceServiceRequest).
func (e *Exporter) Export(ctx context.Context, span SpanData) error {
	if e == nil || e.endpoint == "" {
		return nil
	}
	if span.TraceID == "" {
		span.TraceID = NewTraceID()
	}
	if span.SpanID == "" {
		span.SpanID = NewSpanID()
	}
	release := span.Release
	if release == "" {
		release = e.release
	}
	durationMs := span.EndTime.Sub(span.StartTime).Milliseconds()
	if durationMs < 0 {
		durationMs = 0
	}

	attrs := []kv{
		strAttr("agent.id", span.AgentID),
		strAttr("outcome", span.Outcome),
		intAttr("duration_ms", durationMs),
	}
	if span.Tool != "" {
		attrs = append(attrs, strAttr("tool.name", span.Tool))
	}
	if span.Model != "" {
		attrs = append(attrs, strAttr("gen_ai.request.model", span.Model))
	}
	if span.Mode != "" {
		attrs = append(attrs, strAttr("agent.mode", span.Mode))
	}
	if span.FallbackReason != "" {
		attrs = append(attrs, strAttr("agent.fallback_reason", span.FallbackReason))
	}
	attrs = append(attrs,
		intAttr("gen_ai.usage.input_tokens", int64(span.InputTokens)),
		intAttr("gen_ai.usage.output_tokens", int64(span.OutputTokens)),
	)

	spanObj := map[string]any{
		"traceId":           span.TraceID,
		"spanId":            span.SpanID,
		"name":              span.Name,
		"kind":              2, // SPAN_KIND_SERVER
		"startTimeUnixNano": fmt.Sprintf("%d", span.StartTime.UnixNano()),
		"endTimeUnixNano":   fmt.Sprintf("%d", span.EndTime.UnixNano()),
		"attributes":        attrs,
	}
	if span.ParentSpanID != "" {
		spanObj["parentSpanId"] = span.ParentSpanID
	}

	body, err := json.Marshal(map[string]any{
		"resourceSpans": []map[string]any{
			{
				"resource": map[string]any{
					"attributes": []kv{
						strAttr("service.name", e.serviceName),
						strAttr("service.version", release),
					},
				},
				"scopeSpans": []map[string]any{
					{
						"scope": map[string]any{"name": "github.com/orblane-demo/shop-agents"},
						"spans": []map[string]any{spanObj},
					},
				},
			},
		},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("otlp export returned HTTP %d", resp.StatusCode)
	}
	return nil
}
