package botruntime

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/dispatch"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

// The source fixture stays frozen. Only two expected delivery effects change.
func applyReplyerDeliveryOracleDelta(name string, expected map[string]any) {
	if name != "terminalText" && name != "twoCalls" {
		return
	}
	copyCount := 1
	text := "This must not be delivered."
	var target any
	segment := map[string]any{}
	if name == "twoCalls" {
		copyCount = 2
		text = "A concise response."
		target = "source"
		segment["replyToId"] = target
	}
	parts := []any{map[string]any{"type": "text", "text": text}}
	segment["parts"] = parts
	effects := expected["effects"].([]any)[:3]
	sent, history := []any{}, []any{}
	for i := 1; i <= copyCount; i++ {
		effects = append(effects, map[string]any{"kind": "send", "segment": segment},
			map[string]any{"kind": "receipt", "receipt": map[string]any{"status": "sent", "messageId": fmt.Sprintf("sent-%d", i)}})
		sent = append(sent, segment)
		history = append(history, map[string]any{"replyToId": target, "parts": parts})
	}
	expected["effects"], expected["sent"], expected["botMessages"] = effects, sent, history
	expected["transportCalls"], expected["reason"] = float64(copyCount), "reply_delivered"
	expected["counts"].(map[string]any)["sentSegments"] = float64(copyCount)
}

func TestReplyerOrderedDelivery(t *testing.T) {
	first := fixtureSend("tool first", true)
	second := fixtureSend("tool last", false)
	second.ID = "second"
	_ = second.Arguments.(*Object).Set("operationId", "op2")
	bad := fixtureSend("invalid body", false)
	_ = bad.Arguments.(*Object).Set("operationId", "bad")
	_ = get(array(get(bad.Arguments, "segments"))[0], "parts").([]any)[0].(*Object).Set("type", "unknown")
	extra := strings.Repeat("line\n", 9)
	for _, tc := range []struct {
		name, text string
		calls      []replyplan.ToolCall
		want       []string
		wantModels int
		unknown    bool
	}{
		{"split and ignore blanks", "  first\r\n\r\nsecond\r third \n \n第四行", nil, []string{"  first", "second", " third ", "第四行"}, 1, false},
		{"more than one tool packet", extra, nil, slices.Repeat([]string{"line"}, 9), 1, false},
		{"tool calls suppress terminal text", "should not send", []replyplan.ToolCall{first, second}, []string{"tool first", "A second segment.", "tool last"}, 1, false},
		{"ambiguous dispatch stops entire batch", "should not send", []replyplan.ToolCall{first, second}, []string{"tool first"}, 1, true},
		{"invalid member rejects the batch before dispatch", "should not send", []replyplan.ToolCall{first, bad}, nil, 1, false},
		{"do not send text after an earlier tool error", "", []replyplan.ToolCall{bad}, nil, 2, false},
		{"all blanks", " \n\r\t", nil, nil, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			calls := 0
			r, _, _ := testRuntime(t, ModelFunc(func(_ context.Context, req ModelRequest, done func(Completion, error)) {
				switch req.Stage {
				case "decision":
					done(fixtureDecision("reply"), nil)
				case "plan":
					done(fixturePlan(req, "reply", nil), nil)
				case "replyer":
					calls++
					system := str(get(req.Messages[0], "content"))
					if !strings.Contains(system, "Prefer messages.send") || strings.Contains(system, "terminal plain text is not delivered") {
						t.Errorf("delivery instruction missing or contradictory")
					}
					if calls > 1 {
						done(completion(nil, "do not send after a tool attempt"), nil)
						return
					}
					done(completion(tc.calls, tc.text), nil)
				default:
					panic("unexpected stage: " + req.Stage)
				}
			}))
			topic := registerFixture(t, r)
			r.AddAdapter("fixture", &Adapter{Transport: &dispatch.Adapter{Send: func(_ dispatch.SceneRef, s dispatch.Segment, _ *dispatch.Signal, before func() error) *dispatch.Future[dispatch.Receipt] {
				if err := before(); err != nil {
					return dispatch.Rejected[dispatch.Receipt](err)
				}
				got = append(got, str(get(fromRawParts(s.Parts)[0], "text")))
				if tc.unknown {
					return dispatch.Resolved(dispatch.Receipt{Status: dispatch.Unknown})
				}
				return dispatch.Resolved(dispatch.Receipt{Status: dispatch.Sent, MessageID: ptr(fmt.Sprintf("p-%d", len(got)))})
			}}})
			h, err := r.Run("scene", topic, false)
			if err != nil {
				t.Fatal(err)
			}
			result := awaitTurn(t, h)
			if calls != tc.wantModels || !slices.Equal(got, tc.want) {
				t.Fatalf("got messages %q and %d Replyer calls (turn %s, %v); want %q and %d", got, calls, result.Reason, result.Err, tc.want, tc.wantModels)
			}
		})
	}
}
