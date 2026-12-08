package providertransport

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/providerwire"
)

func TestReplyerSendsOneStrictResponsesRequestWithMultipleCalls(t *testing.T) {
	raw, err := os.ReadFile("../botruntime/testdata/contracts.json")
	if err != nil {
		t.Fatal(err)
	}
	var contracts struct {
		Tools map[string]providerwire.Object
	}
	if err := json.Unmarshal(raw, &contracts); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	c, p := officialFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Tools []struct {
				Name       string
				Strict     bool
				Parameters providerwire.Object
			}
			ToolChoice string `json:"tool_choice"`
			Parallel   *bool  `json:"parallel_tool_calls"`
		}
		name := providerwire.WireName("messages.send")
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Tools) != 1 {
			t.Errorf("expected the core send tool, got %+v, %v", req, err)
			w.WriteHeader(400)
			return
		}
		tool := req.Tools[0]
		if !tool.Strict || tool.Name != name || req.ToolChoice != "required" || req.Parallel == nil || !*req.Parallel {
			t.Errorf("missing parallel strict send contract: %+v", req)
		}
		var checkSchema func(providerwire.Object)
		checkSchema = func(node providerwire.Object) {
			if _, exists := node["oneOf"]; exists {
				t.Error("unsupported oneOf in strict tool parameters")
			}
			if props, ok := node["properties"].(map[string]any); ok {
				fields := node["required"].([]any)
				if len(fields) != len(props) || node["additionalProperties"] != false {
					t.Errorf("non-strict object: %+v", node)
				}
				for name, value := range props {
					found := false
					for _, field := range fields {
						found = found || field == name
					}
					if !found {
						t.Errorf("property %s is not required", name)
					}
					checkSchema(value.(map[string]any))
				}
			}
			if items, ok := node["items"].(map[string]any); ok {
				checkSchema(items)
			}
			if variants, ok := node["anyOf"].([]any); ok {
				if len(variants) != 3 {
					t.Errorf("expected text, mention and media variants: %+v", variants)
				}
				for _, variant := range variants {
					checkSchema(variant.(map[string]any))
				}
			}
		}
		checkSchema(tool.Parameters)
		props := tool.Parameters["properties"].(map[string]any)
		segment := props["segments"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
		if !reflect.DeepEqual(segment["replyToId"].(map[string]any)["type"], []any{"string", "null"}) {
			t.Error("no-quote semantics changed")
		}
		w.Header().Set("Content-Type", "application/json")
		args := `{"operationId":"fixture","segments":[{"replyToId":null,"parts":[{"type":"text","text":"synthetic"}]}]}`
		args2 := `{"operationId":"fixture-two","segments":[{"replyToId":null,"parts":[{"type":"text","text":"second"}]}]}`
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","name":%q,"call_id":"synthetic-call","arguments":%q},{"type":"function_call","name":%q,"call_id":"synthetic-call-two","arguments":%q}]}`, name, args, name, args2)
	})
	p.ID, p.Protocol = "p", "openai-responses"
	m := &NativeModels{Policy: reviewPolicy(t, p.Protocol), Client: c, Providers: map[string]Provider{"p": p}}
	result, err := m.Complete(t.Context(), CompletionRequest{Role: "replyer", Messages: []*Message{{Visible: map[string]any{"role": "user", "content": "synthetic"}}}, Tools: []map[string]any{contracts.Tools["messages.send"]}})
	if err != nil || result == nil || len(result.ToolCalls) != 2 || calls.Load() != 1 {
		t.Fatalf("calls=%d result=%+v error=%v", calls.Load(), result, err)
	}
	for i, want := range []string{"synthetic-call", "synthetic-call-two"} {
		call, ok := result.ToolCalls[i].(map[string]any)
		if !ok || call["id"] != want {
			t.Fatalf("call %d lost its id or output order: %+v", i, result.ToolCalls)
		}
	}
}
