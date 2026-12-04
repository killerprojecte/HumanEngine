package botruntime

import "github.com/killerprojecte/HumanEngine/backend/internal/replytrace"

// Record only the accepted decisions from the schemas, not model messages,
// raw function arguments, action payloads, or the fetched evidence.
func (t *turn) recordDecisions(decision, plan *Object) {
	trace := t.replyTrace
	if trace == nil {
		return
	}
	trace.Participation = &replytrace.Participation{
		Action:     str(get(decision, "action")),
		ReasonCode: str(get(decision, "reasonCode")),
	}
	trace.Action = str(get(plan, "action"))
	trace.DeliveryTool = str(get(plan, "deliveryTool"))
	trace.TargetIDs = stringsOf(get(plan, "targetMessageIds"))
	trace.ContextIDs = stringsOf(get(plan, "contextMessageIds"))
	details := &replytrace.Plan{
		Strategy:        str(get(plan, "strategy")),
		Constraints:     stringsOf(get(plan, "constraints")),
		ExpressionGoals: stringsOf(get(plan, "expressionGoals")),
	}
	for _, fact := range array(get(plan, "facts")) {
		details.Facts = append(details.Facts, replytrace.Fact{
			Text:        str(get(fact, "text")),
			EvidenceIDs: stringsOf(get(fact, "evidenceIds")),
		})
	}
	trace.Plan = details
}
