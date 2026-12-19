package app

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/providertransport"
)

type replyToolRoundTrip func(*http.Request) (*http.Response, error)

func (f replyToolRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestConfiguredReplyToolChoice(t *testing.T) {
	raw, err := os.ReadFile("../botruntime/testdata/contracts.json")
	if err != nil {
		t.Fatal(err)
	}
	var contracts struct{ Tools map[string]map[string]any }
	if err := json.Unmarshal(raw, &contracts); err != nil {
		t.Fatal(err)
	}
	send, other := contracts.Tools["messages.send"], map[string]any{"name": "other", "description": "other", "inputSchema": map[string]any{"type": "object"}}
	makeModel := func(name string, force any) map[string]any {
		m := map[string]any{"id": name, "apiModelName": name, "providerId": "p", "capabilities": []any{"text", "tools"}, "streaming": false}
		if force != nil {
			m["forceReplyTool"] = force
		}
		return m
	}
	const complete = `{"status":"completed","output":[{"type":"reasoning","summary":[]},{"type":"message","phase":"commentary","content":[{"type":"output_text","text":"not a group message"}]},{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"final answer\nnext line"}]}]}`
	var strictSchema any
	for _, tc := range []struct {
		name, role, model, wantChoice, response string
		tools                                   []map[string]any
		plain                                   string
		wantErr                                 bool
	}{
		{"existing model", "replyer", "legacy", "required", complete, []map[string]any{send}, "", false},
		{"explicit on", "replyer", "force", "required", complete, []map[string]any{send}, "", false},
		{"explicit off", "replyer", "auto", "auto", complete, []map[string]any{send}, "final answer\nnext line", false},
		{"planner", "planner", "auto", "", complete, []map[string]any{send}, "", false},
		{"multiple tools", "replyer", "auto", "", complete, []map[string]any{send, other}, "", false},
		{"extension tool", "replyer", "auto", "", complete, []map[string]any{other}, "", false},
		{"mixed text and tool", "replyer", "auto", "auto", `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"do not send"}]},{"type":"function_call","call_id":"id","name":"messages__send","arguments":"{}"}]}`, []map[string]any{send}, "", false},
		{"error", "replyer", "auto", "auto", `{"status":"incomplete","output":[{"type":"message","content":[{"type":"output_text","text":"not final"}]}]}`, []map[string]any{send}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := &providertransport.Client{Credentials: diagnosticFixtureCredentials("test-only"), Budgets: providertransport.ExplicitOff{}, HTTP: &http.Client{Transport: replyToolRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				choice, _ := body["tool_choice"].(string)
				tools, _ := body["tools"].([]any)
				if body["model"] != tc.model || choice != tc.wantChoice || len(tools) != len(tc.tools) {
					t.Errorf("model=%v choice=%q tools=%d", body["model"], choice, len(tools))
				}
				if tc.wantChoice != "" && len(tools) > 0 {
					tool := tools[0].(map[string]any)
					if tool["strict"] != true || tool["name"] != "messages__send" || body["parallel_tool_calls"] != true {
						t.Errorf("strict send/parallel not preserved")
					}
					if strictSchema == nil {
						strictSchema = tool["parameters"]
					} else if !reflect.DeepEqual(strictSchema, tool["parameters"]) {
						t.Errorf("tool parameters changed across model settings")
					}
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(tc.response)), Request: r}, nil
			})}}
			cfg := map[string]any{"providers": []any{map[string]any{"id": "p", "protocol": "openai-responses", "baseUrl": "https://synthetic.invalid", "credentialEnv": "", "retryCount": float64(0)}},
				"models": []any{makeModel("legacy", nil), makeModel("force", true), makeModel("auto", false)}, "routes": []any{map[string]any{"role": tc.role, "orderedModelIds": []any{tc.model}}}}
			m, err := modelConfiguration(cfg, client, modelservice.Options{})
			if err != nil {
				t.Fatal(err)
			}
			got, err := m.Complete(t.Context(), providertransport.CompletionRequest{Role: tc.role, Tools: tc.tools, Messages: []*providertransport.Message{{Visible: map[string]any{"role": "user", "content": "synthetic"}}}})
			if calls != 1 || (err != nil) != tc.wantErr {
				t.Fatalf("requests=%d error=%v", calls, err)
			}
			if tc.wantErr {
				if got != nil {
					t.Error("failed response returned content")
				}
			} else if got.PlainReplyText != tc.plain {
				t.Errorf("final reply = %q", got.PlainReplyText)
			}
		})
	}
}
