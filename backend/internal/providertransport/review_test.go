package providertransport

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/providerwire"
)

type reviewFixture struct {
	Roundtrip []struct {
		Protocol, AssistantArgumentJSON string
		Response, SecondRequest         map[string]any
	}
	Custom          []struct{ Name, Raw, ArgumentJSON, Error string }
	CustomRoundtrip struct{ AssistantArgumentJSON, SecondArgumentJSON string }
	URLs            []struct{ Suffix, Path, Error string }
}

func readReview(t *testing.T) reviewFixture {
	t.Helper()
	raw, e := os.ReadFile("testdata/review-source.json")
	if e != nil {
		t.Fatal(e)
	}
	var f reviewFixture
	if e = json.Unmarshal(raw, &f); e != nil {
		t.Fatal(e)
	}
	return f
}
func reviewTools() []map[string]any {
	return []map[string]any{{"name": "lookup", "description": "Synthetic", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"z": map[string]any{"type": "number"}, "a": map[string]any{"type": "number"}}}}}
}
func reviewPolicy(t *testing.T, protocol string) *modelservice.Policy {
	t.Helper()
	zero, timeout := float64(0), float64(30000)
	stream := false
	p, e := modelservice.New(modelservice.Config{Providers: []modelservice.Provider{{ID: "p", Protocol: protocol, RetryCount: &zero, TimeoutMS: &timeout}}, Models: []modelservice.Model{{ID: "m", ProviderID: "p", APIModelName: "synthetic", Capabilities: []string{"text", "tools"}, Streaming: &stream}}, Routes: []modelservice.Route{{Role: "replyer", OrderedModelIDs: []string{"m"}}}}, modelservice.Options{})
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func argumentJSON(t *testing.T, completion *Completion) string {
	t.Helper()
	call := completion.ToolCalls[0].(map[string]any)
	raw, e := providerwire.EncodeJSON(call["arguments"])
	if e != nil {
		t.Fatal(e)
	}
	return string(raw)
}
func TestActualSourceCompleteToolOrderRoundtrip(t *testing.T) {
	for _, row := range readReview(t).Roundtrip {
		t.Run(row.Protocol, func(t *testing.T) {
			requests := make(chan map[string]any, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
					t.Error(e)
				}
				requests <- body
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(row.Response)
			}))
			defer server.Close()
			client, provider := nativeTestClient(server)
			provider.ID = "p"
			provider.Protocol = row.Protocol
			m := &NativeModels{Policy: reviewPolicy(t, row.Protocol), Client: client, Providers: map[string]Provider{"p": provider}}
			first, e := m.Complete(context.Background(), CompletionRequest{Role: "replyer", Messages: []*Message{{Visible: map[string]any{"role": "user", "content": "synthetic"}}}, Tools: reviewTools()})
			if e != nil {
				t.Fatal(e)
			}
			<-requests
			if got := argumentJSON(t, first); got != row.AssistantArgumentJSON {
				t.Fatalf("assistant argument order %s != %s", got, row.AssistantArgumentJSON)
			}
			copied := *first.Assistant
			_, e = m.Complete(context.Background(), CompletionRequest{Role: "replyer", Messages: []*Message{&copied}, Tools: reviewTools()})
			if e != nil {
				t.Fatal(e)
			}
			if body := <-requests; !reflect.DeepEqual(body, row.SecondRequest) {
				t.Fatalf("second actual request %#v != source %#v", body, row.SecondRequest)
			}
		})
	}
}
