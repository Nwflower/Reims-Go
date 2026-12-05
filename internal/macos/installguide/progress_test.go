package installguide

import (
	"testing"
)

func TestPostInstallHandoffSaveAndAdvance(t *testing.T) {
	dir := t.TempDir()
	const vmName = "tahoe-auto"

	if HasPostInstallCheckpoint(dir, vmName) {
		t.Fatal("fresh VM dir should not have a post-install checkpoint")
	}

	// Stage 4 finish_install saves a setup handoff pinned to the old boot PID.
	if err := SavePostInstallHandoff(dir, vmName, Offline, "offline-installer-tahoe.img", StepSetup, 1001); err != nil {
		t.Fatalf("SavePostInstallHandoff: %v", err)
	}
	if !HasPostInstallCheckpoint(dir, vmName) {
		t.Fatal("expected HasPostInstallCheckpoint true after SavePostInstallHandoff")
	}

	// Stopping before restart (same PID) resumes at restartPending.
	sameBoot := Guide{Name: vmName, PID: 1001}
	if !sameBoot.Resume(dir, "", false) || sameBoot.initial != restartPending {
		t.Fatalf("same-PID Resume = (%v, %s), want (true, %s)", sameBoot.Resume(dir, "", false), sameBoot.initial, restartPending)
	}

	// AdvancePostInstallHandoff(StepSetup) must preserve the existing RestartFrom guard.
	if err := AdvancePostInstallHandoff(dir, vmName, Offline, StepSetup); err != nil {
		t.Fatalf("AdvancePostInstallHandoff(StepSetup): %v", err)
	}
	sameBoot = Guide{Name: vmName, PID: 1001}
	if !sameBoot.Resume(dir, "", false) || sameBoot.initial != restartPending {
		t.Fatalf("AdvancePostInstallHandoff(StepSetup) lost restartPending guard: got %s", sameBoot.initial)
	}

	// After restart (new PID), recovery_only completion resumes at Setup Assistant (step 1/6).
	nextBoot := Guide{Name: vmName, PID: 2002}
	if !nextBoot.Resume(dir, "", false) || nextBoot.initial != setup || nextBoot.Kind != Offline {
		t.Fatalf("post-restart Resume = (kind=%d, initial=%s), want (Offline, %s)", nextBoot.Kind, nextBoot.initial, setup)
	}

	// Full-mode completion advances setup -> desktop while preserving Kind/Media.
	if err := AdvancePostInstallHandoff(dir, vmName, BuiltIn, StepDesktop); err != nil {
		t.Fatalf("AdvancePostInstallHandoff(StepDesktop): %v", err)
	}
	desktopBoot := Guide{Name: vmName, PID: 2002}
	if !desktopBoot.Resume(dir, "", false) || desktopBoot.initial != desktop || desktopBoot.Kind != Offline {
		t.Fatalf("desktop Resume = (kind=%d, initial=%s), want (Offline, %s)", desktopBoot.Kind, desktopBoot.initial, desktop)
	}

	// Never downgrade desktop back to setup.
	if err := AdvancePostInstallHandoff(dir, vmName, Offline, StepSetup); err != nil {
		t.Fatalf("AdvancePostInstallHandoff downgrade check: %v", err)
	}
	desktopBoot = Guide{Name: vmName, PID: 2002}
	if !desktopBoot.Resume(dir, "", false) || desktopBoot.initial != desktop {
		t.Fatalf("desktop regressed to %s", desktopBoot.initial)
	}

	// Never downgrade an active Guest Tools step back to desktop.
	toolsGuide := Guide{Name: vmName, Kind: Offline, dir: dir, media: "offline-installer-tahoe.img"}
	if err := toolsGuide.save(toolsTerminal, 0); err != nil {
		t.Fatalf("save toolsTerminal: %v", err)
	}
	if err := AdvancePostInstallHandoff(dir, vmName, Offline, StepDesktop); err != nil {
		t.Fatalf("AdvancePostInstallHandoff over toolsTerminal: %v", err)
	}
	toolsBoot := Guide{Name: vmName, PID: 3003, ToolsAttached: true}
	if !toolsBoot.Resume(dir, "", false) || toolsBoot.initial != toolsTerminal {
		t.Fatalf("toolsTerminal regressed to %s", toolsBoot.initial)
	}

	// Built-in recovery preserves StepRestored when advancing with StepSetup.
	builtInDir := t.TempDir()
	if err := SavePostInstallHandoff(builtInDir, vmName, BuiltIn, "", StepRestored, 4001); err != nil {
		t.Fatalf("SavePostInstallHandoff(BuiltIn): %v", err)
	}
	if err := AdvancePostInstallHandoff(builtInDir, vmName, Offline, StepSetup); err != nil {
		t.Fatalf("AdvancePostInstallHandoff over StepRestored: %v", err)
	}
	restoredBoot := Guide{Name: vmName, PID: 4002}
	if !restoredBoot.Resume(builtInDir, "", false) || restoredBoot.initial != restored || restoredBoot.Kind != BuiltIn {
		t.Fatalf("BuiltIn restored Resume = (kind=%d, initial=%s), want (BuiltIn, %s)", restoredBoot.Kind, restoredBoot.initial, restored)
	}

	// AdvancePostInstallHandoff(StepDesktop) must preserve a pending RestartFrom
	// guard when the checkpoint is already at StepDesktop.
	desktopGuardDir := t.TempDir()
	if err := SavePostInstallHandoff(desktopGuardDir, vmName, Offline, "offline-installer-tahoe.img", StepDesktop, 5001); err != nil {
		t.Fatalf("SavePostInstallHandoff(StepDesktop): %v", err)
	}
	if err := AdvancePostInstallHandoff(desktopGuardDir, vmName, Offline, StepDesktop); err != nil {
		t.Fatalf("AdvancePostInstallHandoff(StepDesktop) with pending restartFrom: %v", err)
	}
	sameDesktopBoot := Guide{Name: vmName, PID: 5001}
	if !sameDesktopBoot.Resume(desktopGuardDir, "", false) || sameDesktopBoot.initial != restartPending {
		t.Fatalf("AdvancePostInstallHandoff(StepDesktop) dropped RestartFrom guard: got %s", sameDesktopBoot.initial)
	}
}
