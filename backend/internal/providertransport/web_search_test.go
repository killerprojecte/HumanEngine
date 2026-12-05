package providertransport

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
)

const foundWebFixture = `{
 "status":"completed",
 "output":[
   {"type":"web_search_call","status":"completed","action":{"type":"search","sources":[{"type":"url","url":"https://consulted.invalid"}]}},
   {"type":"message","content":[{"type":"output_text","text":"The fixture document confirms the answer.","annotations":[
     {"type":"url_citation","url":"https://example.com/reference","title":"Fixture reference","start_index":0,"end_index":41},
     {"type":"url_citation","url":"https://example.com/reference","title":"Duplicate"},
     {"type":"url_citation","url":"javascript:alert(1)","title":"Not a link"}
   ]}]}
 ],
 "usage":{"input_tokens":120,"output_tokens":24},
 "tool_usage":{"web_search":{"num_requests":1}}
}`

func TestPlannerWebSearchUsesOfficialSDKWithoutFallback(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		budget       bool
		hostOverride string
		protocol     string
		model        string
		requests     int32
	}{
		{name: "official", model: "gpt-6.2-sol", protocol: "openai-responses", status: 200, requests: 1},
		{name: "billable-attempt-not-retried", model: "gpt-6.2-sol", protocol: "openai-responses", status: 429, requests: 1},
		{name: "budget-enabled", model: "gpt-6.2-sol", protocol: "openai-responses", status: 200, budget: true},
		{name: "compatible-host", model: "gpt-6.2-sol", protocol: "openai-responses", hostOverride: "https://example.org/v1", status: 200},
		{name: "chat-planner-uses-isolated-responses", model: "gpt-6.2-sol", protocol: "openai-chat", status: 200, requests: 1},
		{name: "unknown-model", model: "custom", protocol: "openai-responses", status: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			client, provider := officialFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var body struct {
					Model        string
					Input        []struct{ Role, Content string }
					Instructions *string
					Store        *bool
					ToolChoice   string `json:"tool_choice"`
					MaxToolCalls int    `json:"max_tool_calls"`
					Tools        []struct{ Type string }
				}
				err := json.NewDecoder(r.Body).Decode(&body)
				if err != nil || r.URL.Path != "/v1/responses" || r.Method != http.MethodPost ||
					!strings.HasPrefix(r.UserAgent(), "OpenAI/Go ") || r.Header.Get("Authorization") != "Bearer configured-fixture" ||
					body.Model != tc.model || body.Instructions != nil || len(body.Input) != 2 || body.Input[0].Role != "developer" || body.Input[1].Role != "user" || body.Input[1].Content != "fixture public question" || body.Store == nil || *body.Store ||
					body.ToolChoice != "required" || body.MaxToolCalls != 1 || len(body.Tools) != 1 || body.Tools[0].Type != "web_search" {
					t.Errorf("unexpected provider request %+v, %v", body, err)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, foundWebFixture)
			})
			provider.Protocol = tc.protocol
			if tc.hostOverride != "" {
				provider.BaseURL = tc.hostOverride
			}
			if tc.budget {
				client.Budgets = &testBudgets{gate: &NativeGate{}}
			}
			config := modelservice.Config{
				Providers: []modelservice.Provider{{ID: provider.ID, Protocol: tc.protocol}},
				Models: []modelservice.Model{
					{ID: "unsupported", ProviderID: provider.ID, APIModelName: "unknown", Capabilities: []string{"text", "tools"}},
					{ID: "primary-search", ProviderID: provider.ID, APIModelName: tc.model, Capabilities: []string{"text", "tools"}},
					{ID: "backup-search", ProviderID: provider.ID, APIModelName: tc.model, Capabilities: []string{"text", "tools"}},
				},
				Routes: []modelservice.Route{{Role: "planner", OrderedModelIDs: []string{"unsupported", "primary-search", "backup-search"}}},
			}
			policy, err := modelservice.New(config, modelservice.Options{})
			if err != nil {
				t.Fatal(err)
			}
			models := &NativeModels{Client: client, Policy: policy, Providers: map[string]Provider{provider.ID: provider}}
			t.Cleanup(func() {
				// Cleanup runs after testing cancels t.Context().
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := models.CloseAndWait(ctx); err != nil {
					t.Error(err)
				}
			})
			search := models.PlannerWebSearch()
			if tc.requests == 0 && !tc.budget {
				if search != nil {
					t.Fatal("advertised unsupported native search")
				}
				return
			}
			if search == nil {
				t.Fatal("supported native search was not selected")
			}
			out, err := search(t.Context(), "fixture public question")
			if tc.budget || tc.status != http.StatusOK {
				if err == nil {
					t.Fatal("unexpected successful search")
				}
				if tc.budget && err.Error() != "budget_protocol_unsupported" {
					t.Fatal(err)
				}
			} else if err != nil || !out.Completed || len(out.Citations) != 1 || out.Citations[0].URL != "https://example.com/reference" ||
				out.Summary != "The fixture document confirms the answer." || out.BillableRequests == nil || *out.BillableRequests != 1 {
				t.Fatalf("result %+v, error %v", out, err)
			}
			if calls.Load() != tc.requests {
				t.Fatalf("network requests %d, want %d", calls.Load(), tc.requests)
			}
		})
	}
}

func TestPlannerWebSearchUsageIsNotInferredFromHostedActions(t *testing.T) {
	for _, tc := range []struct {
		body  map[string]any
		known bool
	}{
		{map[string]any{"status": "incomplete"}, false},
		{map[string]any{"status": "completed", "tool_usage": map[string]any{"web_search": map[string]any{"num_requests": nil}}}, false},
		{map[string]any{"status": "completed", "tool_usage": map[string]any{"web_search": map[string]any{"num_requests": float64(0)}}}, true},
	} {
		got := projectWebSearch(tc.body)
		if (got.BillableRequests != nil) != tc.known || got.Completed || len(got.Citations) != 0 {
			t.Fatalf("unknown must not become zero or successful evidence: %+v", got)
		}
	}
}
