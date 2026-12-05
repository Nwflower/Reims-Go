//go:build !windows

package sessionoverlay

type entry struct {
	state State
}

func (m *Manager) upsertPlatform(state State) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.items[state.VMKey] = &entry{state: state}
}

func (m *Manager) removePlatform(vmKey string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, vmKey)
}

func (m *Manager) closePlatform() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.items = map[string]*entry{}
}
