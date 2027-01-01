package providertransport

import (
	"slices"

	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/providerwire"
)

// PlannerPromptBreakpoints is a preflight for context projection, not a
// provider choice. Each physical attempt still checks its own compatibility.
func (m *NativeModels) PlannerPromptBreakpoints(role ...string) bool {
	selected := "planner"
	if len(role) > 0 && modelservice.IsPlannerRole(role[0]) {
		selected = role[0]
	}
	return m.Policy.AnyRouteModel(selected, func(model modelservice.Model) bool {
		provider := m.Providers[model.ProviderID]
		return slices.Contains(model.Capabilities, "text") && slices.Contains(model.Capabilities, "tools") &&
			providerwire.SupportsOpenAIPromptBreakpoints(provider.Protocol, provider.BaseURL, model.APIModelName, m.CacheModes[model.ID])
	})
}
