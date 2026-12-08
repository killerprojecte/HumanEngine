package botruntime

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode"

	"github.com/killerprojecte/HumanEngine/backend/internal/dispatch"
)

const (
	repeatDelivery    = "messages.repeat"
	addressedDelivery = "messages.send.addressed"
)

const planAddressing = "For ordinary group conversation, select messages.send and default to no @ and no quote. A targetMessageId is context, not an instruction to notify or quote its sender. Only if a specific question, request, or clarification requires someone’s attention, choose deliveryTool messages.send.addressed, target a message from each intended recipient, and state the concrete purpose in strategy. These are plan modes, not callable tools. Casual joking, joining a chain with new text, and echoing do not justify a new @. Use a quote for missing context, not as a default. For a deliberate group echo (复读), set deliveryTool to messages.repeat and select exactly one available recent group member message as the sole targetMessageId and a contextMessageId. Do not include actions, draft wording, quote instructions or additional recipients. Runtime copies supported original text and addressing; text with no original @ or quote stays plain. Do not use echo mode to paraphrase, add a notification, or copy unsupported media."

const replyAddressing = "Default to plain text without @ or a quote. A planned target is not a notification. If the plan uses messages.send.addressed, still call messages.send; use a real mention only when its recipient needs to read or act on a specific, clearly worded message. Put that text in the same outgoing segment. Never send an @ alone, with only an emoji or punctuation, or simply because someone spoke or mentioned you. Multiple people can share a single sentence in one outgoing message. Mention each person at most once within that message. Do not add a redundant @ when the quote already identifies the recipient."

// Each segment is one physical message. Recipients share its text, not text
// from another segment. Preserve the first mention of each eligible recipient.
func normalizeMentions(segments []dispatch.Segment, filter func(string) bool) []dispatch.Segment {
	out := segments[:0]
	for _, segment := range segments {
		parts := fromRawParts(segment.Parts)
		hasMention, hasText, hasBody := false, false, false
		for _, part := range parts {
			switch get(part, "type") {
			case "mention":
				hasMention = true
			case "text":
				text := str(get(part, "text"))
				hasBody = hasBody || strings.TrimSpace(text) != ""
				hasText = hasText || strings.ContainsFunc(text, func(c rune) bool {
					return unicode.IsLetter(c) || unicode.IsNumber(c)
				})
			default:
				hasBody = true
			}
		}
		if hasMention {
			if !hasBody {
				continue
			}
			var seen map[string]bool
			kept := make([]json.RawMessage, 0, len(parts))
			for i, part := range parts {
				if get(part, "type") == "mention" {
					id := str(get(part, "userId"))
					if !hasText || seen[id] || filter != nil && !filter(id) {
						continue
					}
					if seen == nil {
						seen = make(map[string]bool)
					}
					seen[id] = true
				}
				kept = append(kept, segment.Parts[i])
			}
			segment.Parts = kept
		}
		out = append(out, segment)
	}
	return out
}

// Echo supported structured content; never reconstruct a mention or quote
// from text, infer one from the sender, or echo a different source.
func repeatSegment(group bool, sceneID string, plan *Object, recent []*Object) (string, *dispatch.Segment) {
	targets := stringsOf(get(plan, "targetMessageIds"))
	if !group || get(plan, "action") != "reply" || len(targets) != 1 || len(array(get(plan, "actions"))) != 0 || len(array(get(plan, "assets"))) != 0 {
		return "", nil
	}
	ids := make(map[string]bool, len(recent))
	var source *Object
	for _, row := range recent {
		if get(row, "status") != "available" || get(row, "sceneId") != sceneID {
			continue
		}
		id := idOf(row)
		ids[id] = true
		if id == targets[0] && str(get(row, "senderId")) != "" && get(row, "senderId") != "bot" {
			source = row
		}
	}
	if source == nil {
		return "", nil
	}
	parts := []any{}
	for _, part := range array(get(source, "parts")) {
		switch get(part, "type") {
		case "text":
			parts = append(parts, obj("type", "text", "text", get(part, "text")))
		case "mention":
			parts = append(parts, obj("type", "mention", "userId", get(part, "userId")))
		default:
			return "", nil
		}
	}
	value, err := schemaValue(get(contracts, "sendSchema"), obj("operationId", repeatDelivery, "segments", []any{obj("parts", parts)}))
	if err != nil {
		return "", nil
	}
	normalized := normalizeMentions(segmentsFrom(get(value, "segments")), nil)
	if len(normalized) != 1 {
		return "", nil
	}
	segment := normalized[0]
	if quote := str(get(source, "replyToId")); quote != "" {
		if !ids[quote] || quote == targets[0] {
			return "", nil
		}
		segment.ReplyToID = ptr(quote)
	}
	return targets[0], &segment
}

func sameRepeat(segments []dispatch.Segment, expected *dispatch.Segment) bool {
	if len(segments) != 1 {
		return false
	}
	actual := segments[0]
	if (actual.ReplyToID == nil) != (expected.ReplyToID == nil) ||
		(actual.ReplyToID != nil && *actual.ReplyToID != *expected.ReplyToID) ||
		len(actual.Parts) != len(expected.Parts) {
		return false
	}
	for i := range actual.Parts {
		if !bytes.Equal(actual.Parts[i], expected.Parts[i]) {
			return false
		}
	}
	return true
}
