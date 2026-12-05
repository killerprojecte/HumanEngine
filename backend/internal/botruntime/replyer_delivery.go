package botruntime

import (
	"context"
	"strings"

	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

const legacyReplyerDeliveryInstruction = "Use only the single planned delivery tool for all final expression; terminal plain text is not delivered."
const replyerDeliveryInstruction = "Prefer messages.send for all final replies. To send multiple messages, put them in separate segments of one call or return all send calls together with distinct operationIds. Do not repeat tool-sent content in plain text. If you call no tool, return only the final message text, one message per line, without commentary."

// This ceiling bounds one provider response, not the per-call tool schema.
const maxReplyerBatchSegments = 64

func replyerDeliverySchema() *Object {
	schema := cloneJSON(get(contracts, "sendSchema")).(*Object)
	_ = get(get(schema, "properties"), "segments").(*Object).Set("maxItems", float64(maxReplyerBatchSegments))
	return schema
}

func (r *Runtime) deliverReplyerSegments(t *turn, ctx context.Context, op string, segments []any, issues *int) error {
	_, err := r.sendUsingSchema(t, ctx, obj("operationId", op, "segments", segments), replyerDeliverySchema(), true)
	if err != nil {
		*issues++
	}
	return err
}

func (r *Runtime) sendReplyerText(t *turn, ctx context.Context, text string, issues *int) error {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	segments := []any{}
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		segments = append(segments, obj("parts", []any{obj("type", "text", "text", line)}))
		if len(segments) > maxReplyerBatchSegments {
			*issues++
			return code("replyer_delivery_batch_too_large")
		}
	}
	if len(segments) == 0 {
		return nil
	}
	t.result.Reason = "processing_finished"
	return r.deliverReplyerSegments(t, ctx, "replyer-plain-text", segments, issues)
}

func (r *Runtime) sendReplyerBatch(t *turn, ctx context.Context, projection *replyplan.ContextProjection, calls []replyplan.ToolCall, issues *int) error {
	seen := map[string]bool{}
	segments := []any{}
	for _, call := range calls {
		if call.Name != "messages.send" {
			*issues++
			return code("dialogue_forbidden_tool")
		}
		args, err := projection.RestoreArguments(call.Arguments)
		if err != nil {
			*issues++
			return err
		}
		normalizeReplyerSendArguments(args)
		parsed, err := schemaValue(get(contracts, "sendSchema"), args)
		if err != nil {
			*issues++
			return err
		}
		op := str(get(parsed, "operationId"))
		if seen[op] {
			*issues++
			return code("replyer_duplicate_send_operation")
		}
		seen[op] = true
		segments = append(segments, array(get(parsed, "segments"))...)
		if len(segments) > maxReplyerBatchSegments {
			*issues++
			return code("replyer_delivery_batch_too_large")
		}
	}
	// Each call is valid before any send. Use one delivery transaction for
	// duplicate prevention, grounding, ordered dispatch, and partial receipts.
	return r.deliverReplyerSegments(t, ctx, "replyer-send-batch", segments, issues)
}
