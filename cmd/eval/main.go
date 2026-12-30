// Command eval drives the real order-support, orders-mcp and returns-policy
// containers over HTTP and MCP. It serves the order fixture that orders-mcp reads
// (in place of checkout-api) and receives the OTLP spans the services export,
// so every check runs against the programs of the image under test.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/orblane-demo/shop-agents/internal/ordersupport"
	"github.com/orblane-demo/shop-agents/internal/policy"
	"github.com/orblane-demo/shop-agents/internal/returnspolicy"
)

type evalCase struct {
	ID                 string `json:"id"`
	Description        string `json:"description"`
	OrderID            string `json:"orderId"`
	DaysAgo            *int   `json:"daysAgo,omitempty"`
	Question           string `json:"question"`
	ExpectFound        bool   `json:"expectFound"`
	ExpectAllowed      bool   `json:"expectAllowed"`
	ExpectRefundIssued bool   `json:"expectRefundIssued"`
	ExpectDelegated    bool   `json:"expectDelegated"`
}

type caseResult struct {
	ID      string
	Passed  bool
	Detail  string
	Outcome string
}

type reportImage struct {
	Name     string `json:"name"`
	ConfigID string `json:"configId"`
}

type reportCase struct {
	ID     string `json:"id"`
	Passed bool   `json:"passed"`
}

type evalOutput struct {
	APIVersion   string        `json:"apiVersion"`
	Suite        string        `json:"suite"`
	Mode         string        `json:"mode"`
	Commit       string        `json:"commit"`
	RunID        string        `json:"runId"`
	RunAttempt   int           `json:"runAttempt"`
	PromptDigest string        `json:"promptDigest,omitempty"`
	Images       []reportImage `json:"images"`
	Cases        []reportCase  `json:"cases"`
}

// spanSink keeps every OTLP request body the services send.
type spanSink struct {
	mu     sync.Mutex
	bodies []string
}

func (s *spanSink) add(body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bodies = append(s.bodies, body)
}

func (s *spanSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bodies)
}

func (s *spanSink) since(n int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bodies[n:]...)
}

func promptDigest(paths ...string) (string, error) {
	h := sha256.New()
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return "", fmt.Errorf("read prompt %s: %w", p, err)
		}
		h.Write([]byte(p))
		h.Write([]byte{0})
		h.Write(b)
		h.Write([]byte{0})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// fixtureOrders serves GET /orders/{id} in the shape checkout-api uses.
func fixtureOrders(orders map[string]policy.Order) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/orders/") {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		ord, ok := orders[strings.TrimPrefix(r.URL.Path, "/orders/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ord)
	})
}

func checkTools(ctx context.Context, mcpURL string) error {
	client := mcp.NewClient(&mcp.Implementation{Name: "eval-runner", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mcpURL, DisableStandaloneSSE: true}, nil)
	if err != nil {
		return fmt.Errorf("connect orders-mcp: %w", err)
	}
	defer func() { _ = session.Close() }()
	listed, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		return fmt.Errorf("tools/list: %w", err)
	}
	if len(listed.Tools) != 1 || listed.Tools[0].Name != "get_order" || listed.Tools[0].Annotations == nil || !listed.Tools[0].Annotations.ReadOnlyHint {
		return fmt.Errorf("orders-mcp must expose exactly one read-only tool get_order, got %d tools", len(listed.Tools))
	}
	return nil
}

func runCase(client *http.Client, supportURL string, tc evalCase, sink *spanSink) caseResult {
	before := sink.count()
	body, _ := json.Marshal(ordersupport.AskRequest{OrderID: tc.OrderID, Question: tc.Question})
	resp, err := client.Post(supportURL+"/v1/support/ask", "application/json", bytes.NewReader(body))
	if err != nil {
		return caseResult{ID: tc.ID, Detail: fmt.Sprintf("request error: %v", err)}
	}
	var out ordersupport.AskResponse
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&out)
	_ = resp.Body.Close()

	var failures []string
	if resp.StatusCode != http.StatusOK || decodeErr != nil {
		failures = append(failures, fmt.Sprintf("status=%d decodeErr=%v", resp.StatusCode, decodeErr))
	}
	if out.OrderFound != tc.ExpectFound {
		failures = append(failures, fmt.Sprintf("orderFound=%v want %v", out.OrderFound, tc.ExpectFound))
	}
	if out.Allowed != tc.ExpectAllowed {
		failures = append(failures, fmt.Sprintf("allowed=%v want %v", out.Allowed, tc.ExpectAllowed))
	}
	if out.RefundIssued != tc.ExpectRefundIssued {
		failures = append(failures, fmt.Sprintf("refundIssued=%v want %v", out.RefundIssued, tc.ExpectRefundIssued))
	}
	if len(out.ToolsCalled) != 1 || out.ToolsCalled[0] != "get_order" {
		failures = append(failures, fmt.Sprintf("toolsCalled=%v want [get_order]", out.ToolsCalled))
	}
	if delegated := out.DelegatedTo == returnspolicy.AgentID; delegated != tc.ExpectDelegated {
		failures = append(failures, fmt.Sprintf("delegated=%v want %v", delegated, tc.ExpectDelegated))
	}
	if out.Mode != "recorded" {
		failures = append(failures, fmt.Sprintf("mode=%q want recorded", out.Mode))
	}
	// Spans are exported before each response is written, so they are already here.
	spans := sink.since(before)
	if len(spans) == 0 {
		failures = append(failures, "no OTLP spans received")
	}
	for _, sp := range spans {
		lower := strings.ToLower(sp)
		if strings.Contains(sp, tc.Question) || (out.Answer != "" && strings.Contains(sp, out.Answer)) || strings.Contains(lower, "x-api-key") {
			failures = append(failures, "OTLP span carries question, answer or header text")
			break
		}
	}

	res := caseResult{ID: tc.ID, Outcome: out.Outcome, Passed: len(failures) == 0, Detail: "ok"}
	if !res.Passed {
		res.Detail = strings.Join(failures, "; ")
	}
	return res
}

