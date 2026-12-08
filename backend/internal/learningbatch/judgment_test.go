package learningbatch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/memorylexical"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelread"
	"github.com/killerprojecte/HumanEngine/backend/internal/nodeicu"
	"github.com/killerprojecte/HumanEngine/backend/internal/sourceadmission"
)

type judgmentReads struct {
	fixtureReads
	memory *memoryservice.Service
	search atomic.Int32
}

func (f *judgmentReads) Search(context.Context, string, string) ([]*Object, error) {
	f.search.Add(1)
	// This fixture uses the real metadata/authority target query. The counter
	// represents its query-search port, which can invoke the embedding provider.
	return nil, nil
}
func (f *judgmentReads) Targets(ctx context.Context, scene string, candidates, related []*Object, evidence []any) (TargetScope, error) {
	s, err := f.memory.ReconciliationTargets(ctx, obj("sceneId", scene, "simulation", false, "botUserId", "bot", "sourceEvidence", evidence), candidates, related)
	return ProjectTargets(scene, s), err
}
func (f *judgmentReads) UnsupportedPronouns(_ context.Context, _ string, c *Object, _ []any) (bool, error) {
	return strings.HasPrefix(str(get(c, "content")), "She "), nil
}

func judgmentFixture(t *testing.T) (*batch, *judgmentReads, scopedFixture) {
	t.Helper()
	b, f := persistenceFixture(t)
	if _, err := f.main.Exec("UPDATE scenes SET value=json_set(value,'$.personalizationEnabled',json('true')) WHERE id='s'"); err != nil {
		t.Fatal(err)
	}
	var err error
	b.r.d.Policy, err = modelread.New(f.store)
	if err != nil {
		t.Fatal(err)
	}
	r := &judgmentReads{fixtureReads: fixtureReads{f: f}, memory: b.r.d.Memory}
	b.r.d.Reads = r
	return b, r, f
}

func judgmentMessage(b *batch, id, s string) *Object {
	m := b.messages[0].Clone()
	_ = m.Set("id", id)
	_ = m.Set("parts", []any{obj("type", "text", "text", s)})
	return m
}
func judgmentWire(t *testing.T, req map[string]any) map[string]any {
	t.Helper()
	m := req["messages"].([]any)
	d := map[string]any{}
	if err := json.Unmarshal([]byte(m[len(m)-1].(map[string]any)["content"].(string)), &d); err != nil {
		t.Error(err)
	}
	return d
}
func wireMessageID(rows any, index int) any {
	return rows.([]any)[index].(map[string]any)["id"]
}
func modelTool(name string, kv map[string]any) map[string]any {
	return map[string]any{"name": name, "arguments": kv}
}
func proposal(name, content string, id any) map[string]any {
	return modelTool(name, map[string]any{"content": content, "kind": "fact", "sourceMessageIds": []any{id}})
}

