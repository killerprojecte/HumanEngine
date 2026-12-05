package botruntime

import (
	"context"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/dispatch"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

func TestReplyerTextPartWithoutType(t *testing.T) {
	for _, tc := range []struct {
		name      string
		target    any
		part      *Object
		status    dispatch.Status
		wantSends int
	}{
		{"text shorthand", "source", obj("text", "synthetic game reply"), dispatch.Sent, 1},
		{"strict unquoted text", nil, obj("type", "text", "text", "synthetic game reply"), dispatch.Sent, 1},
		{"unknown delivery is not retried", "source", obj("text", "synthetic game reply"), dispatch.Unknown, 1},
		{"no invented references", "wrong-reference", obj("text", "synthetic game reply"), dispatch.Sent, 0},
		{"explicit invalid type is not repaired", "source", obj("type", "mention", "text", "synthetic game reply"), dispatch.Sent, 0},
		{"ambiguous parts are not repaired", "source", obj("text", "synthetic game reply", "userId", "guest"), dispatch.Sent, 0},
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
					if calls > 2 {
						done(completion(nil, "synthetic undeliverable note"), nil)
						return
					}
					operationID := "reply-1"
					if calls == 2 {
						operationID = "reply-1b"
					}
					args := obj("operationId", operationID, "segments", []any{obj("replyToId", tc.target, "parts", []any{tc.part})})
					done(completion([]replyplan.ToolCall{toolCall("messages.send", args)}, ""), nil)
				default:
					panic("unexpected stage: " + req.Stage)
				}
			}))
			scene := fixtureScene(false)
			if err := r.RegisterScene(scene); err != nil {
				t.Fatal(err)
			}
			topic, err := r.Ingest(t.Context(), scene.ID, fixtureMessage(scene.ID, "source", "synthetic question"), false)
			if err != nil {
				t.Fatal(err)
			}
			sends := 0
			r.AddAdapter(scene.AdapterID, &Adapter{Transport: &dispatch.Adapter{Send: func(_ dispatch.SceneRef, s dispatch.Segment, _ *dispatch.Signal, before func() error) *dispatch.Future[dispatch.Receipt] {
				if err := before(); err != nil {
					return dispatch.Rejected[dispatch.Receipt](err)
				}
				sends++
				parts := fromRawParts(s.Parts)
				if len(parts) != 1 || get(parts[0], "type") != "text" || get(parts[0], "text") != "synthetic game reply" || (tc.target == nil && s.ReplyToID != nil) || (tc.target != nil && (s.ReplyToID == nil || *s.ReplyToID != "source")) {
					t.Errorf("unexpected outgoing segment: %+v", s)
				}
				return dispatch.Resolved(dispatch.Receipt{Status: tc.status, MessageID: ptr("platform-ack")})
			}}})
			h, err := r.Run(scene.ID, topic, false)
			if err != nil {
				t.Fatal(err)
			}
			result := awaitTurn(t, h)
			if sends != tc.wantSends || tc.wantSends == 1 && calls != 1 {
				t.Fatalf("sends=%d calls=%d result=%+v; expected %d sends", sends, calls, result, tc.wantSends)
			}
		})
	}
}
