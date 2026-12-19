package botruntime

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/dispatch"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

func TestPlainReplyUsesOrdinaryDeliveryOnce(t *testing.T) {
	for _, tc := range []struct {
		name, final string
		want        []string
		calls       int
	}{
		{"multiline and duplicate completion", " First\r\n  \nSecond \rThird", []string{"First", "Second", "Third"}, 1},
		{"more than one tool batch", "1\n2\n3\n4\n5\n6\n7\n8\n9", strings.Fields("1 2 3 4 5 6 7 8 9"), 1},
		{"whitespace", " \t\r\n", nil, 1},
		{"tool takes precedence", "do not send", []string{"tool result"}, 1},
		{"error", "never send", nil, 1},
		{"rejected tool then explanation", "never send", nil, 2},
		{"unknown delivery stops the draft", "first\nnever send", []string{"first"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			r, _, _ := testRuntime(t, ModelFunc(func(_ context.Context, req ModelRequest, done func(Completion, error)) {
				switch req.Stage {
				case "decision":
					done(fixtureDecision("reply"), nil)
				case "plan":
					done(fixturePlan(req, "reply", nil), nil)
				case "replyer":
					calls++
					if calls > tc.calls {
						done(Completion{}, errors.New("unexpected extra LLM call"))
						return
					}
					var tools []replyplan.ToolCall
					if tc.name == "tool takes precedence" {
						tools = []replyplan.ToolCall{fixtureSend("tool result", false)}
					}
					if tc.name == "rejected tool then explanation" && calls == 1 {
						tools = []replyplan.ToolCall{toolCall("messages.send", obj("wrong", true))}
					}
					out := completion(tools, tc.final)
					out.PlainReplyText = tc.final
					if tc.name == "error" {
						done(out, errors.New("synthetic transport interruption"))
						return
					}
					done(out, nil)
					if tc.name == "multiline and duplicate completion" {
						done(out, nil)
					}
				}
			}))
			topic := registerFixture(t, r)
			var sent []string
			r.AddAdapter("fixture", &Adapter{Transport: &dispatch.Adapter{Send: func(_ dispatch.SceneRef, s dispatch.Segment, _ *dispatch.Signal, before func() error) *dispatch.Future[dispatch.Receipt] {
				if err := before(); err != nil {
					return dispatch.Rejected[dispatch.Receipt](err)
				}
				parts := fromRawParts(s.Parts)
				if len(parts) != 1 || get(parts[0], "type") != "text" || (tc.name != "tool takes precedence" && s.ReplyToID != nil) {
					t.Errorf("unexpected delivery: %+v", s)
				}
				sent = append(sent, str(get(parts[0], "text")))
				if tc.name == "unknown delivery stops the draft" {
					return dispatch.Resolved(dispatch.Receipt{Status: dispatch.Unknown})
				}
				return dispatch.Resolved(dispatch.Receipt{Status: dispatch.Sent, MessageID: ptr("confirmed")})
			}}})
			h, err := r.Run("scene", topic, false)
			if err != nil {
				t.Fatal(err)
			}
			result := awaitTurn(t, h)
			if !reflect.DeepEqual(sent, tc.want) || calls != tc.calls {
				t.Fatalf("sent=%q calls=%d result=%+v", sent, calls, result)
			}
		})
	}
}
