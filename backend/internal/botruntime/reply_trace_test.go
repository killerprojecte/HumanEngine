package botruntime

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/dispatch"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
	"github.com/killerprojecte/HumanEngine/backend/internal/replytrace"
)

func TestReplyTraceFollowsConfirmedSegments(t *testing.T) {
	for _, simulate := range []bool{false, true} {
		name := "live"
		if simulate {
			name = "simulation"
		}
		t.Run(name, func(t *testing.T) {
			r, _, clock := testRuntime(t, ModelFunc(func(_ context.Context, req ModelRequest, done func(Completion, error)) {
				var out Completion
				switch req.Stage {
				case "decision":
					out = fixtureDecision("reply")
					_ = out.ToolCalls[0].Arguments.(*Object).Set("reasonCode", "direct_question")
				case "plan":
					out = fixturePlan(req, "reply", nil)
					plan := out.ToolCalls[0].Arguments.(*Object)
					_ = plan.Set("constraints", []any{"Do not guess about the timing."})
					_ = plan.Set("facts", []any{obj("text", "The user asks a question.", "evidenceIds", []any{get(array(get(requestData(req), "evidence"))[0], "id")})})
					_ = out.Assistant.Set("content", "synthetic private model output")
				default:
					out = completion([]replyplan.ToolCall{fixtureSend("synthetic private reply", true)}, "")
				}
				out.ModelID = "fixture-" + req.Role
				done(out, nil)
			}))
			scene := fixtureScene(simulate)
			if err := r.RegisterScene(scene); err != nil {
				t.Fatal(err)
			}
			topic, err := r.Ingest(t.Context(), scene.ID, fixtureMessage(scene.ID, "source", "synthetic private input"), false)
			if err != nil {
				t.Fatal(err)
			}
			var sends int
			r.AddAdapter(scene.AdapterID, &Adapter{Transport: &dispatch.Adapter{Send: func(_ dispatch.SceneRef, _ dispatch.Segment, _ *dispatch.Signal, before func() error) *dispatch.Future[dispatch.Receipt] {
				if err := before(); err != nil {
					return dispatch.Rejected[dispatch.Receipt](err)
				}
				sends++
				if sends == 1 {
					return dispatch.Resolved(dispatch.Receipt{Status: dispatch.Sent, MessageID: ptr("platform-1")})
				}
				return dispatch.Resolved(dispatch.Receipt{Status: dispatch.Unknown, MessageID: ptr("unconfirmed")})
			}}})
			ch := make(chan replytrace.Trace, 1)
			r.Observe(func(e Event) {
				if e.ReplyTrace != nil {
					ch <- *e.ReplyTrace
				}
			})
			h, err := r.Run(scene.ID, topic, false)
			if err != nil {
				t.Fatal(err)
			}
			result := awaitTurn(t, h)
			if simulate {
				if len(ch) != 0 {
					t.Fatal("simulation wrote a live trace")
				}
				return
			}
			select {
			case trace := <-ch:
				var stages []string
				for _, step := range trace.Steps {
					stages = append(stages, step.Stage+":"+step.ModelID)
				}
				if !slices.Equal(stages, []string{"decision:fixture-planner", "plan:fixture-planner", "replyer:fixture-replyer"}) {
					t.Fatalf("stages = %v", stages)
				}
				if trace.TurnID != result.TurnID || trace.SceneID != scene.ID || trace.DeliveryTool != "messages.send" || trace.Status != "partial" ||
					len(trace.Deliveries) != 1 || trace.Deliveries[0].MessageID != "platform-1" || trace.Deliveries[0].SentAtMS != int64(clock.Now()) {
					t.Fatalf("bad trace: %+v", trace)
				}
				wantParticipation := &replytrace.Participation{Action: "reply", ReasonCode: "direct_question"}
				wantPlan := &replytrace.Plan{
					Strategy:        "Answer the selected fixture context.",
					Constraints:     []string{"Do not guess about the timing."},
					Facts:           []replytrace.Fact{{Text: "The user asks a question.", EvidenceIDs: []string{"message:source"}}},
					ExpressionGoals: []string{"Compose a concise fixture reply."},
				}
				if !reflect.DeepEqual(trace.Participation, wantParticipation) || !reflect.DeepEqual(trace.Plan, wantPlan) {
					t.Fatalf("participation %+v, plan %+v", trace.Participation, trace.Plan)
				}
				raw, _ := json.Marshal(trace)
				if strings.Contains(string(raw), "synthetic private") || strings.Contains(string(raw), "unconfirmed") {
					t.Fatalf("unexpected payload in %s", raw)
				}
			default:
				t.Fatalf("confirmed reply has no trace: %+v", result)
			}
		})
	}
}
