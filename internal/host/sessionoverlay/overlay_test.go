package sessionoverlay

import "testing"

func TestManagerLifecycle(t *testing.T) {
	mgr := NewManager(Callbacks{})
	defer mgr.Close()

	mgr.Upsert(State{VMKey: "builtin.guest.macos:dev", PID: 0, Title: "AI Controlling", StatusLine: "Stage 1", CanPause: true, InputLocked: true})
	if got := mgr.ActiveCount(); got != 1 {
		t.Fatalf("ActiveCount = %d, want 1", got)
	}
	mgr.Upsert(State{VMKey: "builtin.guest.macos:dev", PID: 0, Title: "AI Controlling", StatusLine: "Stage 2", CanResume: true, InputLocked: false})
	if got := mgr.ActiveCount(); got != 1 {
		t.Fatalf("ActiveCount after update = %d, want 1", got)
	}
	mgr.Remove("builtin.guest.macos:dev")
	if got := mgr.ActiveCount(); got != 0 {
		t.Fatalf("ActiveCount after remove = %d, want 0", got)
	}
}
