package app

import (
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
)

func TestAgentSessionLockPauseResumeAndWriteGuard(t *testing.T) {
	a := &App{}
	vm := driver.VMInfo{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "tahoe-lock-test",
	}
	vmKey := vm.Ref().Key()

	a.beginAgentSession(nil, "reims.autoinstall", vm, "macOS Auto-Install", "stage1_boot_recovery", "lock", true)

	views := a.ActiveAgentSessions()
	if len(views) != 1 {
		t.Fatalf("ActiveAgentSessions len = %d, want 1", len(views))
	}
	if views[0].TakeoverPolicy != "lock" || !views[0].InputLocked || views[0].PausedForUser {
		t.Fatalf("expected active locked session, got %+v", views[0])
	}
	if err := a.checkUserTakeover(vmKey, vm.Name); err != nil {
		t.Fatalf("running locked session should allow plugin QMP writes, got %v", err)
	}

	// Pausing from HUD/UI must unlock VM input and reject any in-flight plugin QMP writes.
	if err := a.PauseAgentSession(vm.DriverID, vm.Name); err != nil {
		t.Fatalf("PauseAgentSession: %v", err)
	}
	views = a.ActiveAgentSessions()
	if len(views) != 1 || !views[0].PausedForUser || views[0].InputLocked {
		t.Fatalf("expected paused & unlocked session, got %+v", views)
	}
	if err := a.checkUserTakeover(vmKey, vm.Name); err == nil {
		t.Fatal("paused session must block in-flight plugin QMP writes")
	}

	// Resuming must re-lock VM input and allow plugin QMP writes again.
	if err := a.ResumeAgentSession(vm.DriverID, vm.Name); err != nil {
		t.Fatalf("ResumeAgentSession: %v", err)
	}
	views = a.ActiveAgentSessions()
	if len(views) != 1 || views[0].PausedForUser || !views[0].InputLocked {
		t.Fatalf("expected resumed & re-locked session, got %+v", views)
	}
	if err := a.checkUserTakeover(vmKey, vm.Name); err != nil {
		t.Fatalf("resumed session should allow plugin QMP writes again, got %v", err)
	}

	a.endAgentSession(nil, "reims.autoinstall", vmKey, "completed")
	if got := len(a.ActiveAgentSessions()); got != 0 {
		t.Fatalf("expected 0 active sessions after end, got %d", got)
	}
}