func TestRunCombinesThreeKindsOfWorkWithoutExtraModelRounds(t *testing.T) {
	if _, err := memorylexical.Words("synthetic probe"); err != nil {
		if errors.Is(err, nodeicu.ErrUnavailable) && os.Getenv("REQUIRE_ICU") == "" {
			t.Skip("pinned native ICU required for real reconciliation targets")
		}
		t.Fatal(err)
	}
	b, reads, f := judgmentFixture(t)
	old := judgmentMessage(b, "initial", "Friday group shoot meets on the second floor.")
	b.messages = []*Object{old}
	evidence, err := sourceadmission.TrustedEvidence(b.messages, func(string, string) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	b.evidence = evidence
	oldContent := "Friday group shoot meets on the second floor."
	p := new(Progress)
	if ok, err := b.persist([]call{{"learning.propose", obj("content", oldContent, "kind", "fact", "sourceMessageIds", []any{"initial"})}}, p); err != nil || !ok || p.Totals.SavedCount != 1 {
		t.Fatalf("seed: %v %v %+v", ok, err, p)
	}

	newContent := "Friday group shoot meets on the fourth floor."
	messages := []*Object{
		judgmentMessage(b, "update", "Correction: Friday group shoot now meets on the fourth floor."),
		judgmentMessage(b, "pronoun", "I maintain the group's camera."),
		judgmentMessage(b, "omission", "I independently confirmed the microphones are charged for the session."),
	}
	var requests atomic.Int32
	b.r.d.Models = syntheticModels(t, func(request map[string]any) map[string]any {
		wire := judgmentWire(t, request)
		switch requests.Add(1) {
		case 1:
			if reads.search.Load() != 0 {
				t.Error("query search ran before extraction")
			}
			return responseCalls(proposal("learning.propose", newContent, wireMessageID(wire["messages"], 0)),
				proposal("learning.propose", "She maintains the group's camera.", wireMessageID(wire["messages"], 1)))
		case 2:
			targets, _ := wire["relatedMemories"].([]any)
			repairs, _ := wire["repairCandidates"].([]any)
			reviews, _ := wire["reviewMessages"].([]any)
			reconciles, _ := wire["reconciliationCandidates"].([]any)
			if len(targets) != 1 || len(repairs) != 1 || len(reviews) != 1 || len(reconciles) != 1 {
				t.Errorf("did not combine all independent tasks: %v", wire)
				return responseCalls()
			}
			target := targets[0].(map[string]any)
			if target["canRevise"] != true || target["content"] != oldContent {
				t.Errorf("real nested target was not projected with revision authority: %v", target)
			}
			repairSource := wireMessageID(repairs[0].(map[string]any)["messages"], 0)
			reviewSource := wireMessageID(reviews, 0)
			if tools := request["tools"].([]any); len(tools) != 1 {
				t.Errorf("supplemental model should see one combined function, got %d", len(tools))
			}
			return responseCalls(modelTool("learning.judgment", map[string]any{
				"reconciliations": []any{
					map[string]any{"candidateIndex": 1, "targetId": target["id"], "action": "supersede"},
					map[string]any{"candidateIndex": 0, "targetId": target["id"], "action": "supersede"},
				},
				"reviews": []any{
					proposal("learning.review_empty", "Unknown invented evidence.", "message_unknown")["arguments"],
					proposal("learning.review_empty", "Cross-job invented evidence.", repairSource)["arguments"],
					proposal("learning.review_empty", "The microphones are charged.", reviewSource)["arguments"],
				},
				"repairs": []any{map[string]any{"candidateIndex": 1, "content": "A participant maintains the group's camera."}},
			}))
		default:
			t.Error("supplemental work created a third model call")
			return responseCalls()
		}
	})
	p = new(Progress)
	ok, err := b.r.Run(context.Background(), b.scene, messages, p)
	if !ok || err != nil || requests.Load() != 2 || reads.search.Load() != 1 || p.Totals.SavedCount != 3 {
		t.Fatalf("run ok=%v err=%v llm=%d search=%d outcome=%+v", ok, err, requests.Load(), reads.search.Load(), p)
	}
	var status string
	if err = f.main.QueryRow("SELECT json_extract(value,'$.status') FROM memories WHERE content=?", oldContent).Scan(&status); err != nil || status != "superseded" {
		t.Fatalf("real writer did not replace original: %v %s", err, status)
	}
	var n int
	if err = f.main.QueryRow("SELECT count(*) FROM memories WHERE json_extract(value,'$.status')='active'").Scan(&n); err != nil || n != 3 {
		t.Fatalf("wrong active rows: %d %v", n, err)
	}
	integrity(t, f)
}

func TestRunEmptyOrOrdinaryExtractionDoesNotPayForJudgment(t *testing.T) {
	for _, tc := range []struct {
		name, text, candidate string
		saved                 int
	}{
		{"chatter", "ahaha", "", 0},
		{"ordinary fact", "The cafeteria is on the fourth floor.", "The cafeteria is on the fourth floor.", 1},
		{"not an update", "建议改到四楼", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, reads, _ := judgmentFixture(t)
			var requests atomic.Int32
			b.r.d.Models = syntheticModels(t, func(req map[string]any) map[string]any {
				requests.Add(1)
				if tc.candidate == "" {
					return responseCalls()
				}
				return responseCalls(proposal("learning.propose", tc.candidate, wireMessageID(judgmentWire(t, req)["messages"], 0)))
			})
			p := new(Progress)
			ok, err := b.r.Run(context.Background(), b.scene, []*Object{judgmentMessage(b, "normal", tc.text)}, p)
			if err != nil || !ok || requests.Load() != 1 || reads.search.Load() != 0 || p.Totals.SavedCount != tc.saved {
				t.Fatalf("ok=%v err=%v llm=%d search=%d saves=%d", ok, err, requests.Load(), reads.search.Load(), p.Totals.SavedCount)
			}
		})
	}
}

func TestRunFailedJudgmentDoesNotTryAgainOrDiscardOrdinaryMemory(t *testing.T) {
	b, reads, _ := judgmentFixture(t)
	var requests atomic.Int32
	b.r.d.Models = syntheticModelsWithStatus(t, 2, []string{"m", "fallback"}, func(req map[string]any) (int, map[string]any) {
		if requests.Add(1) == 1 {
			payload := judgmentWire(t, req)
			return http.StatusOK, responseCalls(proposal("learning.propose", "The cafeteria is on the fourth floor.", wireMessageID(payload["messages"], 0)))
		}
		return http.StatusTooManyRequests, map[string]any{"error": map[string]any{"message": "synthetic limit"}}
	})
	p := new(Progress)
	ok, err := b.r.Run(context.Background(), b.scene, []*Object{
		judgmentMessage(b, "normal", "The cafeteria is on the fourth floor."),
		judgmentMessage(b, "omitted", "Correction: the canteen and the cafeteria are in separate buildings."),
	}, p)
	if err != nil || !ok || requests.Load() != 2 || reads.search.Load() != 0 || p.Totals.SavedCount != 1 {
		t.Fatalf("ok=%v err=%v llm=%d search=%d saves=%d", ok, err, requests.Load(), reads.search.Load(), p.Totals.SavedCount)
	}
}
