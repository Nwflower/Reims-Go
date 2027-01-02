package app

import (
	"context"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

func TestFormatSessionStageAndOverlayStep(t *testing.T) {
	cases := []struct {
		loc  i18n.Locale
		raw  string
		want string
	}{
		{i18n.ZhCN, "stage0_preflight", "环境准备"},
		{i18n.ZhCN, "stage1_boot_recovery", "步骤 1 · 进入恢复环境"},
		{i18n.ZhCN, "stage2a_offline_terminal", "步骤 2 · 运行离线安装脚本"},
		{i18n.ZhCN, "stage2_disk_utility", "步骤 2 · 磁盘工具抹盘"},
		{i18n.ZhCN, "stage3_install_wait", "步骤 3 · 等待系统安装"},
		{i18n.ZhCN, "stage3_reinstall_macos", "步骤 3 · 安装 macOS"},
		{i18n.ZhCN, "stage3_wait_reboot", "步骤 3 · 等待系统重启"},
		{i18n.ZhCN, "stage4_finish_install", "步骤 4 · 退出恢复并重启"},
		{i18n.ZhCN, "stage4_setup_assistant", "步骤 4 · 完成设置助理"},
		{i18n.ZhCN, "stage5_wait_reboot", "步骤 5 · 等待系统重启"},
		{i18n.ZhCN, "stage5_guest_tools", "步骤 5 · 安装 Guest Tools"},
		{i18n.ZhCN, "正在抹掉 APFS 磁盘", "正在抹掉 APFS 磁盘"},
		{i18n.EnUS, "stage0_preflight", "Preflight check"},
		{i18n.EnUS, "stage1_boot_recovery", "Step 1 · Boot into Recovery"},
		{i18n.EnUS, "stage2a_offline_terminal", "Step 2 · Run offline installer"},
		{i18n.EnUS, "stage3_install_wait", "Step 3 · Wait for macOS install"},
		{i18n.EnUS, "stage3_wait_reboot", "Step 3 · Waiting for reboot"},
		{i18n.EnUS, "stage4_finish_install", "Step 4 · Exit recovery and restart"},
		{i18n.EnUS, "Step 2/5: Formatting volume", "Step 2/5: Formatting volume"},
	}
	for _, tc := range cases {
		if got := vmsvc.FormatSessionStage(tc.loc, tc.raw); got != tc.want {
			t.Errorf("formatSessionStage(%s, %q) = %q, want %q", tc.loc, tc.raw, got, tc.want)
		}
	}

	a := &App{}
	view := AgentSessionView{
		Stage:       "stage2_disk_utility",
		Message:     "正在抹掉磁盘",
		InputLocked: true,
	}
	step := vmsvc.SessionView(view).Step(i18n.ZhCN)
	if step != "步骤 2 · 磁盘工具抹盘" {
		t.Fatalf("sessionOverlayStep = %q, want 步骤 2 · 磁盘工具抹盘", step)
	}
	status := vmsvc.SessionView(view).StatusLine(i18n.ZhCN, step)
	if status != "画面已锁定防干扰 · 正在抹掉磁盘" {
		t.Fatalf("sessionOverlayStatusLine = %q, want 画面已锁定防干扰 · 正在抹掉磁盘", status)
	}

	// Syncing autoinstall/status progress updates session stage & message without clobbering user pause.
	vm := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "tahoe-step-test"}
	key := vm.Ref().Key()
	a.beginAgentSession(nil, "reims.autoinstall", vm, "macOS Auto-Install", "stage0_preflight", "lock", true)
	a.syncAutoInstallSessionProgress(key, "reims.autoinstall", "stage2_disk_utility", "点击抹掉")
	views := a.activeAgentSessions()
	if len(views) != 1 || views[0].Stage != "stage2_disk_utility" || views[0].Message != "点击抹掉" {
		t.Fatalf("syncAutoInstallSessionProgress did not update session: %+v", views)
	}
	if err := a.PauseAgentSession(vm.DriverID, vm.Name); err != nil {
		t.Fatal(err)
	}
	a.syncAutoInstallSessionProgress(key, "reims.autoinstall", "stage2_disk_utility", "should not overwrite pause msg")
	views = a.activeAgentSessions()
	if views[0].Message == "should not overwrite pause msg" {
		t.Fatalf("syncAutoInstallSessionProgress overwrote paused user message: %+v", views[0])
	}
}

func TestAgentSessionLockPauseResumeAndWriteGuard(t *testing.T) {
	a := &App{}
	vm := driver.VMInfo{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "tahoe-lock-test",
	}
	vmKey := vm.Ref().Key()

	a.beginAgentSession(nil, "reims.autoinstall", vm, "macOS Auto-Install", "stage1_boot_recovery", "lock", true)

	views := a.activeAgentSessions()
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
	views = a.activeAgentSessions()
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
	views = a.activeAgentSessions()
	if len(views) != 1 || views[0].PausedForUser || !views[0].InputLocked {
		t.Fatalf("expected resumed & re-locked session, got %+v", views)
	}
	if err := a.checkUserTakeover(vmKey, vm.Name); err != nil {
		t.Fatalf("resumed session should allow plugin QMP writes again, got %v", err)
	}

	a.endAgentSession(nil, "reims.autoinstall", vmKey, "completed")
	if got := len(a.activeAgentSessions()); got != 0 {
		t.Fatalf("expected 0 active sessions after end, got %d", got)
	}
}

