package botruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/providertransport"
	"github.com/killerprojecte/HumanEngine/backend/internal/providerwire"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

type participationTLSFixture struct {
	native *providertransport.NativeModels
}

func (m participationTLSFixture) PlannerPromptBreakpoints(*TurnContext) bool {
	return m.native.PlannerPromptBreakpoints()
}

func (m participationTLSFixture) Start(ctx context.Context, request ModelRequest, done func(Completion, error)) {
	if request.Role != "planner" || request.Stage != "decision" {
		done(Completion{}, fmt.Errorf("unexpected fixture stage %s/%s", request.Role, request.Stage))
		return
	}
	messages := make([]*providertransport.Message, len(request.Messages))
	for i, m := range request.Messages {
		wire, err := providerwire.DecodeObject(mustJSON(m))
		if err != nil {
			done(Completion{}, err)
			return
		}
		messages[i] = &providertransport.Message{Visible: wire}
	}
	tools := make([]map[string]any, len(request.Tools))
	for i, tool := range request.Tools {
		wire, err := providerwire.DecodeObject(mustJSON(tool))
		if err != nil {
			done(Completion{}, err)
			return
		}
		tools[i] = wire
	}
	result, err := m.native.Complete(ctx, providertransport.CompletionRequest{Role: request.Role, Messages: messages, Tools: tools})
	if err != nil {
		done(Completion{}, err)
		return
	}
	defer result.Release()
	var calls []replyplan.ToolCall
	for _, raw := range result.ToolCalls {
		call := raw.(map[string]any)
		data, err := providerwire.EncodeJSON(call["arguments"])
		if err != nil {
			done(Completion{}, err)
			return
		}
		args, err := jsjson.ParseBytes(data)
		if err != nil {
			done(Completion{}, err)
			return
		}
		calls = append(calls, replyplan.ToolCall{ID: call["id"].(string), Name: call["name"].(string), Arguments: args})
	}
	done(completion(calls, result.Text), nil)
}

type participationFixtureCredentials struct{}

func (participationFixtureCredentials) Resolve(context.Context, providertransport.Provider) (string, error) {
	return "synthetic-fixture-key", nil
}

type participationTLSRedirect struct {
	target *url.URL
	rt     http.RoundTripper
}

func (p participationTLSRedirect) RoundTrip(r *http.Request) (*http.Response, error) {
	if (r.URL.Host != "api.openai.com" && r.URL.Host != "fixture.invalid") || r.URL.Scheme != "https" {
		return nil, fmt.Errorf("unexpected official transport URL: %s", r.URL)
	}
	clone := r.Clone(r.Context())
	clone.URL.Host = p.target.Host
	return p.rt.RoundTrip(clone)
}

type participationSDKRequest struct {
	Input        []json.RawMessage
	Instructions *string
	Messages     []json.RawMessage `json:"messages"`
	Tools        []json.RawMessage `json:"tools"`
	Options      json.RawMessage   `json:"prompt_cache_options"`
}

func (r participationSDKRequest) markedBlocks() []int {
	var indexes []int
	for i, m := range r.Messages {
		if bytes.Contains(m, []byte(`"prompt_cache_breakpoint"`)) {
			indexes = append(indexes, i)
		}
	}
	return indexes
}

