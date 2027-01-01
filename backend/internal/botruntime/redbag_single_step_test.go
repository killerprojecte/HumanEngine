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

type priorityRedBagModel struct {
	fn ModelFunc
}

func (m priorityRedBagModel) Start(c context.Context, r ModelRequest, s func(Completion, error)) {
	m.fn(c, r, s)
}
func (m priorityRedBagModel) HasTurnModelRoute(_ *TurnContext, role string) bool {
	return role == "priority-planner"
}
func (m priorityRedBagModel) PlannerPromptBreakpointsForRole(_ *TurnContext, _ string) bool {
	return false
}
func (m priorityRedBagModel) PlannerWebSearchForRole(_ *TurnContext, _ string) ProviderWebSearch {
	return nil
}

func TestRedBagFastDecisionMessagesStayMinimal(t *testing.T) {
	r, _, _ := testRuntime(t, ModelFunc(func(_ context.Context, _ ModelRequest, done func(Completion, error)) {
		done(Completion{}, nil)
	}))
	recent := make([]*Object, 0, 14)
	for i := 0; i < 12; i++ {
		msg := obj(
			"id", "m-old-"+string(rune('a'+i)),
			"origin", "live",
			"status", "available",
			"senderId", "u1",
			"senderDisplayName", "Alice",
			"sourceEventRef", "huge-source-ref-should-be-dropped",
			"parts", []any{
				obj("type", "text", "text", strings.Repeat("长", 220)),
				obj("type", "media", "mediaType", "image/png", "description", "A very long VLM screenshot description"),
			},
		)
		recent = append(recent, msg)
	}
	bag := obj(
		"id", "m-bag",
		"origin", "live",
		"status", "available",
		"senderId", "u2",
		"senderDisplayName", "Bob",
		"parts", []any{obj("type", "redbag", "claimable", true, "description", "恭喜发财")},
	)
	recent = append(recent, bag)
	projection := replyplan.NewContextProjection("scene")
	manualRule := "Only claim red bags from trusted friends, never phishing packets."
	ft := &turn{settings: r.config()}
	msgs, err := r.redBagFastDecisionMessages(ft, projection, recent, manualRule, map[string]bool{"m-bag": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("expected 2 compact messages, got %d", len(msgs))
	}
	sys := str(get(msgs[0], "content"))
	user := str(get(msgs[1], "content"))
	for _, required := range []string{
		"Fixture persona",
		manualRule,
		prompt("decision"),
		"action=claim",
		"redBagClaims",
	} {
		if !strings.Contains(sys, required) {
			t.Fatalf("fast system prompt missing full instruction %q", required)
		}
	}
	for _, forbidden := range []string{
		"huge-source-ref-should-be-dropped",
		"A very long VLM screenshot description",
		"manualContext",
		"globalState",
		"localState",
		"imageContext",
	} {
		if strings.Contains(user, forbidden) {
			t.Fatalf("fast decision user payload leaked heavy field %q", forbidden)
		}
	}
	parsed, err := jsjson.Parse(user)
	if err != nil {
		t.Fatalf("invalid compact JSON payload: %v", err)
	}
	payload := parsed.(*Object)
	if len(array(get(payload, "redBags"))) != 1 {
		t.Fatalf("expected 1 target redbag, got %d", len(array(get(payload, "redBags"))))
	}
	ctxRows := array(get(payload, "context"))
	if len(ctxRows) != 8 {
		t.Fatalf("expected at most 8 context messages, got %d", len(ctxRows))
	}
	for _, row := range ctxRows {
		for _, part := range array(get(row, "parts")) {
			if get(part, "type") == "text" {
				if tx := str(get(part, "text")); len([]rune(tx)) > 175 {
					t.Fatalf("context text not truncated: len=%d", len([]rune(tx)))
				}
			}
		}
	}
	bagRow := array(get(payload, "redBags"))[0]
	bagParts := array(get(bagRow, "parts"))
	if len(bagParts) != 1 || str(get(bagParts[0], "description")) != "恭喜发财" {
		t.Fatalf("redbag part description lost in compact payload: %+v", bagParts)
	}
	projectedBagID := str(get(bagRow, "id"))
	if !strings.HasPrefix(projectedBagID, "m") {
		t.Fatalf("projected bag id got %q, want m-prefixed message alias", projectedBagID)
	}
	restored, err := projection.RestoreArguments(obj("action", "claim", "redBagClaims", []any{obj("messageId", projectedBagID)}))
	if err != nil {
		t.Fatalf("restore projected bag id failed: %v", err)
	}
	if got := str(get(array(get(restored, "redBagClaims"))[0], "messageId")); got != "m-bag" {
		t.Fatalf("restored bag id got %q, want m-bag", got)
	}
}

func TestRedBagFastPathSkipsDescribeImagesAndUsesCompactDecision(t *testing.T) {
	var describeCalls, planCalls, claimCalls, replyCalls atomic.Int32
	var sawCompactDecision, sawPriorityRole atomic.Bool
	r, _, _ := testRuntime(t, priorityRedBagModel{fn: func(_ context.Context, req ModelRequest, done func(Completion, error)) {
		switch req.Stage {
		case "decision":
			sawPriorityRole.Store(req.Role == "priority-planner")
			sys := str(get(req.Messages[0], "content"))
			user := str(get(req.Messages[1], "content"))
			if strings.Contains(sys, "Fixture persona") && strings.Contains(sys, prompt("decision")) && strings.Contains(user, `"redBags"`) && strings.Contains(user, `"context"`) && !strings.Contains(user, `"manualContext"`) && !strings.Contains(user, `"imageContext"`) {
				sawCompactDecision.Store(true)
			}
			args := obj("action", "claim", "reasonCode", "fast_redbag", "redBagClaims", []any{obj("messageId", "m-bag", "replyOnSuccess", true)})
			done(completion([]replyplan.ToolCall{toolCall("participation.decide", args)}, ""), nil)
		case "plan":
			planCalls.Add(1)
			done(fixturePlan(req, "reply", nil), nil)
		case "replyer":
			replyCalls.Add(1)
			sendCall := toolCall("messages.send", obj("operationId", "op", "segments", []any{obj("replyToId", "m-bag", "parts", []any{obj("type", "text", "text", "谢谢老板！")})}))
			done(completion([]replyplan.ToolCall{sendCall}, ""), nil)
		default:
			t.Errorf("unexpected stage %s", req.Stage)
			done(Completion{}, nil)
		}
	}})
	scene := fixtureScene(false)
	if err := r.RegisterScene(scene); err != nil {
		t.Fatal(err)
	}
	r.AddAdapter("fixture", &Adapter{Transport: &dispatch.Adapter{Send: func(_ dispatch.SceneRef, _ dispatch.Segment, _ *dispatch.Signal, before func() error) *dispatch.Future[dispatch.Receipt] {
		if err := before(); err != nil {
			return dispatch.Rejected[dispatch.Receipt](err)
		}
		return dispatch.Resolved(dispatch.Receipt{Status: dispatch.Sent, MessageID: ptr("out-1")})
	}}})
	claimTool, err := jsjson.Parse(`{"name":"redbag.claim","effect":"action","description":"Claim a red bag","inputSchema":{"type":"object","properties":{"messageId":{"type":"string"},"replyOnSuccess":{"type":"boolean"}},"required":["messageId"],"additionalProperties":false}}`)
	if err != nil {
		t.Fatal(err)
	}
	removeExt := r.AddExtension(&Extension{
		ToolsForTurn: func(*TurnContext) []*Object { return []*Object{claimTool.(*Object).Clone()} },
		DescribeImages: func(_ context.Context, _ *TurnContext, _ []*Object, settle func(any, error)) {
			describeCalls.Add(1)
			settle("should not run", nil)
		},
		Execute: func(_ context.Context, name string, args any, _ *TurnContext, settle func(any, error)) {
			if name == "redbag.claim" {
				claimCalls.Add(1)
				o := args.(*Object)
				settle(obj("status", "claimed", "sourceMessageId", str(get(o, "messageId")), "replyOnSuccess", true, "amountFen", float64(66)), nil)
				return
			}
			settle(nil, code("tool_unavailable"))
		},
	})
	defer removeExt()

	imgMsg := fixtureMessage(scene.ID, "m-img", "")
	_ = imgMsg.Set("senderId", "alice")
	_ = imgMsg.Set("timestamp", fixtureEpoch-1000)
	_ = imgMsg.Set("parts", []any{obj("type", "media", "mediaType", "image/png")})
	if _, err := r.Ingest(context.Background(), scene.ID, imgMsg, false); err != nil {
		t.Fatal(err)
	}
	bagMsg := fixtureMessage(scene.ID, "m-bag", "")
	_ = bagMsg.Set("senderId", "bob")
	_ = bagMsg.Set("parts", []any{obj("type", "redbag", "claimable", true, "title", "抢红包")})
	topic, err := r.Ingest(context.Background(), scene.ID, bagMsg, true)
	if err != nil {
		t.Fatal(err)
	}
	s := r.state(scene.ID)
	s.mu.Lock()
	wake := s.admissions[topic].TakeUrgentReady()
	if wake == nil {
		s.mu.Unlock()
		t.Fatal("expected urgent wake for incoming claimable red bag")
	}
	delete(s.urgentTopics, topic)
	tk, err := r.startLocked(s, topic, false, wake)
	r.publishLocked(s)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	go r.execute(tk)
	res := awaitTurn(t, &TurnHandle{tk.done, tk.result})
	if res.Status != "completed" {
		t.Fatalf("status got %q (reason=%q err=%v), want completed", res.Status, res.Reason, res.Err)
	}
	if describeCalls.Load() != 0 {
		t.Fatalf("DescribeImages called %d times on urgent red bag wake, want 0", describeCalls.Load())
	}
	if !sawCompactDecision.Load() {
		t.Fatal("decision did not use compact redbag fast payload")
	}
	if !sawPriorityRole.Load() {
		t.Fatal("decision did not route through priority-planner")
	}
	if planCalls.Load() != 0 {
		t.Fatalf("plan calls got %d, want 0", planCalls.Load())
	}
	if claimCalls.Load() != 1 {
		t.Fatalf("claim calls got %d, want 1", claimCalls.Load())
	}
	if replyCalls.Load() != 1 {
		t.Fatalf("reply calls got %d, want 1", replyCalls.Load())
	}
}

func TestRedBagUrgentWakeSkipsDebounceAndGroupCooldown(t *testing.T) {
	r, _, clock := testRuntime(t, ModelFunc(func(_ context.Context, _ ModelRequest, done func(Completion, error)) {
		done(Completion{}, nil)
	}))
	cfg := r.config()
	cfg.DebounceMS = 5000
	cfg.MaxWaitMS = 10000
	cfg.DirectCooldownMS = 30000
	cfg.GroupCooldownMS = 30000
	if err := r.Configure(cfg); err != nil {
		t.Fatal(err)
	}
	scene := fixtureScene(false)
	if err := r.RegisterScene(scene); err != nil {
		t.Fatal(err)
	}
	normal := fixtureMessage(scene.ID, "m-normal", "")
	_ = normal.Set("senderId", "alice")
	_ = normal.Set("timestamp", clock.Now())
	_ = normal.Set("parts", []any{obj("type", "text", "text", "大家在聊啥")})
	topic, err := r.Ingest(context.Background(), scene.ID, normal, true)
	if err != nil {
		t.Fatal(err)
	}
	s := r.state(scene.ID)
	s.mu.Lock()
	s.lastAutomatic["group"] = clock.Now()
	s.lastAutomatic["direct"] = clock.Now()
	urgentBefore := s.urgentTopics[topic]
	s.mu.Unlock()
	if urgentBefore {
		t.Fatal("ordinary message unexpectedly marked topic urgent")
	}
	bag := fixtureMessage(scene.ID, "m-bag", "")
	_ = bag.Set("senderId", "bob")
	_ = bag.Set("timestamp", clock.Now())
	_ = bag.Set("parts", []any{obj("type", "redbag", "claimable", true, "title", "来领")})
	bagTopic, err := r.Ingest(context.Background(), scene.ID, bag, true)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	urgentAfter := s.urgentTopics[bagTopic]
	due, _ := r.automaticDueLocked(s, s.admissions[bagTopic])
	s.mu.Unlock()
	if !urgentAfter {
		t.Fatal("incoming claimable red bag did not mark topic urgent")
	}
	if due <= clock.Now() {
		t.Fatalf("expected cooldown to normally hold back at now=%v, got due=%v", clock.Now(), due)
	}
	clock.mu.Lock()
	timerCount := len(clock.timers)
	var lastAt float64
	if timerCount > 0 {
		lastAt = clock.timers[timerCount-1].at
	}
	clock.mu.Unlock()
	if timerCount == 0 {
		t.Fatal("expected immediate timer to be scheduled for urgent red bag")
	}
	if lastAt != clock.Now() {
		t.Fatalf("urgent red bag timer scheduled at %v, want %v (0ms delay)", lastAt, clock.Now())
	}
}
