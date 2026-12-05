package providertransport

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
)

func TestNativeResponsesContextAndIdentity(t *testing.T) {
	requests := make(chan map[string]any, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Error(e)
		}
		requests <- body
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"reasoning","encrypted_content":"synthetic-private"},{"type":"message","content":[{"type":"output_text","text":"ok"}]},{"type":"function_call","id":"fc_synthetic","call_id":"call_synthetic","name":"fixture","arguments":"{}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
	}))
	defer server.Close()
	client, provider := nativeTestClient(server)
	provider.Protocol = "openai-responses"
	provider.ID = "p"
	zero, timeout := float64(0), float64(1000)
	policy, e := modelservice.New(modelservice.Config{Providers: []modelservice.Provider{{ID: "p", Protocol: provider.Protocol, RetryCount: &zero, TimeoutMS: &timeout}}, Models: []modelservice.Model{{ID: "m", ProviderID: "p", APIModelName: "synthetic", Capabilities: []string{"text", "tools"}}}, Routes: []modelservice.Route{{Role: "replyer", OrderedModelIDs: []string{"m"}}}}, modelservice.Options{})
	if e != nil {
		t.Fatal(e)
	}
	models := &NativeModels{Policy: policy, Client: client, Providers: map[string]Provider{"p": provider}}
	tools := []map[string]any{{"name": "fixture", "description": "Synthetic continuation fixture", "inputSchema": map[string]any{"type": "object"}}}
	first, e := models.Complete(context.Background(), CompletionRequest{Role: "replyer", Tools: tools, Messages: []*Message{{Visible: map[string]any{"role": "user", "content": "hello"}}}})
	if e != nil {
		t.Fatal(e)
	}
	<-requests
	contextMessage := &Message{Visible: map[string]any{"role": "user", "contextLayout": "messages", "content": `{"timezone":"UTC","messages":[{"text":"synthetic"}],"request":"reply"}`}}
	_, e = models.Complete(context.Background(), CompletionRequest{Role: "replyer", Tools: tools, Messages: []*Message{first.Assistant, contextMessage, {Visible: map[string]any{"role": "tool", "toolCallId": "call_synthetic", "content": "receipt"}}}})
	if e != nil {
		t.Fatal(e)
	}
	body := <-requests
	input := body["input"].([]any)
	if len(input) != 8 || body["instructions"] != nil || input[0].(map[string]any)["role"] != "developer" ||
		input[1].(map[string]any)["type"] != "reasoning" || input[1].(map[string]any)["encrypted_content"] != "synthetic-private" ||
		input[3].(map[string]any)["type"] != "function_call" || input[3].(map[string]any)["id"] != "fc_synthetic" ||
		input[7].(map[string]any)["type"] != "function_call_output" || input[7].(map[string]any)["call_id"] != "call_synthetic" {
		t.Fatalf("context/opaque sequence %#v", input)
	}
	copy := *first.Assistant
	_, e = models.Complete(context.Background(), CompletionRequest{Role: "replyer", Tools: tools, Messages: []*Message{&copy}})
	if e != nil {
		t.Fatal(e)
	}
	body = <-requests
	input = body["input"].([]any)
	if len(input) != 2 || input[0].(map[string]any)["role"] != "assistant" || input[1].(map[string]any)["id"] != nil {
		t.Fatalf("copied assistant acquired opaque state %#v", input)
	}
}
