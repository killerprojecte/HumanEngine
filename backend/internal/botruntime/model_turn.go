package botruntime

import (
	"context"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
)

// TurnModelOwner captures the source Router before eligibility/context work.
// Runtime's existing turn-owned state releases it on every terminal path.
// Implementations must not hold scene or turn mutexes while reading config.
type TurnModelOwner interface {
	BeginTurn(context.Context, *TurnContext) error
}

// TurnPlannerCache reads the capability from the already admitted turn router.
type TurnPlannerCache interface {
	PlannerPromptBreakpoints(*TurnContext) bool
}

// TurnRoleModels reads an optional configured route from the already pinned
// router, never a fresh configuration snapshot. Ordinary models need not implement it.
type TurnRoleModels interface {
	HasTurnModelRoute(*TurnContext, string) bool
	PlannerPromptBreakpointsForRole(*TurnContext, string) bool
	PlannerWebSearchForRole(*TurnContext, string) ProviderWebSearch
}

func (r *Runtime) plannerRole(t *turn, sources []*Object) string {
	if t.context.Mode != "real" || t.proactive || t.wake == nil || len(t.wake.EventIDs) == 0 {
		return "planner"
	}
	models, ok := r.services.Models.(TurnRoleModels)
	if !ok || !models.HasTurnModelRoute(t.context, modelservice.PriorityPlannerRole) {
		return "planner"
	}
	// Wake IDs are the actual newly admitted inputs, not the retained history
	// or another topic. A failed/other-recipient red bag is not urgent.
	for _, row := range sources {
		if !contains(t.wake.EventIDs, idOf(row)) || get(row, "origin") != "live" || get(row, "senderId") == "bot" || get(row, "status") != "available" {
			continue
		}
		for _, part := range array(get(row, "parts")) {
			if get(part, "type") == "redbag" {
				if get(part, "claimable") != false {
					return modelservice.PriorityPlannerRole
				}
				break // message_id resolves the first wallet, not later parts.
			}
		}
	}
	return "planner"
}

func (r *Runtime) plannerPromptBreakpoints(turn *TurnContext, role string) bool {
	if role == modelservice.PriorityPlannerRole {
		models, ok := r.services.Models.(TurnRoleModels)
		return ok && models.PlannerPromptBreakpointsForRole(turn, role)
	}
	models, ok := r.services.Models.(TurnPlannerCache)
	return ok && models.PlannerPromptBreakpoints(turn)
}
