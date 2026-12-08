package botruntime

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

func TestAutomaticMemoryEvidenceUsesExistingModelRounds(t *testing.T) {
	for _, fits := range []bool{true, false} {
		name := "fitting evidence"
		if !fits {
			name = "over budget"
		}
		t.Run(name, func(t *testing.T) { checkAutomaticMemoryEvidence(t, fits) })
	}
}

func checkAutomaticMemoryEvidence(t *testing.T, fits bool) {
	var plans, replies, lookups, commits atomic.Int32
	r, _, _ := testRuntime(t, ModelFunc(func(_ context.Context, req ModelRequest, done func(Completion, error)) {
		switch req.Stage {
		case "decision":
			done(fixtureDecision("reply"), nil)
		case "plan":
			plans.Add(1)
			base := fixturePlan(req, "reply", nil)
			data := requestData(req)
			evidence := array(get(data, "evidence"))
			var found *Object
			for _, item := range evidence {
				if get(item, "toolName") == "memory.search" {
					found = item.(*Object)
				}
			}
			if (found != nil) != fits {
				t.Errorf("initial Planner automatic evidence present=%v, want %v", found != nil, fits)
			}
			if found != nil {
				refs := array(get(found, "value"))
				p := base.ToolCalls[0].Arguments.(*Object)
				_ = p.Set("memorySelections", []any{obj("evidenceId", get(found, "id"), "memoryIds", []any{get(refs[0], "id")})})
			}
			done(base, nil)
		default:
			replies.Add(1)
			data := requestData(req)
			raw, _ := jsjson.Stringify(data)
			if strings.Contains(raw, "Reserved room on the fourth floor") != fits {
				t.Errorf("unexpected Replyer evidence, expected visible=%v", fits)
			}
			done(completion([]replyplan.ToolCall{fixtureSend("Fourth floor", false)}, ""), nil)
		}
	}))
	topic := registerFixture(t, r)
	r.AddExtension(&Extension{Tools: []*Object{obj("name", "memory.search", "description", "Fixture memory search", "inputSchema", obj("type", "object"))},
		RecallMemory: func(_ context.Context, _ *TurnContext, targets, _ []*Object) (PreparedPlannerMemory, error) {
			lookups.Add(1)
			if len(targets) != 1 || idOf(targets[0]) != "source" {
				t.Errorf("unexpected recall targets: %v", ids(targets))
			}
			content := "Reserved room on the fourth floor"
			if !fits {
				content += strings.Repeat("x", 160000)
			}
			return PreparedPlannerMemory{
				Records: []*Object{obj("id", "memory-a", "kind", "fact", "status", "active", "content", content, "scope", obj("kind", "scene", "sceneId", "scene"))},
				Commit:  func(context.Context) (bool, error) { commits.Add(1); return true, nil },
			}, nil
		}})
	if _, err := r.Ingest(t.Context(), "scene", fixtureMessage("scene", "source", "Where had we agreed to meet?"), false); err != nil {
		t.Fatal(err)
	}
	h, err := r.Run("scene", topic, false)
	if err != nil {
		t.Fatal(err)
	}
	result := awaitTurn(t, h)
	var wantCommits int32
	if fits {
		wantCommits = 1
	}
	if commits.Load() != wantCommits {
		t.Fatalf("automatic memory committed %d times, want %d", commits.Load(), wantCommits)
	}
	if lookups.Load() != 1 || plans.Load() != 1 || replies.Load() != 1 || result.Counts["sentSegments"] != 1 {
		t.Fatalf("expected one retrieval, existing plan/reply and send: lookups=%d plan=%d reply=%d result=%+v", lookups.Load(), plans.Load(), replies.Load(), result)
	}
}
