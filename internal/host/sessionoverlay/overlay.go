package sessionoverlay

import "sync"

// State describes the live Agent/automation session banner shown on a VM window.
type State struct {
	VMKey         string
	PID           uint32
	Locale        string
	Title         string
	StepBadge     string
	StepText      string
	StatusLine    string
	Completed     bool
	CanPause      bool
	PauseLabel    string
	CanResume     bool
	ResumeLabel   string
	StopLabel     string
	CloseLabel    string
	CollapseLabel string
	InputLocked   bool
	Dark          bool
}

// Callbacks connects overlay button clicks back to the host application.
type Callbacks struct {
	OnStop    func(vmKey string)
	OnPause   func(vmKey string)
	OnResume  func(vmKey string)
	OnDismiss func(vmKey string)
}

// Manager coordinates one Win32 floating banner per active VM session.
// It is host-owned and driver-agnostic so it works across all process-backed VMs.
type Manager struct {
	cb Callbacks

	mu     sync.Mutex
	closed bool
	items  map[string]*entry
}

// NewManager creates an idle overlay manager. No OS threads or windows are
// created until Upsert is called for an active session.
func NewManager(cb Callbacks) *Manager {
	return &Manager{
		cb:    cb,
		items: make(map[string]*entry),
	}
}

// Upsert starts or updates the floating overlay for state.VMKey.
func (m *Manager) Upsert(state State) {
	if m == nil || state.VMKey == "" {
		return
	}
	if state.StopLabel == "" {
		state.StopLabel = "Stop"
	}
	if state.CloseLabel == "" {
		state.CloseLabel = "Close"
	}
	if state.PauseLabel == "" {
		state.PauseLabel = "Pause"
	}
	if state.ResumeLabel == "" {
		state.ResumeLabel = "Resume"
	}
	if state.CollapseLabel == "" {
		state.CollapseLabel = "Collapse"
	}
	if state.Completed {
		state.InputLocked = false
		state.CanPause = false
		state.CanResume = false
	}
	if state.StepText != "" && state.StepBadge == "" {
		state.StepBadge = "Step"
	}
	m.upsertPlatform(state)
}

// Remove closes and removes the floating overlay for vmKey.
func (m *Manager) Remove(vmKey string) {
	if m == nil || vmKey == "" {
		return
	}
	m.removePlatform(vmKey)
}

// ActiveCount reports how many overlays are currently tracked.
func (m *Manager) ActiveCount() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}

// Close tears down all overlays.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.closePlatform()
}
