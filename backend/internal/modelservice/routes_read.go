package modelservice

// HasConfiguredRoute mirrors Engine's configured ordered-model list presence,
// not candidate usability or a successful provider availability probe.
func (p *Policy) HasConfiguredRoute(role string) bool {
	if p == nil {
		return false
	}
	for _, r := range p.config.Routes {
		if r.Role == role && len(r.OrderedModelIDs) > 0 {
			return true
		}
	}
	return false
}

// AnyRouteModel checks immutable configuration without building or cloning a
// candidate list. The actual request still selects on its complete capability set.
func (p *Policy) AnyRouteModel(role string, matches func(Model) bool) bool {
	r := p.route(role)
	if r == nil {
		return false
	}
	for _, id := range r.OrderedModelIDs {
		for _, model := range p.config.Models {
			if model.ID == id && matches(model) {
				return true
			}
		}
	}
	return false
}
