package botruntime

import (
	"context"

	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

const replyerMultiSendInstruction = "\nSend each mention together with its message text as parts of the same messages.send segment; there is no separate mention tool. For multiple messages, use several segments in one messages.send call or return multiple messages.send calls with distinct operationIds in this same response. Never wait for a tool result just to send the next message."

// Validate all calls before handing one ordered draft to dispatch. Keeping one
// draft preserves reply validation, receipt accounting and stop-on-unknown.
func (r *Runtime) sendReplyerBatch(t *turn, ctx context.Context, projection *replyplan.ContextProjection, calls []replyplan.ToolCall, issues *int) error {
	perCall := get(contracts, "sendSchema")
	var segments []any
	seen := make(map[string]bool, len(calls))
	for _, call := range calls {
		if call.Name != "messages.send" {
			return code("dialogue_forbidden_tool")
		}
		args, err := projection.RestoreArguments(call.Arguments)
		if err != nil {
			return err
		}
		normalizeReplyerSendArguments(args)
		parsed, err := schemaValue(perCall, args)
		if err != nil {
			return err
		}
		op := str(get(parsed, "operationId"))
		if seen[op] {
			return code("replyer_duplicate_send_operation")
		}
		seen[op] = true
		segments = append(segments, array(get(parsed, "segments"))...)
	}
	// Every call already met the normal schema. Hooks may not grow the
	// aggregate beyond the total input size admitted under that schema.
	batch := cloneJSON(perCall).(*Object)
	_ = get(get(batch, "properties"), "segments").(*Object).Set("maxItems", float64(len(segments)))
	receipts, err := r.sendWithSchema(t, ctx, obj("operationId", "replyer-send-batch", "segments", segments), batch, true)
	if err != nil {
		*issues++
		return err
	}
	if len(receipts) == 1 && receipts[0].Detail != nil && *receipts[0].Detail == "mention_without_message" && !r.hasOutcome(t) {
		t.result.Status, t.result.Reason = "skipped", "mention_without_message"
	}
	return nil
}
