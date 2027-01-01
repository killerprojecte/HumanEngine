package pluginmanager

// RegisteredIDs snapshots registration order without invoking plugin hooks.
func (m *Manager) RegisteredIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.order...)
}
