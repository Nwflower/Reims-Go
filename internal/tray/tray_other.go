//go:build !windows

package tray

// Manager is a no-op stub on non-Windows platforms.
type Manager struct{}

// Start returns no manager on hosts without a system tray implementation.
func Start(_ []byte, _ string, _ Callbacks) (*Manager, error) {
	return nil, nil
}

func (m *Manager) UpdateTooltip(_ string)     {}
func (m *Manager) Notify(_, _ string, _ bool) {}
func (m *Manager) Close()                     {}
