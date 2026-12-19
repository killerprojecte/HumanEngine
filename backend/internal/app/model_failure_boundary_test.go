package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability/logdelivery"
	"github.com/killerprojecte/HumanEngine/backend/internal/providertransport"
	"github.com/killerprojecte/HumanEngine/backend/internal/scheduler"
)

type diagnosticFixtureCredentials string

func (v diagnosticFixtureCredentials) Resolve(context.Context, providertransport.Provider) (string, error) {
	return string(v), nil
}

type diagnosticFixtureTransport struct {
	target    *url.URL
	transport http.RoundTripper
}

func (t diagnosticFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.URL.Host = t.target.Host
	clone.URL.Scheme = t.target.Scheme
	return t.transport.RoundTrip(clone)
}

// Exercise the provider over a real HTTP server, the model scheduler and the
// real log sink backing the Logs page. Never send a real provider request.
func TestModelFailureProviderToRetainedLog(t *testing.T) {
	const secret, prompt, rid = "private-synthetic-credential", "synthetic-chat-text", "req_8f5ce087f62642d389bfdea5047c2754"
	tests := []struct {
		name, role, protocol, mode, body, ct string
		status                               int
		sdk                                  bool
		want                                 []string
	}{
		{"routed", "planner", "openai-responses", "", "{\"error\":{\"code\":\"unsupported_parameter\",\"type\":\"invalid_request_error\",\"message\":\"Unsupported parameter: 'temperature' synthetic-chat-text private-synthetic-credential\"}}", "application/json", 400, false, []string{"provider_http_400", "unsupported_parameter", "temperature", "unsupported"}},
		{"single-sdk", "replyer", "openai-chat", "single", `{"error":{"code":"insufficient_quota","message":"You exceeded your quota: synthetic-chat-text"}}`, "application/json", 429, true, []string{"provider_http_429", "insufficient_quota"}},
		{"embedding", "embedding", "openai-responses", "embedding", `{"error":{"type":"server_error","message":"service unavailable https://name:demo@example.invalid?token=private-synthetic-credential"}}`, "application/json", 503, false, []string{"provider_http_503", "server_error", "service unavailable"}},
		{"list", "models", "openai-chat", "list", "<html>synthetic-chat-text private-synthetic-credential</html>", "text/html", 502, true, []string{"provider_http_502", "non-JSON error body"}},
		{"SSE-error", "planner", "openai-chat", "", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}]}\n\nevent: error\ndata: {\"code\":\"invalid_tool_call\",\"type\":\"error\",\"message\":\"No tool output found for tool call_id synthetic-chat-text\"}\n\n", "text/event-stream", 200, false, []string{"provider_stream_upstream_error", "invalid_tool_call", "SSE frame #2", "No tool output found for tool call_id"}},
		{"SSE-failed", "learner", "openai-responses", "", "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"server_error\",\"message\":\"service unavailable synthetic-chat-text\"}}}\n\n", "text/event-stream", 200, true, []string{"provider_stream_upstream_error", "server_error", "SSE frame #1", "response.failed"}},
		{"invalid-stream", "planner", "openai-responses", "", "data: not-json synthetic-chat-text\n\n", "text/event-stream", 200, false, []string{"provider_stream_invalid_json", "SSE frame #1"}},
		{"unknown-body", "planner", "openai-chat", "", `{"error":{"type":"private-synthetic-credential","code":"synthetic-chat-text","message":"private reply: synthetic-chat-text","param":"sk-test"}}`, "application/json", 400, false, []string{"provider_http_400", "Provider message omitted by diagnostics redaction or size limit"}},
		{"message-only-400", "learner", "openai-responses", "", `{"message":"Invalid type for 'input[0].content': expected 'input_text', got 'audio'."}`, "application/json", 400, false, []string{"provider_http_400", "Invalid type for 'input[0].content': expected 'input_text', got 'audio'."}},
		{"proxy-custom-429", "planner", "openai-chat", "", `{"error":{"message":"Upstream account pool is warming up; retry after 30s"}}`, "application/json", 429, true, []string{"provider_http_429", "Upstream account pool is warming up; retry after 30s"}},
		{"proxy-chinese", "planner", "openai-chat", "", `{"detail":{"error":"上游连接池尚未初始化，预计 30 秒后就绪"}}`, "application/json", 503, false, []string{"provider_http_503", "上游连接池尚未初始化，预计 30 秒后就绪"}},
		{"invalid-json-detail", "replyer", "openai-chat", "single", `{"detail":[{"loc":["body",17],"msg":"JSON decode error: expected a property name at byte 17","input":"synthetic-chat-text"}]}`, "application/json", 422, false, []string{"provider_http_422", "JSON decode error: expected a property name at byte 17"}},
		{"redact-with-reason-401", "planner", "openai-chat", "", `{"error":{"message":"Account suspended; supplied credential was private-synthetic-credential. Endpoint https://user:semicolon@example.invalid/a?token=secret-url. Authorization: Bearer synthetic-other-bearer; retain this clue."}}`, "application/json", 401, false, []string{"provider_http_401", "Account suspended", "retain this clue"}},
		{"plain-proxy", "models", "openai-chat", "list", `Model catalog temporarily unavailable on this route; retry after 2s.`, "text/plain", 502, false, []string{"provider_http_502", "Model catalog temporarily unavailable on this route; retry after 2s."}},
		{"SSE-unnamed-chat-error", "replyer", "openai-chat", "", "data: {\"type\":\"error\",\"message\":\"Provider dropped session because the account was rotated\",\"prompt\":\"synthetic-chat-text\"}\n\n", "text/event-stream", 200, false, []string{"SSE frame #1", "Provider dropped session because the account was rotated"}},
		{"SSE-explicit-plain", "planner", "openai-responses", "", "event: error\ndata: Connection closed by upstream after 15 seconds; input prompt: synthetic-chat-text\n\n", "text/event-stream", 200, false, []string{"SSE frame #1", "Connection closed by upstream after 15 seconds"}},
		{"successful-http-error-envelope", "learner", "openai-responses", "", `{"status":"failed","error":{"message":"Model deployment was paused by the provider"}}`, "application/json", 200, false, []string{"Model deployment was paused by the provider"}},
		{"embedding-http-error-envelope", "embedding", "openai-responses", "embedding", `{"error":{"message":"Embedding endpoint rejected batches containing mixed modalities"}}`, "application/json", 200, false, []string{"Embedding endpoint rejected batches containing mixed modalities"}},
		{"retry-recovered", "planner", "openai-chat", "retry", `{"error":{"code":"rate_limit_exceeded"}}`, "application/json", 429, true, []string{"provider_http_429", "rate_limit_exceeded", `"status":"retrying"`, `"attempt":1`, `"delayMs":1000`}},
		{"short-deadline-headers", "planner", "openai-chat", "slow", "", "application/json", 429, true, []string{"provider_http_429", `"retryable":true`}},
		{"broken-body", "planner", "openai-chat", "broken", "", "application/json", 200, false, []string{"provider_request_failed", "Unexpected end of response body"}},
		{"cancel", "planner", "openai-chat", "cancel", "", "", 0, false, []string{"request_cancelled", `"status":"cancelled"`}},
		{"timeout", "planner", "openai-chat", "timeout", "", "", 0, false, []string{"provider_timeout", `"status":"failed"`}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if tc.mode == "retry" && n == 2 {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"success"}}]}`)
					return
				}
				_, _ = io.Copy(io.Discard, r.Body)
				if tc.mode == "cancel" || tc.mode == "timeout" {
					if tc.mode == "cancel" {
						cancel()
					}
					select {
					case <-r.Context().Done():
					case <-time.After(2 * time.Second):
					}
					return
				}
				if tc.mode == "retry" {
					w.Header().Set("Retry-After", "1")
				}
				w.Header().Set("x-request-id", rid)
				w.Header().Set("Content-Type", tc.ct)
				if tc.mode == "broken" {
					w.Header().Set("Content-Length", "999")
				}
				w.WriteHeader(tc.status)
				if tc.mode == "slow" {
					w.(http.Flusher).Flush()
					select {
					case <-r.Context().Done():
					case <-time.After(2 * time.Second):
					}
					return
				}
				if tc.mode == "broken" {
					_, _ = io.WriteString(w, `{"`)
					return
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			h := server.Client()
			base := server.URL
			if tc.sdk {
				base = "https://api.openai.com/v1"
				target, _ := url.Parse(server.URL)
				h = &http.Client{Transport: diagnosticFixtureTransport{target, http.DefaultTransport}}
			}
			logs := observability.NewStoreLogger(observability.StoreLoggerOptions{Database: ":memory:", Registry: logdelivery.NewRegistry(new(applicationLogBuffer))})
			app := &Application{options: Options{Logs: logs}}
			retries, timeout := 0., 5000.
			if tc.mode == "retry" {
				retries = 1
			}
			if tc.mode == "timeout" || tc.mode == "slow" {
				timeout = 150
			}
			policy, err := modelservice.New(modelservice.Config{Providers: []modelservice.Provider{{ID: "p", Protocol: tc.protocol, RetryCount: &retries, TimeoutMS: &timeout}}, Models: []modelservice.Model{{ID: "m", ProviderID: "p", APIModelName: "fixture-api", Capabilities: []string{"text", "embedding"}}}, Routes: []modelservice.Route{{Role: tc.role, OrderedModelIDs: []string{"m"}}}}, modelservice.Options{Scheduler: scheduler.NewModelScheduler(), Observe: app.observeModel})
			if err != nil {
				t.Fatal(err)
			}
			m := &providertransport.NativeModels{Client: &providertransport.Client{HTTP: h, Credentials: diagnosticFixtureCredentials(secret), Budgets: providertransport.ExplicitOff{}}, Policy: policy, Providers: map[string]providertransport.Provider{"p": {ID: "p", Protocol: tc.protocol, BaseURL: base}}}
			ctx = modelservice.WithDiagnosticScope(ctx, modelservice.DiagnosticScope{Stage: "stage-test", TurnID: "demo-turn"})
			switch tc.mode {
			case "embedding":
				_, err = m.Embeddings(ctx, providertransport.EmbeddingModel{ID: "m", ProviderID: "p", APIModelName: "fixture-api"}, []string{prompt})
			case "list":
				_, err = m.ListModels(ctx, "p")
			default:
				_, err = m.Complete(ctx, providertransport.CompletionRequest{Role: tc.role, SingleAttempt: tc.mode == "single", Messages: []*providertransport.Message{{Visible: map[string]any{"role": "user", "content": prompt}}}})
			}
			kind := "model.failed"
			if tc.mode == "retry" {
				kind = "model.retry"
				if err != nil || calls.Load() != 2 {
					t.Fatalf("retry: error=%v calls=%d", err, calls.Load())
				}
			} else if err == nil || calls.Load() != 1 {
				t.Fatalf("error=%v requests=%d", err, calls.Load())
			}
			if err := m.CloseAndWait(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := logs.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			var rows []map[string]any
			raw := logs.RetainedJSON()
			if err := json.Unmarshal(raw, &rows); err != nil {
				t.Fatal(err)
			}
			failed := 0
			for _, row := range rows {
				if tc.mode == "retry" && row["code"] == "model.failed" {
					t.Fatal("recovered attempt recorded as a terminal failure", row)
				}
				if row["code"] != kind {
					continue
				}
				failed++
				b, _ := json.Marshal(row)
				line := string(b)
				for _, v := range append([]string{`"providerId":"p"`, `"stage":"stage-test"`, `"turnId":"demo-turn"`, `"role":"` + tc.role + `"`}, tc.want...) {
					if !strings.Contains(line, v) {
						t.Errorf("missing %s in %s", v, line)
					}
				}
				if upstream, _ := row["upstreamMessage"].(string); upstream != "" {
					root, _ := row["rootCause"].(map[string]any)
					message, _ := root["errorMessage"].(string)
					if !strings.Contains(message, upstream) {
						t.Errorf("expanded root cause omitted upstream message: %s", line)
					}
					if err != nil && strings.Contains(err.Error(), upstream) {
						t.Errorf("log-only text appeared in public error: %v", err)
					}
				} else if tc.name == "proxy-custom-429" || tc.name == "proxy-chinese" || tc.name == "message-only-400" || tc.name == "plain-proxy" {
					t.Errorf("no structured upstreamMessage: %s", line)
				}
				if tc.status != 0 && !strings.Contains(line, rid) {
					t.Errorf("missing upstream ID in %s", line)
				}
			}
			if failed != 1 {
				t.Errorf("got %d root failures: %s", failed, raw)
			}
			for _, bad := range []string{secret, prompt, "example.invalid", "sk-test", "synthetic-other-bearer", "secret-url", "semicolon"} {
				if strings.Contains(string(raw), bad) || (err != nil && strings.Contains(err.Error(), bad)) {
					t.Errorf("sensitive fixture leaked %s", bad)
				}
			}
		})
	}
}