func TestAgentSessionUnboundDiscoveryAndImmediatePIDBind(t *testing.T) {
	a := &App{}
	vm := driver.VMInfo{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "tahoe-bind-test",
	}
	vmKey := vm.Ref().Key()

	if a.hasActiveAgentSessions() || a.hasUnboundAgentSession() {
		t.Fatal("idle app should report no active or unbound agent sessions")
	}

	// Starting a session before the VM PID is known marks it unbound so pollVMs uses fast discovery.
	a.beginAgentSession(nil, "reims.autoinstall", vm, "macOS Auto-Install", "stage0_preflight", "lock", true)
	if !a.hasActiveAgentSessions() || !a.hasUnboundAgentSession() {
		t.Fatal("new session without live PID must be tracked as active & unbound")
	}

	// Binding a freshly observed live PID (e.g., from first screenshot/write or VM start) resolves it immediately.
	a.bindAgentSessionPID(vmKey, 42424, vmsvc.Observation{Key: inventoryKeyLocked(a), Order: a.vm.scanner.Next()})
	if a.hasUnboundAgentSession() {
		t.Fatal("bindAgentSessionPID should clear unbound state immediately")
	}
	if !a.hasActiveAgentSessions() {
		t.Fatal("session should remain active after PID binding")
	}

	// A rate-limited concurrent refresh (stale cache + probe skipped within 300ms)
	// must NOT wipe the already-bound PID back to 0.
	a.mu.Lock()
	a.ctx = context.Background()
	a.vm.lastVMs = nil
	a.vm.lastVMsAt = time.Now()
	a.mu.Unlock()
	a.sessions.mu.Lock()
	a.sessions.active[vmKey].lastPIDProbeAt = time.Now()
	a.sessions.mu.Unlock()
	a.refreshAgentSessionVisuals(vmKey)
	if a.hasUnboundAgentSession() {
		t.Fatal("rate-limited refresh clobbered bound lastOverlayPID back to 0")
	}
	a.closeAgentSessions(true)
}

func TestComputerUseLocaleResolvesAuto(t *testing.T) {
	a := &App{cfg: &config.Config{Locale: i18n.Auto}}
	got := a.computerUseLocale()
	if got == "" || got == i18n.Auto {
		t.Fatalf("computerUseLocale() for Auto = %q, want concrete resolved locale", got)
	}
	if want := i18n.EffectiveLocale(i18n.Auto); got != want {
		t.Fatalf("computerUseLocale() = %q, want %q", got, want)
	}
	a.cfg.Locale = i18n.EnUS
	if got := a.computerUseLocale(); got != i18n.EnUS {
		t.Fatalf("computerUseLocale() for en-US = %q, want en-US", got)
	}
}

func TestCompletedSessionRetainsCompletedOverlayAndUnlocksInput(t *testing.T) {
	a := &App{cfg: &config.Config{Locale: i18n.ZhCN}}
	vm := driver.VMInfo{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "tahoe-recovery-done",
	}
	vmKey := vm.Ref().Key()
	const pluginID = "builtin.macos.autoinstall"

	a.grantEphemeralVMAccess(pluginID, vmKey)
	a.grantProtectedPhase(pluginID, vmKey, driver.PhaseInstaller, 0, true)
	a.beginAgentSession(nil, pluginID, vm, "macOS Auto-Install", "stage3_install_wait", "lock", true)
	a.bindAgentSessionPID(vmKey, 31337, vmsvc.Observation{Key: inventoryKeyLocked(a), Order: a.vm.scanner.Next()})

	// Mark completed (as runner.completeRecoveryOnly does right before EndSession).
	a.sessions.mu.Lock()
	sess := a.sessions.active[vmKey]
	sess.stage = "stage6_desktop_ready"
	sess.status = "completed"
	sess.message = "已完成恢复模式安装并进入 macOS，画面输入已解锁"
	a.sessions.mu.Unlock()

	if step := vmsvc.SessionView(a.activeAgentSessions()[0]).Step(i18n.ZhCN); step != "已完成" {
		t.Fatalf("sessionOverlayStep for completed = %q, want 已完成", step)
	}
	st := a.completedSessionOverlayState(i18n.ZhCN, sess, 31337, true)
	if !st.Completed || st.InputLocked || st.CanPause || st.CanResume {
		t.Fatalf("completed overlay state must unlock input and hide pause/resume: %+v", st)
	}
	if st.StepText != "已完成" || st.CloseLabel != "关闭" {
		t.Fatalf("unexpected completed overlay labels: StepText=%q CloseLabel=%q", st.StepText, st.CloseLabel)
	}

	// Ending the completed session exits active control, revokes grants, and retains completed overlay tracking.
	a.endAgentSession(nil, pluginID, vmKey, "session_ended")
	if len(a.activeAgentSessions()) != 0 {
		t.Fatal("completed session must not remain in ActiveAgentSessions")
	}
	if a.hasEphemeralVMAccess(pluginID, vmKey) {
		t.Fatal("completed session must revoke ephemeral VM access")
	}
	if _, ok := a.lookupProtectedPhaseGrant(pluginID, vmKey); ok {
		t.Fatal("completed session must revoke protected-phase grant")
	}
	if !a.isCompletedOverlay(vmKey) {
		t.Fatal("expected completed overlay marker to remain active until dismissed or VM stops")
	}

	// Polling while VM is stopped cleans up the completed overlay automatically.
	change := a.recordVMList([]driver.VMListItem{{DriverID: vm.DriverID, Name: vm.Name, State: "stopped"}})
	a.cleanupStaleCompletedOverlays(change.live, time.Now().Add(time.Second))
	if a.isCompletedOverlay(vmKey) {
		t.Fatal("completed overlay marker should be cleared when VM stops")
	}
}
