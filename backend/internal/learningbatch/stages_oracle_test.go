package learningbatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/providerwire"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
	"github.com/killerprojecte/HumanEngine/backend/internal/sourceadmission"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type stageReads struct {
	fixtureReads
	target bool
}

func (f stageReads) UnsupportedPronouns(_ context.Context, _ string, c *Object, _ []any) (bool, error) {
	return strings.HasPrefix(str(get(c, "content")), "She "), nil
}
func (f stageReads) Targets(context.Context, string, []*Object, []*Object, []any) (TargetScope, error) {
	targets := []*Object{}
	if f.target {
		targets = append(targets, obj("id", "memory", "content", "Synthetic durable fact", "kind", "fact", "scope", obj("kind", "scene", "sceneId", "s"), "origin", "learned", "status", "active", "lineageStatus", "verified", "locked", false, "canRevise", true, "candidateIndexes", []any{float64(0)}, "learnedAt", "2026-01-01T00:00:00.000Z"))
	}
	return TargetScope{targets, "complete", obj("perCandidate", float64(4), "perGroup", float64(8), "total", float64(16), "semantic", float64(8))}, nil
}
func TestActualSourceExtractionRequestsAndModelResponseOrder(t *testing.T) {
	raw, e := os.ReadFile("testdata/stages.json")
	if e != nil {
		t.Fatal(e)
	}
	var fixture struct {
		Sources map[string]string
		Cases   []struct {
			Plan struct {
				Name      string
				Flags     int
				Target    bool
				Responses [][]map[string]any
			}
			Messages json.RawMessage
			Requests []struct {
				Role            string
				Messages, Tools []map[string]any
			}
		}
	}
	if e = json.Unmarshal(raw, &fixture); e != nil {
		t.Fatal(e)
	}
	for p, h := range fixture.Sources {
		b, e := os.ReadFile(filepath.Join("../../..", p))
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			t.Fatal(e)
		}
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != h {
			t.Fatal("source changed", p)
		}
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Plan.Name, func(t *testing.T) {
			b, f := persistenceFixture(t)
			b.r.d.Reads = stageReads{fixtureReads{f: f}, tc.Plan.Target}
			b.settings = Settings{Timezone: "UTC", GraphEnabled: tc.Plan.Flags&1 != 0, CommitmentsEnabled: tc.Plan.Flags&2 != 0, KnowledgeEnabled: tc.Plan.Flags&4 != 0}
			b.r.d.Now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 6000000, time.UTC) }
			b.projection = replyplan.NewContextProjection("s")
			v, e := jsjson.ParseBytes(tc.Messages)
			if e != nil {
				t.Fatal(e)
			}
			b.messages = nil
			for _, m := range v.([]any) {
				b.messages = append(b.messages, m.(*Object))
			}
			b.evidence, e = sourceadmission.TrustedEvidence(b.messages, func(string, string) (bool, error) { return false, nil })
			if e != nil {
				t.Fatal(e)
			}
			count := 0
			b.r.d.Models = syntheticModels(t, func(actual map[string]any) map[string]any {
				count++
				want := tc.Requests[0]
				expected, e := providerwire.BuildRequest("openai-chat", "synthetic", want.Messages, want.Tools, false, false, providerwire.NoReplyerSend)
				if e != nil {
					t.Error(e)
				}
				for _, key := range []string{"messages", "tools"} {
					aa, _ := json.Marshal(actual[key])
					ee, _ := json.Marshal(expected[key])
					if string(aa) != string(ee) {
						t.Errorf("extraction %s mismatch\ngot %s\nwant %s", key, aa, ee)
					}
				}
				return responseCalls(tc.Plan.Responses[0]...)
			})
			calls, e := b.extract()
			if e != nil {
				t.Fatal(e)
			}
			if count != 1 || len(calls) != min(8, len(tc.Plan.Responses[0])) {
				t.Fatalf("extraction calls=%d candidates=%d", count, len(calls))
			}
			for i, c := range calls {
				if c.Name != tc.Plan.Responses[0][i]["name"] {
					t.Fatalf("extraction output order changed: %v", calls)
				}
			}
		})
	}
}
func TestReconciliationUsesJavaScriptWhitespaceAndCase(t *testing.T) {
	for _, c := range []struct {
		a, b  string
		equal bool
	}{{"\ufeffSYNTHETIC\u00a0FACT\ufeff", "synthetic fact", true}, {"x\u0085y", "x y", false}, {"ΟΣ", "ος", true}} {
		if got := normalized(c.a) == normalized(c.b); got != c.equal {
			t.Fatalf("normalization %q %q: %v", c.a, c.b, got)
		}
	}
}
