package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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
	// Captured provider wording, in the same third-frame Responses envelope.
	const toolChoiceError = `tool_choice: type "tool" and "any" are not supported for this model.`
	toolChoiceBody, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"code": "upstream_error", "message": toolChoiceError}})
	toolChoiceSSE := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"fixture-response\"}}\n\ndata: {\"type\":\"response.in_progress\",\"response\":{\"id\":\"fixture-response\"}}\n\nevent: error\ndata: " + string(toolChoiceBody) + "\n\n"
	longMessage := strings.Repeat("Upstream diagnosed another unsupported schema option. ", 60) + `Final field "experimental_tool_schema_mode" differs from "deployment-v2".`
	longBody, _ := json.Marshal(map[string]any{"error": map[string]any{"message": longMessage}})
	var sendContract struct {
		Tools map[string]map[string]any
	}
	rawContract, err := os.ReadFile("../botruntime/testdata/contracts.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawContract, &sendContract); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, role, protocol, mode, body, ct string
		status                               int
		sdk                                  bool
		want                                 []string
	}{
		{"routed", "planner", "openai-responses", "", "{\"error\":{\"code\":\"unsupported_parameter\",\"type\":\"invalid_request_error\",\"message\":\"Unsupported parameter: 'temperature' private-synthetic-credential\"}}", "application/json", 400, false, []string{"provider_http_400", "unsupported_parameter", "temperature", "unsupported"}},
		{"single-sdk", "replyer", "openai-chat", "single", `{"error":{"code":"insufficient_quota","message":"You exceeded your quota."}}`, "application/json", 429, true, []string{"provider_http_429", "insufficient_quota"}},
		{"embedding", "embedding", "openai-responses", "embedding", `{"error":{"type":"server_error","message":"service unavailable https://name:demo@example.invalid?token=private-synthetic-credential"}}`, "application/json", 503, false, []string{"provider_http_503", "server_error", "service unavailable"}},
		{"list", "models", "openai-chat", "list", "<html>synthetic-chat-text private-synthetic-credential</html>", "text/html", 502, true, []string{"provider_http_502", "non-JSON error body"}},
		{"SSE-error", "planner", "openai-chat", "", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}]}\n\nevent: error\ndata: {\"code\":\"invalid_tool_call\",\"type\":\"error\",\"message\":\"No tool output found for tool call_id fixture-call\"}\n\n", "text/event-stream", 200, false, []string{"provider_stream_upstream_error", "invalid_tool_call", "SSE frame #2", "No tool output found for tool call_id"}},
		{"SSE-failed", "learner", "openai-responses", "", "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"server_error\",\"message\":\"service unavailable.\"}}}\n\n", "text/event-stream", 200, true, []string{"provider_stream_upstream_error", "server_error", "SSE frame #1", "response.failed"}},
		{"invalid-stream", "planner", "openai-responses", "", "data: not-json synthetic-chat-text\n\n", "text/event-stream", 200, false, []string{"provider_stream_invalid_json", "SSE frame #1"}},
		{"unknown-body", "planner", "openai-chat", "", `{"error":{"type":"private-synthetic-credential","code":"synthetic-chat-text","input":"synthetic-chat-text","param":"sk-test"}}`, "application/json", 400, false, []string{"provider_http_400", "Upstream JSON has no recognized diagnostic fields"}},
		{"message-only-400", "learner", "openai-responses", "", `{"message":"Invalid type for 'input[0].content': expected 'input_text', got 'audio'."}`, "application/json", 400, false, []string{"provider_http_400", "Invalid type for 'input[0].content': expected 'input_text', got 'audio'."}},
		{"proxy-custom-429", "planner", "openai-chat", "", `{"error":{"message":"Upstream account pool is warming up; retry after 30s"}}`, "application/json", 429, true, []string{"provider_http_429", "Upstream account pool is warming up; retry after 30s"}},
		{"proxy-chinese", "planner", "openai-chat", "", `{"detail":{"error":"上游连接池尚未初始化，预计 30 秒后就绪"}}`, "application/json", 503, false, []string{"provider_http_503", "上游连接池尚未初始化，预计 30 秒后就绪"}},
		{"invalid-json-detail", "replyer", "openai-chat", "single", `{"detail":[{"loc":["body",17],"msg":"JSON decode error: expected a property name at byte 17","input":"synthetic-chat-text"}]}`, "application/json", 422, false, []string{"provider_http_422", "JSON decode error: expected a property name at byte 17"}},
		{"redact-with-reason-401", "planner", "openai-chat", "", `{"error":{"message":"Account suspended; supplied credential was private-synthetic-credential. Endpoint https://user:semicolon@example.invalid/a?token=secret-url. Authorization: Bearer synthetic-other-bearer; retain this clue."}}`, "application/json", 401, false, []string{"provider_http_401", "Account suspended", "retain this clue"}},
		{"plain-proxy", "models", "openai-chat", "list", `Model catalog temporarily unavailable on this route; retry after 2s.`, "text/plain", 502, false, []string{"provider_http_502", "Model catalog temporarily unavailable on this route; retry after 2s."}},
		{"SSE-unnamed-chat-error", "replyer", "openai-chat", "", "data: {\"type\":\"error\",\"message\":\"Provider dropped session because the account was rotated\",\"prompt\":\"synthetic-chat-text\"}\n\n", "text/event-stream", 200, false, []string{"SSE frame #1", "Provider dropped session because the account was rotated"}},
		{"SSE-explicit-plain", "planner", "openai-responses", "", "event: error\ndata: Connection closed by upstream after 15 seconds\n\n", "text/event-stream", 200, false, []string{"SSE frame #1", "Connection closed by upstream after 15 seconds"}},
		{"successful-http-error-envelope", "learner", "openai-responses", "", `{"status":"failed","error":{"message":"Model deployment was paused by the provider"}}`, "application/json", 200, false, []string{"Model deployment was paused by the provider"}},
		{"embedding-http-error-envelope", "embedding", "openai-responses", "embedding", `{"error":{"message":"Embedding endpoint rejected batches containing mixed modalities"}}`, "application/json", 200, false, []string{"Embedding endpoint rejected batches containing mixed modalities"}},
		{"tool-choice-SSE-compatible", "replyer", "openai-responses", "tool-choice", toolChoiceSSE, "text/event-stream", 200, false, []string{"provider_stream_upstream_error", "upstream_error", "SSE frame #3", "event=error"}},
		{"tool-choice-SSE-SDK", "replyer", "openai-responses", "tool-choice", toolChoiceSSE, "text/event-stream", 200, true, []string{"provider_stream_upstream_error", "upstream_error", "SSE frame #3", "event=error"}},
		{"tool-choice-HTTP", "replyer", "openai-responses", "tool-choice", string(toolChoiceBody), "application/json", 400, false, []string{"provider_http_400", "upstream_error"}},
		{"long-body-SDK", "planner", "openai-chat", "long", string(longBody), "application/json", 400, true, []string{"provider_http_400", "experimental_tool_schema_mode", "deployment-v2"}},
		{"Responses-legacy-unnamed-error", "planner", "openai-responses", "", "data: {\"error\":{\"message\":\"Proxy rejected the region before decoding the payload.\"}}\n\n", "text/event-stream", 200, false, []string{"provider_stream_upstream_error", "Proxy rejected the region before decoding the payload."}},
		{"Responses-named-failed-no-type", "planner", "openai-responses", "", "event: response.failed\ndata: {\"response\":{\"status\":\"failed\",\"error\":{\"message\":\"Provider could not dispatch this type of request.\"}}}\n\n", "text/event-stream", 200, true, []string{"provider_stream_event_mismatch", "response.failed", "Provider could not dispatch this type of request."}},
		{"Responses-incomplete-explicit-message", "planner", "openai-responses", "", "data: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":\"max_output_tokens\"},\"error\":{\"message\":\"Raise max_output_tokens above 16384.\"}}}\n\n", "text/event-stream", 200, false, []string{"provider_stream_upstream_error", "max_output_tokens", "Raise max_output_tokens above 16384."}},
		{"Responses-outer-explicit-message", "planner", "openai-responses", "", "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\"},\"message\":\"Malformed structured output at character 184.\"}\n\n", "text/event-stream", 200, false, []string{"provider_stream_upstream_error", "Malformed structured output at character 184."}},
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
				if tc.mode == "tool-choice" {
					var req struct {
						Tools      []struct{ Name string }
						ToolChoice string `json:"tool_choice"`
						Parallel   bool   `json:"parallel_tool_calls"`
					}
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ToolChoice != "required" || !req.Parallel ||
						len(req.Tools) != 1 || req.Tools[0].Name != "messages__send" {
						t.Errorf("wire request changed: %+v, %v", req, err)
					}
				} else {
					_, _ = io.Copy(io.Discard, r.Body)
				}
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
			policy, err := modelservice.New(modelservice.Config{Providers: []modelservice.Provider{{ID: "p", Protocol: tc.protocol, RetryCount: &retries, TimeoutMS: &timeout}}, Models: []modelservice.Model{{ID: "m", ProviderID: "p", APIModelName: "fixture-api", Capabilities: []string{"text", "embedding", "tools"}}}, Routes: []modelservice.Route{{Role: tc.role, OrderedModelIDs: []string{"m"}}}}, modelservice.Options{Scheduler: scheduler.NewModelScheduler(), Observe: app.observeModel})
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
				req := providertransport.CompletionRequest{Role: tc.role, SingleAttempt: tc.mode == "single", Messages: []*providertransport.Message{{Visible: map[string]any{"role": "user", "content": prompt}}}}
				if tc.mode == "tool-choice" {
					req.Tools = []map[string]any{sendContract.Tools["messages.send"]}
				}
				_, err = m.Complete(ctx, req)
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
				exact, _ := row["upstreamMessage"].(string)
				switch tc.mode {
				case "tool-choice":
					if exact != toolChoiceError {
						t.Errorf("tool_choice error changed: %q", exact)
					}
				case "long":
					if exact != longMessage {
						t.Errorf("full long provider message changed: got %d bytes, want %d", len(exact), len(longMessage))
					}
				}
				if upstream := exact; upstream != "" {
					root, _ := row["rootCause"].(map[string]any)
					message, _ := root["errorMessage"].(string)
					if tc.mode == "tool-choice" {
						t.Logf("retained root cause: %s", message)
					}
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
