//go:build !windows

package overlay

import "sync"

// WindowManager is a lightweight headless/stubbed overlay manager off Windows
// (Linux native mode renders inside its Wayland compositor layer).
type WindowManager struct {
	mu    sync.Mutex
	state CardState
}

// ReleaseHeldModifiers is a no-op off Windows.
func ReleaseHeldModifiers() {}

// StartWindowManager initializes a no-op overlay manager off Windows.
func StartWindowManager(_ func(Action)) (*WindowManager, error) {
	return StartWindowManagerWithEvents(nil)
}

// StartWindowManagerWithEvents initializes a no-op overlay manager off Windows.
func StartWindowManagerWithEvents(_ func(ActionEvent)) (*WindowManager, error) {
	return &WindowManager{}, nil
}

// Update stores the latest CardState.
func (wm *WindowManager) Update(state CardState) {
	_ = wm.UpdateSync(state)
}

// UpdateSync stores the latest CardState synchronously.
func (wm *WindowManager) UpdateSync(state CardState) error {
	if wm == nil {
		return nil
	}
	wm.mu.Lock()
	wm.state = state
	wm.mu.Unlock()
	return nil
}

// PaintCount reports completed paint passes (always 0 on headless stub).
func (*WindowManager) PaintCount() uint64 { return 0 }

// CardSessionGen returns the SessionGen bound to the current card.
func (wm *WindowManager) CardSessionGen() uint64 {
	if wm == nil {
		return 0
	}
	wm.mu.Lock()
	defer wm.mu.Unlock()
	return wm.state.SessionGen
}

// Close releases resources.
func (*WindowManager) Close() {}