func TestParticipationCachePrefixReachesOfficialSDK(t *testing.T) {
	for _, tc := range []struct {
		name, mode, model, protocol, endpoint string
		window, want                          bool
	}{
		{"supported", "auto", "gpt-6.2-sol", "openai-chat", "https://api.openai.com/v1", true, true},
		{"cache-mode-off", "off", "gpt-6.2-sol", "openai-chat", "https://api.openai.com/v1", true, false},
		{"unsupported-model", "auto", "fixture-unsupported", "openai-chat", "https://api.openai.com/v1", true, false},
		{"window-disabled", "auto", "gpt-6.2-sol", "openai-chat", "https://api.openai.com/v1", false, false},
		{"responses", "auto", "gpt-6.2-sol", "openai-responses", "https://api.openai.com/v1", true, true},
		{"responses-compatible", "auto", "gpt-6.2-sol", "openai-responses", "https://fixture.invalid/v1", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := make(chan participationSDKRequest, 2)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				expectedPath := "/v1/chat/completions"
				if tc.protocol == "openai-responses" {
					expectedPath = "/v1/responses"
				}
				if r.URL.Path != expectedPath || tc.name != "responses-compatible" && !strings.HasPrefix(r.UserAgent(), "OpenAI/Go ") {
					t.Errorf("not the expected SDK call: %s %q", r.URL.Path, r.UserAgent())
				}
				var request participationSDKRequest
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				if tc.protocol == "openai-responses" {
					if request.Instructions != nil || len(request.Input) == 0 || !bytes.Contains(request.Input[0], []byte(`"role":"developer"`)) {
						t.Errorf("Responses did not put authority in first input item: %+v", request)
					}
					request.Messages = request.Input
				}
				select {
				case requests <- request:
				default:
					t.Error("unexpected extra SDK request")
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.protocol == "openai-responses" {
					_, _ = fmt.Fprint(w, `{"status":"completed","output":[{"id":"fc-silent","call_id":"call-silent","type":"function_call","name":"participation__decide","arguments":"{\"action\":\"silent\",\"reasonCode\":\"synthetic\",\"targetMessageIds\":[]}"}]}`)
					return
				}
				_, _ = fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"call-silent","type":"function","function":{"name":"participation__decide","arguments":"{\"action\":\"silent\",\"reasonCode\":\"synthetic\",\"targetMessageIds\":[]}"}}]}}]}`)
			}))
			defer server.Close()
			target, _ := url.Parse(server.URL)
			client := *server.Client()
			client.Transport = participationTLSRedirect{target, client.Transport}
			noStream, noRetry, timeout := false, float64(0), float64(3000)
			policy, err := modelservice.New(modelservice.Config{
				Providers: []modelservice.Provider{{ID: "p", Protocol: tc.protocol, RetryCount: &noRetry, TimeoutMS: &timeout}},
				Models:    []modelservice.Model{{ID: "m", ProviderID: "p", APIModelName: tc.model, Streaming: &noStream, Capabilities: []string{"text", "tools"}}},
				Routes:    []modelservice.Route{{Role: "planner", OrderedModelIDs: []string{"m"}, TimeoutMS: &timeout}},
			}, modelservice.Options{})
			if err != nil {
				t.Fatal(err)
			}
			native := &providertransport.NativeModels{
				Policy: policy, CacheModes: map[string]string{"m": tc.mode},
				Client: &providertransport.Client{HTTP: &client, Credentials: participationFixtureCredentials{}, Budgets: providertransport.ExplicitOff{}},
				Providers: map[string]providertransport.Provider{
					"p": {ID: "p", Protocol: tc.protocol, BaseURL: tc.endpoint},
				},
			}
			r, _, clock := testRuntime(t, participationTLSFixture{native})
			cfg := r.config()
			cfg.PromptContextWindowEnabled, cfg.CacheEnabled = tc.window, true
			cfg.TopicAdmissionEnabled = false
			if err := r.Configure(cfg); err != nil {
				t.Fatal(err)
			}
			scene := fixtureScene(false)
			if err := r.RegisterScene(scene); err != nil {
				t.Fatal(err)
			}
			prefix := strings.Repeat("A synthetic project sentence records the current deployment evidence in this conversation. ", 150)
			first, err := r.Ingest(t.Context(), scene.ID, fixtureMessage(scene.ID, "source", prefix), false)
			if err != nil {
				t.Fatal(err)
			}
			run := func(topic string) participationSDKRequest {
				handle, err := r.Run(scene.ID, topic, false)
				if err != nil {
					t.Fatal(err)
				}
				result := awaitTurn(t, handle)
				if result.Reason != "decision_silent" || result.Err != nil {
					t.Fatalf("expected a silent participation turn: %+v", result)
				}
				select {
				case request := <-requests:
					return request
				case <-time.After(time.Second):
					t.Fatal("missing SDK request")
					return participationSDKRequest{}
				}
			}
			firstWire := run(first)
			clock.Advance(1000)
			followup := fixtureMessage(scene.ID, "followup", "This message follows the first subject.")
			_ = followup.Set("replyToId", "source")
			_ = followup.Set("receivedAt", iso(clock.Now()))
			second, err := r.Ingest(t.Context(), scene.ID, followup, false)
			if err != nil || second != first {
				t.Fatalf("followup must keep the topic: %q to %q, %v", first, second, err)
			}
			secondWire := run(second)
			if tc.name == "responses-compatible" {
				if err := r.RecallScene(t.Context(), scene, "source"); err != nil {
					t.Fatal(err)
				}
				clock.Advance(1000)
				thirdMsg := fixtureMessage(scene.ID, "after-recall", "Check fresh context following deletion.")
				_ = thirdMsg.Set("receivedAt", iso(clock.Now()))
				third, err := r.Ingest(t.Context(), scene.ID, thirdMsg, false)
				if err != nil {
					t.Fatal(err)
				}
				for _, item := range run(third).Messages {
					if bytes.Contains(item, []byte("A synthetic project sentence")) {
						t.Fatal("a recalled source reached the provider")
					}
				}
			}
			a, b := firstWire.markedBlocks(), secondWire.markedBlocks()
			if !tc.want {
				if len(a)+len(b)+len(firstWire.Options)+len(secondWire.Options) != 0 {
					t.Fatalf("unexpected cache metadata: %v / %v", a, b)
				}
				if tc.window && (!reflect.DeepEqual(firstWire.Tools, secondWire.Tools) ||
					!reflect.DeepEqual(firstWire.Messages[:len(firstWire.Messages)-1], secondWire.Messages[:len(firstWire.Messages)-1])) {
					t.Fatal("provider cache capability changed stable message layout")
				}
				return
			}
			if tc.protocol == "openai-responses" && !bytes.Contains(firstWire.Options, []byte(`"mode":"explicit"`)) {
				t.Fatalf("Responses wrote the volatile tail implicitly: %s", firstWire.Options)
			}
			if len(a) != 2 || len(b) != 3 || a[1] != b[1] || b[2] != len(secondWire.Messages)-2 {
				t.Fatalf("expected cold system/history markers and warm previous/current history: %v / %v", a, b)
			}
			if !reflect.DeepEqual(firstWire.Tools, secondWire.Tools) ||
				!reflect.DeepEqual(firstWire.Messages[:a[1]+1], secondWire.Messages[:a[1]+1]) {
				t.Fatal("comparable provider prefix or tool definitions changed")
			}
			if bytes.Equal(firstWire.Messages[len(firstWire.Messages)-1], secondWire.Messages[len(secondWire.Messages)-1]) {
				t.Fatal("volatile request tail did not change")
			}
			t.Logf("cold markers=%v warm markers=%v stable marked prefix=%d messages; simulated provider", a, b, a[1]+1)
		})
	}
}
