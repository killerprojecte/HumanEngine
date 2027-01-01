package botruntime

import (
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/turnwait"
)

type priorityPlannerFixture struct {
	ModelFunc
	configured bool
}

func (m priorityPlannerFixture) HasTurnModelRoute(_ *TurnContext, role string) bool {
	return m.configured && role == "priority-planner"
}
func (m priorityPlannerFixture) PlannerPromptBreakpointsForRole(*TurnContext, string) bool {
	return false
}
func (m priorityPlannerFixture) PlannerWebSearchForRole(*TurnContext, string) ProviderWebSearch {
	return nil
}

func TestPriorityPlannerChoosesOnlyNewEligibleLiveRedBag(t *testing.T) {
	packet := func(id, origin, sender string, claimable bool) *Object {
		return obj("id", id, "origin", origin, "senderId", sender, "status", "available", "parts", []any{obj("type", "redbag", "claimable", claimable)})
	}
	ordinary := obj("id", "text", "origin", "live", "senderId", "alice", "status", "available", "parts", []any{obj("type", "text", "text", "hello")})
	old := packet("old", "live", "alice", true)
	for _, tc := range []struct {
		name, mode            string
		configured, proactive bool
		ids                   []string
		source                *Object
		want                  string
	}{
		{"ordinary-after-redbag", "real", true, false, []string{"text"}, ordinary, "planner"},
		{"eligible-fresh", "real", true, false, []string{"fresh"}, packet("fresh", "live", "alice", true), "priority-planner"},
		{"not-configured", "real", false, false, []string{"fresh"}, packet("fresh", "live", "alice", true), "planner"},
		{"exclusive-other", "real", true, false, []string{"fresh"}, packet("fresh", "live", "alice", false), "planner"},
		{"self", "real", true, false, []string{"fresh"}, packet("fresh", "live", "bot", true), "planner"},
		{"history", "real", true, false, []string{"fresh"}, packet("fresh", "history", "alice", true), "planner"},
		{"simulation", "simulation", true, false, []string{"fresh"}, packet("fresh", "live", "alice", true), "planner"},
		{"proactive", "real", true, true, []string{"fresh"}, packet("fresh", "live", "alice", true), "planner"},
		{"manual-no-wake", "real", true, false, nil, packet("fresh", "live", "alice", true), "planner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &Runtime{services: Services{Models: priorityPlannerFixture{configured: tc.configured}}}
			tr := &turn{context: &TurnContext{Mode: tc.mode}, proactive: tc.proactive}
			if tc.ids != nil {
				tr.wake = &turnwait.Wake{Kind: "run", EventIDs: tc.ids}
			}
			if got := r.plannerRole(tr, []*Object{old, tc.source}); got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}
