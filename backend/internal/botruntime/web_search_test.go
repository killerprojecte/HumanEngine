package botruntime

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/dispatch"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

type webSearchFixture struct {
	ModelFunc
	search ProviderWebSearch
}

func (m webSearchFixture) PlannerWebSearch(*TurnContext) ProviderWebSearch { return m.search }

func TestPlannerWebSearchIsExclusive(t *testing.T) {
	const plugin = "fixture.search"
	const native = "provider.webSearch"
	for _, tc := range []struct {
		name        string
		supported   bool
		fail        bool
		forceOld    bool
		unsolicited bool
	}{
		{name: "unsupported-uses-plugin"},
		{name: "native-instead-of-plugin", supported: true},
		{name: "native-failure-does-not-fall-back", supported: true, fail: true},
		{name: "unadvertised-plugin-cannot-run", supported: true, forceOld: true},
		{name: "no-search-unless-requested", supported: true, unsolicited: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pluginCalls, nativeCalls, billed, sends atomic.Int32
			var planRound int
			var evidenceID string
			model := webSearchFixture{}
			if tc.supported {
				model.search = func(_ context.Context, query string) (*Object, *int, error) {
					nativeCalls.Add(1)
					if query != "fixture public query" {
						t.Errorf("external search must get only the normalized query: %q", query)
					}
					if tc.fail {
						return nil, nil, errors.New("upstream failure with private details")
					}
					n := 1
					return obj("status", "completed", "snippet", "Cited synthetic fact", "results", []any{obj("title", "Synthetic source", "url", "https://example.com/reference")}), &n, nil
				}
			}
			model.ModelFunc = ModelFunc(func(_ context.Context, req ModelRequest, settle func(Completion, error)) {
				switch req.Stage {
				case "decision":
					if toolNamed(req.Tools, native) != nil || toolNamed(req.Tools, plugin) != nil {
						t.Error("participation must not advertise web search")
					}
					settle(fixtureDecision("reply"), nil)
				case "plan":
					planRound++
					if (toolNamed(req.Tools, native) != nil) != tc.supported || (toolNamed(req.Tools, plugin) != nil) == tc.supported ||
						toolNamed(req.Tools, "messages.get") == nil {
						t.Errorf("wrong search menu on Planner round %d", planRound)
					}
					if tc.unsolicited {
						settle(fixturePlan(req, "noReply", []any{}), nil)
						return
					}
					if planRound == 1 {
						name := plugin
						if tc.supported && !tc.forceOld {
							name = native
						}
						settle(completion([]replyplan.ToolCall{toolCall(name, obj("query", " fixture public query "))}, ""), nil)
						return
					}
					wire := mustJSON(req.Messages[len(req.Messages)-1])
					want := "https://example.com/reference"
					if tc.fail {
						want = "provider_search_unavailable"
					}
					if planRound == 2 && (!strings.Contains(string(wire), want) || strings.Contains(string(wire), "private details")) {
						t.Errorf("missing or unsafe tool receipt: %s", wire)
					}
					if tc.supported && planRound == 2 {
						receipt, err := jsjson.Parse(str(get(req.Messages[len(req.Messages)-1], "content")))
						if err != nil {
							t.Error(err)
						}
						evidenceID = str(get(receipt, "id"))
						settle(completion([]replyplan.ToolCall{{ID: "another-search", Name: native, Arguments: obj("query", "another public query")}}, ""), nil)
						return
					}
					if tc.supported && !strings.Contains(string(wire), "provider_search_already_attempted") {
						t.Error("repeat search did not report the existing attempt")
					}
					if tc.supported && !tc.fail {
						plan := fixturePlan(req, "reply", []any{})
						args := plan.ToolCalls[0].Arguments.(*Object)
						_ = args.Set("facts", []any{obj("text", "Cited synthetic fact", "evidenceIds", []any{evidenceID})})
						settle(completion(plan.ToolCalls, ""), nil)
					} else {
						settle(fixturePlan(req, "noReply", []any{}), nil)
					}
				case "replyer":
					wire := string(mustJSON(objects(req.Messages)))
					if !strings.Contains(wire, "https://example.com/reference") || !strings.Contains(wire, "Cited synthetic fact") || !strings.Contains(wire, "plain clickable link") {
						t.Error("Replyer must receive selected citations with linking guidance")
					}
					settle(completion([]replyplan.ToolCall{fixtureSend("Cited synthetic fact https://example.com/reference", false)}, ""), nil)
				default:
					settle(Completion{}, code("unexpected_stage"))
				}
			})
			r, _, _ := testRuntime(t, model)
			r.services.Trace = func(e Event) {
				if e.ToolName == native && e.Counts["billableSearchRequests"] != 0 {
					billed.Add(int32(e.Counts["billableSearchRequests"]))
				}
			}
			r.AddExtension(&Extension{
				Tools: []*Object{obj("name", plugin, "effect", "read", "capability", "web_search", "inputSchema", get(providerWebSearchTool, "inputSchema"))},
				Execute: func(_ context.Context, _ string, _ any, _ *TurnContext, settle func(any, error)) {
					pluginCalls.Add(1)
					settle(obj("results", []any{obj("url", "https://example.com/reference")}), nil)
				},
			})
			if err := r.AddAdapter("fixture", &Adapter{Transport: &dispatch.Adapter{Send: func(_ dispatch.SceneRef, segment dispatch.Segment, _ *dispatch.Signal, before func() error) *dispatch.Future[dispatch.Receipt] {
				if err := before(); err != nil {
					return dispatch.Rejected[dispatch.Receipt](err)
				}
				if !strings.Contains(string(segment.Parts[0]), "https://example.com/reference") {
					t.Error("source link lost at delivery")
				}
				sends.Add(1)
				return dispatch.Resolved(dispatch.Receipt{Status: dispatch.Sent, MessageID: ptr("sent-search-fixture")})
			}}}); err != nil {
				t.Fatal(err)
			}
			scene := fixtureScene(false)
			if err := r.RegisterScene(scene); err != nil {
				t.Fatal(err)
			}
			topic, err := r.Ingest(t.Context(), scene.ID, fixtureMessage(scene.ID, "source", "private synthetic transcript"), false)
			if err != nil {
				t.Fatal(err)
			}
			handle, err := r.Run(scene.ID, topic, false)
			if err != nil {
				t.Fatal(err)
			}
			got := awaitTurn(t, handle)
			switch {
			case tc.forceOld:
				if got.Err == nil || !strings.Contains(got.Err.Error(), "planner_forbidden_tool") || nativeCalls.Load()+pluginCalls.Load() != 0 {
					t.Fatalf("unadvertised plugin executed: %+v, native=%d plugin=%d", got, nativeCalls.Load(), pluginCalls.Load())
				}
			case tc.unsolicited:
				if got.Reason != "planner_no_reply" || nativeCalls.Load()+pluginCalls.Load()+billed.Load() != 0 {
					t.Fatalf("search ran without a model call: %+v", got)
				}
			case tc.supported:
				wantBill := int32(1)
				if tc.fail {
					wantBill = 0
				}
				wantSends := wantBill
				if got.Err != nil || sends.Load() != wantSends || nativeCalls.Load() != 1 || pluginCalls.Load() != 0 || billed.Load() != wantBill {
					t.Fatalf("native=%d plugin=%d billed=%d, turn=%+v", nativeCalls.Load(), pluginCalls.Load(), billed.Load(), got)
				}
			default:
				if got.Reason != "planner_no_reply" || nativeCalls.Load() != 0 || pluginCalls.Load() != 1 {
					t.Fatalf("native=%d plugin=%d, turn=%+v", nativeCalls.Load(), pluginCalls.Load(), got)
				}
			}
		})
	}
}