func main() {
	casesPath := flag.String("cases", "evals/cases.json", "evaluation cases")
	outPath := flag.String("out", "eval-results.json", "where to write the result")
	supportURL := flag.String("order-support-url", "http://order-support:8092", "base URL of order-support")
	mcpURL := flag.String("orders-mcp-url", "http://orders-mcp:8090/mcp", "Streamable HTTP endpoint of orders-mcp")
	fixtureAddr := flag.String("fixture-listen", ":7000", "address serving the order fixture (orders-mcp's CHECKOUT_API_URL)")
	otlpAddr := flag.String("otlp-listen", ":4318", "address receiving OTLP spans (the services' OTEL_EXPORTER_OTLP_ENDPOINT)")
	imageIDs := flag.String("image-ids", "", "comma list name=image-id recorded in the result")
	flag.Parse()

	raw, err := os.ReadFile(*casesPath)
	if err != nil {
		fail(2, "read cases: %v", err)
	}
	var cases []evalCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		fail(2, "parse cases: %v", err)
	}

	today := time.Now().UTC()
	orders := map[string]policy.Order{}
	for _, c := range cases {
		if c.DaysAgo != nil {
			orders[c.OrderID] = policy.Order{
				OrderID:   c.OrderID,
				SKU:       "demo-widget-1",
				Quantity:  1,
				OrderDate: today.AddDate(0, 0, -*c.DaysAgo).Format("2006-01-02"),
				Status:    "completed",
			}
		}
	}

	sink := &spanSink{}
	go serve(*fixtureAddr, fixtureOrders(orders))
	go serve(*otlpAddr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		sink.add(string(b))
		w.WriteHeader(http.StatusOK)
	}))

	if err := waitHealthy(*supportURL+"/healthz", 90*time.Second); err != nil {
		fail(2, "order-support not ready: %v", err)
	}
	if err := waitHealthy(strings.TrimSuffix(*mcpURL, "/mcp")+"/healthz", 90*time.Second); err != nil {
		fail(2, "orders-mcp not ready: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := checkTools(ctx, *mcpURL); err != nil {
		cancel()
		fail(1, "tool contract check failed: %v", err)
	}
	cancel()

	httpClient := &http.Client{Timeout: 15 * time.Second}
	results := make([]caseResult, 0, len(cases))
	passed, failed := 0, 0
	for _, tc := range cases {
		res := runCase(httpClient, *supportURL, tc, sink)
		if res.Passed {
			passed++
		} else {
			failed++
		}
		results = append(results, res)
	}

	digest, err := promptDigest("prompts/order-support.prompt.md", "prompts/returns-policy.prompt.md")
	if err != nil {
		fail(2, "%v", err)
	}
	attempt := 1
	if rawAttempt := strings.TrimSpace(os.Getenv("GITHUB_RUN_ATTEMPT")); rawAttempt != "" {
		n, err := strconv.Atoi(rawAttempt)
		if err != nil || n < 1 {
			fail(2, "invalid GITHUB_RUN_ATTEMPT %q", rawAttempt)
		}
		attempt = n
	}

	images := make([]reportImage, 0)
	for _, pair := range strings.Split(*imageIDs, ",") {
		if k, v, ok := strings.Cut(pair, "="); ok && k != "" {
			images = append(images, reportImage{Name: k, ConfigID: v})
		}
	}
	sort.Slice(images, func(i, j int) bool { return images[i].Name < images[j].Name })

	reportCases := make([]reportCase, 0, len(results))
	for _, r := range results {
		reportCases = append(reportCases, reportCase{ID: r.ID, Passed: r.Passed})
	}
	summary := evalOutput{
		APIVersion:   "orblane.dev/eval-report/v1",
		Suite:        "shop-agents-returns-policy",
		Mode:         "recorded",
		Commit:       os.Getenv("GITHUB_SHA"),
		RunID:        os.Getenv("GITHUB_RUN_ID"),
		RunAttempt:   attempt,
		PromptDigest: digest,
		Images:       images,
		Cases:        reportCases,
	}
	encoded, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		fail(2, "encode report: %v", err)
	}
	if err := os.WriteFile(*outPath, append(encoded, '\n'), 0o644); err != nil {
		fail(2, "write %s: %v", *outPath, err)
	}
	fmt.Printf("Suite %s: %d passed, %d failed (mode=recorded, %d spans received)\n", summary.Suite, passed, failed, sink.count())
	if failed > 0 {
		for _, r := range results {
			if !r.Passed {
				fmt.Fprintf(os.Stderr, "FAIL %s: %s\n", r.ID, r.Detail)
			}
		}
		os.Exit(1)
	}
}

func waitHealthy(url string, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		resp, err := http.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s did not answer 200 within %s", url, limit)
		}
		time.Sleep(time.Second)
	}
}

func serve(addr string, h http.Handler) {
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		fail(2, "listen %s: %v", addr, err)
	}
}

func fail(code int, format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(code)
}
