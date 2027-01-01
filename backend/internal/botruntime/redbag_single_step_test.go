package botruntime

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/dispatch"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

func TestRedBagSingleStepDecisionSchemaKeepsOrdinaryTurnsUnchanged(t *testing.T) {
	claimArgs := obj("action", "claim", "reasonCode", "claim_and_thank", "redBagClaims", []any{obj("messageId", "m-bag")})
	if _, err := parseDecision(claimArgs); err == nil {
		t.Fatal("ordinary decision schema accepted redbag claim action")
	}
	parsed, err := parseDecisionWithRedBag(claimArgs, true)
	if err != nil {
		t.Fatalf("redbag decision schema rejected valid claim: %v", err)
	}
	if get(parsed, "action") != "claim" {
		t.Fatalf("unexpected action: %v", get(parsed, "action"))
	}
	claims := array(get(parsed, "redBagClaims"))
	if len(claims) != 1 || get(claims[0], "messageId") != "m-bag" || get(claims[0], "replyOnSuccess") != true {
		t.Fatalf("default replyOnSuccess not applied: %+v", claims)
	}
}

func TestRedBagSingleStepClaimsAndSkipsPlanTurn(t *testing.T) {
	for _, tc := range []struct {
		name           string
		decisionAction string
		replyOnSuccess bool
		claimStatus    string
		wantPlanCalls  int32
		wantClaimCalls int32
		wantReplyCalls int32
		wantSends      int32
		wantStatus     string
		wantReason     string
	}{
		{
			name:           "claim_success_skips_plan_and_thanks",
			decisionAction: "claim",
			replyOnSuccess: true,
			claimStatus:    "claimed",
			wantPlanCalls:  0,
			wantClaimCalls: 1,
			wantReplyCalls: 1,
			wantSends:      1,
			wantStatus:     "completed",
		},
		{
			name:           "claim_failure_skips_plan_and_replyer",
			decisionAction: "claim",
			replyOnSuccess: true,
			claimStatus:    "empty",
			wantPlanCalls:  0,
			wantClaimCalls: 1,
			wantReplyCalls: 0,
			wantSends:      0,
			wantStatus:     "skipped",
			wantReason:     "redbag_claim_unsuccessful",
		},
		{
			name:           "claim_silent_skips_plan_and_replyer",
			decisionAction: "claim",
			replyOnSuccess: false,
			claimStatus:    "claimed",
			wantPlanCalls:  0,
			wantClaimCalls: 1,
			wantReplyCalls: 0,
			wantSends:      0,
			wantStatus:     "skipped",
			wantReason:     "redbag_claimed_silent",
		},
		{
			name:           "silent_decision_does_not_claim_phishing_bag",
			decisionAction: "silent",
			replyOnSuccess: true,
			claimStatus:    "claimed",
			wantPlanCalls:  0,
			wantClaimCalls: 0,
			wantReplyCalls: 0,
			wantSends:      0,
			wantStatus:     "skipped",
			wantReason:     "decision_silent",
		},
		{
			name:           "reply_with_claim_deduplicates_in_plan_turn",
			decisionAction: "reply",
			replyOnSuccess: true,
			claimStatus:    "claimed",
			wantPlanCalls:  1,
			wantClaimCalls: 1,
			wantReplyCalls: 1,
			wantSends:      1,
			wantStatus:     "completed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var planCalls, claimCalls, replyCalls, sends atomic.Int32
			var sawRedBagPrompt, sawThankStrategy bool
			r, _, _ := testRuntime(t, ModelFunc(func(_ context.Context, req ModelRequest, done func(Completion, error)) {
				switch req.Stage {
				case "decision":
					sys := str(get(req.Messages[0], "content"))
					if strings.Contains(sys, "action=claim") && strings.Contains(sys, "redBagClaims") {
						sawRedBagPrompt = true
					}
					args := obj("action", tc.decisionAction, "reasonCode", "redbag_test")
					if tc.decisionAction == "claim" || tc.decisionAction == "reply" {
						_ = args.Set("redBagClaims", []any{obj("messageId", "m-bag", "replyOnSuccess", tc.replyOnSuccess)})
					}
					if tc.decisionAction == "reply" {
						_ = args.Set("targetMessageIds", []any{"m-bag"})
					}
					done(completion([]replyplan.ToolCall{toolCall("participation.decide", args)}, ""), nil)
				case "plan":
					planCalls.Add(1)
					// Deliberately include redbag.claim again to verify deduplication.
					planned := fixturePlan(req, "reply", []any{obj("toolName", "redbag.claim", "arguments", obj("messageId", "m-bag", "replyOnSuccess", true))})
					done(planned, nil)
				case "replyer":
					replyCalls.Add(1)
					if strings.Contains(str(get(req.Messages[0], "content")), "confirmed redbag.claim receipts") {
						sawThankStrategy = true
					}
					sendCall := toolCall("messages.send", obj("operationId", "op", "segments", []any{obj("replyToId", "m-bag", "parts", []any{obj("type", "text", "text", "谢谢老板！")})}))
					done(completion([]replyplan.ToolCall{sendCall}, ""), nil)
				default:
					t.Errorf("unexpected stage %s", req.Stage)
					done(Completion{}, nil)
				}
			}))
			scene := fixtureScene(false)
			if err := r.RegisterScene(scene); err != nil {
				t.Fatal(err)
			}
			r.AddAdapter("fixture", &Adapter{Transport: &dispatch.Adapter{Send: func(_ dispatch.SceneRef, _ dispatch.Segment, _ *dispatch.Signal, before func() error) *dispatch.Future[dispatch.Receipt] {
				if err := before(); err != nil {
					return dispatch.Rejected[dispatch.Receipt](err)
				}
				sends.Add(1)
				return dispatch.Resolved(dispatch.Receipt{Status: dispatch.Sent, MessageID: ptr("out-1")})
			}}})
			redBagDef, err := jsjson.Parse(`{"name":"redbag.claim","effect":"action","description":"Claim a red bag","inputSchema":{"type":"object","properties":{"messageId":{"type":"string"},"replyOnSuccess":{"type":"boolean"}},"required":["messageId"],"additionalProperties":false}}`)
			if err != nil {
				t.Fatal(err)
			}
			removeExt := r.AddExtension(&Extension{
				Tools: []*Object{redBagDef.(*Object)},
				Execute: func(_ context.Context, name string, args any, _ *TurnContext, settle func(any, error)) {
					if name != "redbag.claim" {
						settle(nil, code("tool_unavailable"))
						return
					}
					claimCalls.Add(1)
					o := args.(*Object)
					replyFlag := true
					if b, ok := get(o, "replyOnSuccess").(bool); ok {
						replyFlag = b
					}
					out := obj("status", tc.claimStatus, "sourceMessageId", str(get(o, "messageId")), "replyOnSuccess", replyFlag)
					if tc.claimStatus == "claimed" {
						_ = out.Set("amountFen", float64(888))
					}
					settle(out, nil)
				},
			})
			defer removeExt()

			msg := fixtureMessage(scene.ID, "m-bag", "")
			_ = msg.Set("senderId", "alice")
			_ = msg.Set("parts", []any{obj("type", "redbag", "claimable", true, "description", "恭喜发财")})
			topic, err := r.Ingest(context.Background(), scene.ID, msg, false)
			if err != nil {
				t.Fatal(err)
			}
			handle, err := r.Run(scene.ID, topic, false)
			if err != nil {
				t.Fatal(err)
			}
			res := awaitTurn(t, handle)
			if res.Status != tc.wantStatus {
				t.Fatalf("status got %q (reason=%q err=%v), want %q", res.Status, res.Reason, res.Err, tc.wantStatus)
			}
			if tc.wantReason != "" && res.Reason != tc.wantReason {
				t.Fatalf("reason got %q, want %q", res.Reason, tc.wantReason)
			}
			if !sawRedBagPrompt {
				t.Fatal("decision prompt did not advertise single-step redbag claiming")
			}
			if planCalls.Load() != tc.wantPlanCalls {
				t.Fatalf("plan calls got %d, want %d", planCalls.Load(), tc.wantPlanCalls)
			}
			if claimCalls.Load() != tc.wantClaimCalls {
				t.Fatalf("claim calls got %d, want %d", claimCalls.Load(), tc.wantClaimCalls)
			}
			if replyCalls.Load() != tc.wantReplyCalls {
				t.Fatalf("reply calls got %d, want %d", replyCalls.Load(), tc.wantReplyCalls)
			}
			if sends.Load() != tc.wantSends {
				t.Fatalf("sends got %d, want %d", sends.Load(), tc.wantSends)
			}
			if tc.wantReplyCalls > 0 && !sawThankStrategy {
				t.Fatal("replyer did not receive redbag thank instruction")
			}
		})
	}
}
