package botruntime

import (
	"context"

	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

func (r *Runtime) replyTurn(t *turn, f *turnFrame, issues *int) error {
	c, s, cfg := t.context, t.state, t.settings
	grounding := f.grounding
	plan := f.plan
	deliveries := f.deliveries
	packedText := f.packedText
	manualContext := f.manualContext
	projection := f.projection
	targets := f.targets
	replyerRecent := f.replyerRecent
	dialogueStage := r.newStage(t, "replyer")
	f.stages = append(f.stages, dialogueStage)
	user := obj("role", "user", "content", packedText)
	r.layout(user, "messages", cfg, nil)
	if f.replyerStableRows != nil {
		_ = user.Set("contextStableRows", float64(*f.replyerStableRows))
	}
	deliveryName := str(get(plan, "deliveryTool"))
	if c.Scene.Kind == "group" && deliveryName == addressedDelivery {
		deliveryName = "messages.send"
	}
	instructions := prompt("replyer")
	if f.redBagClaimed {
		instructions += "\nThank the sender naturally for confirmed redbag.claim receipts where replyOnSuccess is not false. The amountFen field is in fen (100 fen = 1 CNY); only mention amounts from claimed receipts. Do not add an @ or quote merely because a red bag was claimed."
	}
	if deliveryName == "messages.send" {
		instructions += replyerMultiSendInstruction
	}
	if cfg.PromptContextWindowEnabled || f.providerWebEvidence {
		instructions += "\nWhen you use a fact from provider.webSearch, put its supplied source URL next to the claim as a plain clickable link. Do not invent URLs or cite sources omitted from the brief."
	}
	if c.Scene.Kind == "group" {
		instructions += "\n" + replyAddressing
	}
	messages := []*Object{obj("role", "system", "content", cfg.Persona+"\n"+manualContext+"\n"+instructions), user}
	delivery := toolNamed(deliveries, deliveryName)
	rejections, iterations := 0, 0
	for step := 0; step < replyplan.DialogueMaxRounds; step++ {
		if valid, err := r.eligible(c); err != nil {
			return err
		} else if !valid {
			break
		}
		iterations = step + 1
		result, err := r.completion(t, dialogueStage, "replyer", "replyer", messages, []*Object{delivery})
		if err != nil {
			return r.stageError(t, dialogueStage, "replyer", err)
		}
		if valid, err := r.eligible(c); err != nil {
			return err
		} else if !valid {
			break
		}
		messages = append(messages, result.Assistant)
		if len(result.ToolCalls) == 0 {
			// Never reinterpret an explanation after an earlier tool call (including a
			// rejected one), or plain text for a plan that required explicit addressing.
			if step == 0 && str(get(plan, "deliveryTool")) == "messages.send" && result.PlainReplyText != "" {
				if segments := plainReplySegments(result.PlainReplyText); len(segments) > 0 {
					return r.sendReplyerSegments(t, dialogueStage, "replyer-plain-text", segments, issues)
				}
			}
			t.result.Reason = "no_tool_calls"
			if result.Text != "" {
				t.result.Reason = "terminal_text_not_delivered"
			}
			break
		}
		if deliveryName == "messages.send" && len(result.ToolCalls) > 1 {
			return r.sendReplyerBatch(t, dialogueStage, projection, result.ToolCalls, issues)
		}
		discardedBareMention := false
		for _, call := range result.ToolCalls {
			if valid, err := r.eligible(c); err != nil {
				return err
			} else if !valid {
				break
			}
			declared := call.Name == deliveryName
			var output any
			var toolErr error
			if !declared {
				toolErr = code("dialogue_forbidden_tool")
			} else {
				var args any
				args, toolErr = projection.RestoreArguments(call.Arguments)
				if toolErr == nil {
					if call.Name == "messages.send" {
						normalizeReplyerSendArguments(args)
						receipts, e := r.send(t, dialogueStage, args, true)
						toolErr = e
						if len(receipts) == 1 && receipts[0].Detail != nil && *receipts[0].Detail == "mention_without_message" {
							discardedBareMention = true
						}
						output = receiptsValue(receipts)
					} else {
						output, toolErr = r.executeExtensionTool(t, dialogueStage, call.Name, args, "send")
					}
				}
			}
			if toolErr == nil {
				_, toolErr = r.eligible(c)
			}
			if toolErr != nil {
				*issues++
				if len(t.toolIssues) < 16 {
					t.toolIssues = append(t.toolIssues, toolErr)
				}
				if !declared {
					return toolErr
				}
				if _, ok := toolErr.(*GroundingError); ok {
					rejections++
					output = obj("error", "grounding_rejected", "code", toolErr.Error(), "delivered", false)
				} else if call.Name == "messages.send" && toolErr.Error() == "runtime_invalid_tool_input" {
					output = obj("error", "runtime_invalid_tool_input", "hint", "Use the send schema: text parts require type=text and text.", "delivered", false)
				} else if contains([]string{"context_reference_unknown", "context_reference_cross_scene"}, toolErr.Error()) {
					output = obj("error", toolErr.Error(), "delivered", false)
				} else {
					output = obj("error", "Tool unavailable")
				}
			}
			if valid, err := r.eligible(c); err != nil {
				return err
			} else if !valid {
				break
			}
			grounding.ObserveTool(call.Name, output)
			text, err := projection.Stringify(output)
			if err != nil {
				return err
			}
			messages = append(messages, obj("role", "tool", "toolCallId", call.ID, "content", text))
			if r.hasOutcome(t) {
				break
			}
		}
		if r.hasOutcome(t) {
			break
		}
		if discardedBareMention {
			t.result.Status, t.result.Reason = "skipped", "mention_without_message"
			return nil
		}
	}
	if !c.root.Aborted() && !r.hasOutcome(t) {
		if err := context.Cause(dialogueStage); err != nil {
			return r.stageError(t, dialogueStage, "replyer", err)
		}
	}
	if iterations == replyplan.DialogueMaxRounds {
		valid, err := r.eligible(c)
		if err != nil {
			return err
		}
		if valid && t.result.Reason == "processing_finished" {
			t.result.Status = "partial"
			t.result.Reason = "tool_iteration_limit"
		}
	}
	if rejections == 0 || r.hasOutcome(t) {
		return nil
	}
	eligible, err := r.eligible(c)
	if err != nil || !eligible {
		return err
	}
	fallbackTarget := ""
	if len(targets) == 1 && contains(ids(replyerRecent), targets[0]) {
		recalled, err := r.recalled(s, targets[0])
		if err != nil {
			return err
		}
		if !recalled {
			fallbackTarget = targets[0]
		}
	}
	if grounding.HasFeedbackReceipts() && fallbackTarget == "" {
		return nil
	}
	text := ""
	for i := len(replyerRecent) - 1; i >= 0; i-- {
		if get(replyerRecent[i], "senderId") != "bot" {
			text = GroundingText(rawParts(replyerRecent[i]))
			break
		}
	}
	segment := obj("parts", []any{obj("type", "text", "text", GroundingFallback(text))})
	if fallbackTarget != "" {
		_ = segment.Set("replyToId", fallbackTarget)
	}
	_, err = r.send(t, dialogueStage, obj("operationId", "grounding-safe-fallback", "segments", []any{segment}))
	return err
}

// normalizeReplyerSendArguments operates on the fresh copy returned by
// RestoreArguments. Null is the strict wire representation for no quote. Keep
// the unambiguous shorthand fallback for non-strict providers. The send schema
// and all target, grounding, eligibility and delivery checks still run.
func normalizeReplyerSendArguments(args any) {
	for _, segment := range array(get(args, "segments")) {
		if object, ok := segment.(*Object); ok && object != nil {
			if reference, present := object.Get("replyToId"); present && reference == nil {
				object.Delete("replyToId")
			}
		}
		for _, value := range array(get(segment, "parts")) {
			part, ok := value.(*Object)
			if !ok || part == nil || len(part.Members()) != 1 {
				continue
			}
			if _, plainText := get(part, "text").(string); plainText {
				_ = part.Set("type", "text")
			}
		}
	}
}
