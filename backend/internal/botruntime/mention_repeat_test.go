package botruntime

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/dispatch"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

func TestAddressingThroughRuntimeAndAdapter(t *testing.T) {
	for _, tc := range []struct {
		name        string
		echo        bool
		quoted      bool
		bare        bool
		addressed   bool
		followValid bool
		multiple    bool
		want        []string
		wantRef     string
	}{
		{name: "repeat_plain", echo: true, want: []string{"开饭啦"}},
		{name: "repeat_original_addressing", echo: true, quoted: true, want: []string{"@other开饭啦"}, wantRef: "prior"},
		{name: "dedupe_within_each_message", addressed: true, want: []string{"@user请核对时间", "@user明晚七点"}},
		{name: "bare_no_adapter_no_model_retry", addressed: true, bare: true},
		{name: "bare_first_valid_second", bare: true, addressed: true, followValid: true, want: []string{"@user请核对时间"}},
		{name: "multiple_recipients_share_body", addressed: true, multiple: true, want: []string{"@user@other请核对时间"}},
		{name: "unplanned_mentions_removed", want: []string{"请核对时间", "明晚七点"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replyerCalls := 0
			var groups []string
			var quote string
			r, _, _ := testRuntime(t, ModelFunc(func(_ context.Context, req ModelRequest, done func(Completion, error)) {
				switch req.Stage {
				case "decision":
					out := fixtureDecision("reply")
					if tc.multiple {
						_ = out.ToolCalls[0].Arguments.(*Object).Set("targetMessageIds", []any{"source", "prior"})
					}
					done(out, nil)
				case "plan":
					out := fixturePlan(req, "reply", nil)
					if tc.echo {
						_ = out.ToolCalls[0].Arguments.(*Object).Set("deliveryTool", repeatDelivery)
					} else if tc.addressed {
						_ = out.ToolCalls[0].Arguments.(*Object).Set("deliveryTool", addressedDelivery)
					}
					done(out, nil)
				case "replyer":
					replyerCalls++
					mention := obj("type", "mention", "userId", "user")
					segments := []any{obj("parts", []any{mention, obj("type", "text", "text", "请核对时间"), mention}),
						obj("parts", []any{mention, obj("type", "text", "text", "明晚七点")})}
					if tc.multiple {
						other := obj("type", "mention", "userId", "other")
						segments = []any{obj("parts", []any{mention, mention, other, obj("type", "text", "text", "请核对时间"), other}), obj("parts", []any{other})}
					}
					if tc.bare {
						segments = []any{obj("parts", []any{mention, obj("type", "text", "text", "  ")})}
					}
					call := toolCall("messages.send", obj("operationId", "address", "segments", segments))
					if tc.followValid {
						segments = []any{obj("parts", []any{mention, obj("type", "text", "text", "请核对时间")})}
					}
					second := toolCall("messages.send", obj("operationId", "another-operation", "segments", segments))
					second.ID = "second-call"
					done(completion([]replyplan.ToolCall{call, second}, ""), nil)
				case "validation":
					done(completion(nil, ""), nil)
				default:
					done(Completion{}, code("unexpected_model_purpose"))
				}
			}))
			scene := fixtureScene(false)
			if err := r.RegisterScene(scene); err != nil {
				t.Fatal(err)
			}
			r.AddAdapter("fixture", &Adapter{Transport: &dispatch.Adapter{Send: func(_ dispatch.SceneRef, segment dispatch.Segment, _ *dispatch.Signal, before func() error) *dispatch.Future[dispatch.Receipt] {
				if err := before(); err != nil {
					return dispatch.Rejected[dispatch.Receipt](err)
				}
				group := ""
				for _, part := range fromRawParts(segment.Parts) {
					if get(part, "type") == "mention" {
						group += "@" + str(get(part, "userId"))
					} else {
						group += str(get(part, "text"))
					}
				}
				groups = append(groups, group)
				if segment.ReplyToID != nil {
					quote = *segment.ReplyToID
				}
				return dispatch.Resolved(dispatch.Receipt{Status: dispatch.Sent})
			}}})
			source := fixtureMessage(scene.ID, "source", "开饭啦")
			if tc.quoted || tc.multiple {
				other := fixtureMessage(scene.ID, "prior", "几点吃饭？")
				_ = other.Set("senderId", "other")
				if _, err := r.Ingest(context.Background(), scene.ID, other, false); err != nil {
					t.Fatal(err)
				}
			}
			if tc.quoted {
				_ = source.Set("replyToId", "prior")
				_ = source.Set("parts", []any{obj("type", "mention", "userId", "other"), obj("type", "text", "text", "开饭啦")})
			}
			topic, err := r.Ingest(context.Background(), scene.ID, source, false)
			if err != nil {
				t.Fatal(err)
			}
			handle, err := r.Run(scene.ID, topic, false)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-handle.Done:
			case <-time.After(5 * time.Second):
				t.Fatal("turn did not finish")
			}
			got := handle.Wait()
			wantModelCalls := 1
			if tc.echo {
				wantModelCalls = 0
			}
			if got.Err != nil || !reflect.DeepEqual(groups, tc.want) || quote != tc.wantRef || replyerCalls != wantModelCalls {
				t.Fatalf("turn=%+v adapter=%q quote=%q replyer calls=%d", got, groups, quote, replyerCalls)
			}
		})
	}
}
