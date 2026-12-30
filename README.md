# shop-agents

Three small Go programs for the Brightwave Demo Shop's automated return-policy assistant:

- `cmd/orders-mcp` — Read-only MCP Streamable HTTP server exposing one tool, `get_order`, backed by `checkout-api` (`GET /orders/{id}`).
- `cmd/returns-policy` — Applies Brightwave Shop's 30-day return policy (day 30 included) in Go code and explains the rule via `POST /v1/returns/evaluate`.
- `cmd/order-support` — Looks up a test order via `orders-mcp`, calls `returns-policy` over documented HTTP/JSON, and explains the decision via `POST /v1/support/ask`.

## Safety and cost controls

- **Code decides, model words:** `internal/policy` computes return eligibility (`days <= 30`) and enforces `refundIssued = false`. Neither agent can issue a refund or override the policy window.
- **Bounded model calls:** Defaults to `MODEL_MODE=recorded` (zero cost). Optional `MODEL_MODE=anthropic` reads its key from `ANTHROPIC_API_KEY_FILE`, performs at most one call per question with zero retries, enforces `DAILY_MODEL_CALL_LIMIT` (default 6 per agent), and honors `MODEL_STOP_SWITCH` / `MODEL_STOP_FILE`. Any limit, outage, or missing key falls back to a recorded reply and records the reason in both the response and trace.
- **Redacted OpenTelemetry traces:** Exports OTLP/HTTP spans carrying trace ID, parent span, agent ID, tool, outcome, duration, model, token counts, mode, and release — never question text, answer text, or HTTP headers.

## Run locally

```bash
go test -race ./...
```

The evaluation drives the three running services, so it runs after they start. The CI workflow (`.github/workflows/ci.yml`, job `evaluate`) builds the three images, starts them on a private network with a fixture checkout and an OTLP receiver, and runs `cmd/eval` against them. The result records each image ID, and the publish job pushes only that image.
