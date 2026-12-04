package botruntime

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

func TestPlannerRetainedGroupRetrievalUsesAnchorAndSpeakerBeforeLimit(t *testing.T) {
	ctx := context.Background()
	stage := 0
	r, _, _ := testRuntime(t, ModelFunc(func(_ context.Context, req ModelRequest, done func(Completion, error)) {
		switch req.Stage {
		case "decision":
			done(fixtureDecision("reply"), nil)
		case "plan":
			stage++
			if stage == 1 {
				instructions := str(get(req.Messages[0], "content"))
				for _, text := range []string{"retrieve before planning", "messages.around for a known message", "messages.byUser when a known speaker", "memory.search with concrete terms", "Skip extra retrieval"} {
					if !strings.Contains(instructions, text) {
						t.Errorf("Planner does not receive retrieval rule: %s", text)
					}
				}
				done(completion([]replyplan.ToolCall{
					toolCall("messages.around", obj("messageId", "anchor", "limit", float64(3))),
					toolCall("messages.byUser", obj("userId", "user-a", "limit", float64(2))),
				}, ""), nil)
				return
			}
			var receipts []*Object
			for _, m := range req.Messages {
				if get(m, "role") != "tool" {
					continue
				}
				body, err := jsjson.Parse(str(get(m, "content")))
				if err != nil {
					t.Error(err)
					continue
				}
				receipts = append(receipts, get(body, "value").(*Object))
			}
			if len(receipts) == 2 {
				for index, want := range [][]string{{"older", "anchor", "neighbor"}, {"older", "anchor"}} {
					got := []string{}
					for _, m := range array(get(receipts[index], "items")) {
						got = append(got, idOf(m.(*Object)))
						if get(m, "origin") != "history" {
							t.Errorf("retrieved row not marked history: %v", m)
						}
					}
					if !reflect.DeepEqual(got, want) || get(receipts[index], "coverage") != "partial" {
						t.Errorf("receipt %d: got %v, want %v, coverage %v", index, got, want, get(receipts[index], "coverage"))
					}
				}
			} else {
				t.Errorf("got %d tool receipts, want 2", len(receipts))
			}
			done(fixturePlan(req, "reply", nil), nil)
		default:
			done(completion([]replyplan.ToolCall{fixtureSend("Synthetic", false)}, ""), nil)
		}
	}))
	topic := registerFixture(t, r)
	r.AddExtension(&Extension{Tools: []*Object{obj("name", "memory.search", "description", "Synthetic memory search", "inputSchema", obj("type", "object"))}})
	for _, input := range []struct{ id, user string }{
		{"older", "user-a"}, {"anchor", "user-a"}, {"neighbor", "user-b"},
		{"noise-a", "user-b"}, {"noise-b", "user-b"}, {"noise-c", "user-b"},
	} {
		m := fixtureMessage("scene", input.id, "Synthetic retained message "+input.id)
		_ = m.Set("senderId", input.user)
		if _, err := r.Ingest(ctx, "scene", m, false); err != nil {
			t.Fatal(err)
		}
	}
	h, err := r.Run("scene", topic, false)
	if err != nil {
		t.Fatal(err)
	}
	result := awaitTurn(t, h)
	if stage != 2 || result.Counts["sentSegments"] != 1 {
		t.Fatalf("Planner did not complete retrieval and delivery: %v, stages %d", result, stage)
	}
}

func TestRetainedHistoryDoesNotReplaceMissingAnchorWithTail(t *testing.T) {
	rows := []*Object{fixtureMessage("scene", "newest", "Synthetic unrelated tail")}
	items, reason := localHistorySelection(rows, "messages.around", "missing", 3)
	if len(items) != 0 || reason != "anchor_not_in_retained_history" {
		t.Fatalf("missing anchor selected %d unrelated rows, reason %s", len(items), reason)
	}
}
