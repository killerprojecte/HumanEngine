package botruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

func TestGroupMessageSearchPlannerToReplyer(t *testing.T) {
	const body = "今晚部署数据库，乌龙茶也到了，怎么配置 SQLite，5%_"
	for _, tc := range []struct {
		query, user string
		found       bool
	}{
		{"茶", "", true}, {"部署", "", true}, {"怎么", "", true}, {"SQLite", "", true},
		{"乌龙茶", "", true}, {"5%_", "speaker", true}, {"5%_", "user", false},
		{"跨群专用", "", false}, {"已撤回原文", "", false},
	} {
		t.Run(tc.query+"/"+tc.user, func(t *testing.T) {
			ctx := context.Background()
			var plans int
			r, a, _ := testRuntime(t, ModelFunc(func(_ context.Context, req ModelRequest, done func(Completion, error)) {
				switch req.Stage {
				case "decision":
					if toolNamed(req.Tools, "messages.search") != nil {
						t.Error("participation should not expose the search tool")
					}
					done(fixtureDecision("reply"), nil)
				case "plan":
					plans++
					if plans == 1 {
						if toolNamed(req.Tools, "messages.search") == nil ||
							!strings.Contains(str(get(req.Messages[0], "content")), "distinctive literal phrase") {
							t.Error("group planner missing search guidance or schema")
						}
						args := obj("query", tc.query, "limit", float64(1))
						if tc.user != "" {
							_ = args.Set("userId", tc.user)
						}
						done(completion([]replyplan.ToolCall{toolCall("messages.search", args)}, ""), nil)
						return
					}
					reply := fixturePlan(req, "reply", nil)
					var numReceipts int
					for _, m := range req.Messages {
						if get(m, "role") != "tool" {
							continue
						}
						numReceipts++
						receipt, err := jsjson.Parse(str(get(m, "content")))
						if err != nil {
							t.Error(err)
							continue
						}
						value := get(receipt, "value")
						coverage := get(receipt, "retrievalCoverage")
						items := array(get(value, "items"))
						if get(value, "coverage") != "partial" || get(coverage, "scope") != "retained_keyword_matches" ||
							get(coverage, "historyCoverage") != "not_established" {
							t.Errorf("wrong coverage: %v", receipt)
						}
						if tc.found {
							if len(items) != 1 || !matchesMessageText(items[0].(*Object), body) || get(items[0], "origin") != "history" {
								t.Errorf("did not return only the older, non-recalled source: %v", items)
								continue
							}
							args := reply.ToolCalls[0].Arguments.(*Object)
							_ = args.Set("contextMessageIds", append(array(get(args, "targetMessageIds")), get(items[0], "id")))
						} else if len(items) != 0 {
							t.Errorf("unexpected matches: %v", items)
						}
					}
					if numReceipts != 1 {
						t.Errorf("received %d tool responses", numReceipts)
					}
					done(reply, nil)
				case "replyer":
					var got bool
					for _, m := range req.Messages {
						if strings.Contains(str(get(m, "content")), body) {
							got = true
						}
					}
					if got != tc.found {
						t.Error("Replyer did not receive the selected historical message as context")
					}
					done(completion([]replyplan.ToolCall{fixtureSend("Synthetic answer", false)}, ""), nil)
				default:
					t.Errorf("unexpected stage: %s", req.Stage)
					done(Completion{}, code("unexpected_stage"))
				}
			}))
			if err := r.RegisterScene(fixtureScene(false)); err != nil {
				t.Fatal(err)
			}
			other := fixtureScene(false)
			other.ID, other.PlatformSceneID = "other", "other"
			if err := r.RegisterScene(other); err != nil {
				t.Fatal(err)
			}
			ingest := func(scene, id, user, text string) {
				t.Helper()
				msg := fixtureMessage(scene, id, text)
				_ = msg.Set("senderId", user)
				if _, err := r.Ingest(ctx, scene, msg, false); err != nil {
					t.Fatal(err)
				}
			}
			ingest("scene", "older", "speaker", body)
			ingest("other", "cross-scene", "speaker", body+" 跨群专用")
			ingest("scene", "recalled", "speaker", body+" 已撤回原文")
			// Model a durable recall before the local publication has caught up.
			a.mu.Lock()
			a.recalled["scene|recalled"] = true
			a.mu.Unlock()
			for i := range 35 {
				ingest("scene", fmt.Sprintf("noise-%d", i), "speaker", "unrelated recent chat")
			}
			topic := registerFixture(t, r)
			h, err := r.Run("scene", topic, false)
			if err != nil {
				t.Fatal(err)
			}
			res := awaitTurn(t, h)
			if plans != 2 || res.Counts["sentSegments"] != 1 {
				t.Fatalf("expected one search round and confirmed reply: stages=%d result=%+v", plans, res)
			}
		})
	}
}

// The frozen TypeScript trace has no keyword search. Only add the Go group's
// advertised tool and instruction; keep comparing every other request field.
func applyGroupMessageSearchOracleDelta(requests []any) {
	for _, request := range requests {
		row := request.(map[string]any)
		if row["stage"] != "plan" {
			continue
		}
		messages := row["messages"].([]any)
		system := messages[0].(map[string]any)
		system["content"] = system["content"].(string) + messageSearchPrompt
		tools := row["tools"].([]any)
		for i, tool := range tools {
			if tool.(map[string]any)["name"] == "messages.byUser" {
				row["tools"] = slices.Insert(tools, i+1, decoded(json.RawMessage(mustJSON(messageSearchTool))))
				break
			}
		}
	}
}
