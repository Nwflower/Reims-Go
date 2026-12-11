package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/macos/installguide"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

const testAutoInstallPluginID = guest.IDAutoInstall

func syncGuidesForTest(
	ctx context.Context,
	a *App,
	gm *installguide.Manager,
	vms []driver.VMListItem,
	shown map[string]driver.VMInfo,
	checked map[int]bool,
	loc i18n.Locale,
) bool {
	return (&guideTracker{a: a, mgr: gm, checked: checked}).startMissing(ctx, vms, shown, loc)
}

func TestInstallGuideFollowsBootMedia(t *testing.T) {
	d := reims.VMDetail{Directory: t.TempDir()}
	for _, test := range []struct {
		marker, path string
		want         installguide.Kind
		show         bool
	}{
		{"", "", installguide.BuiltIn, false}, {"want", "", installguide.BuiltIn, false},
		{"on", "", installguide.BuiltIn, true}, {"restore", "", installguide.BuiltIn, false},
		{"", "BaseSystem.img", installguide.Online, true}, {"", "offline-installer-tahoe.img", installguide.Offline, true},
	} {
		startprep.WriteRecoveryMarker(d.Directory, test.marker)
		d.HasInstaller, d.InstallerPath = test.path != "", test.path
		if kind, show := installGuideKind(d); kind != test.want || show != test.show {
			t.Errorf("%+v: got (%d,%t)", test, kind, show)
		}
	}
}

func TestInstallGuideFollowsPluginSwitch(t *testing.T) {
	dataRoot := t.TempDir()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: dataRoot, HostVersion: "0.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	cfg := config.Default()
	cfg.DataRoot = dataRoot
	cfg.Locale = i18n.ZhCN
	a := &App{
		cfg:       cfg,
		pluginMgr: mgr,
		themeMode: "dark",
		pollWake:  make(chan struct{}, 1),
	}

	if loc, th := a.guidePreferences(); loc != i18n.ZhCN || th != installguide.ThemeDark {
		t.Fatalf("guidePreferences = (%q, %q)", loc, th)
	}

	cb := builtin.HostCallbacks{
		GetConfig:         func() config.Config { return *cfg },
		SyncInstallGuides: a.wakePoll,
	}
	if err := builtin.RegisterAll(mgr.Registry(), cb, nil); err != nil {
		t.Fatal(err)
	}
	if err := guest.Register(mgr.Registry(), cb, mgr.DesiredFor); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())

	if !a.installGuideEnabled() {
		t.Fatal("expected install guide enabled when plugin is active")
	}

	// Drain initial SyncInstallGuides wakeup.
	select {
	case <-a.pollWake:
	default:
		t.Fatal("expected initial SyncInstallGuides to wake poll")
	}

	// Disabling the plugin removes the service and closes the guide manager.
	if err := mgr.Registry().SetDesired(context.Background(), guest.ID, false); err != nil {
		t.Fatal(err)
	}
	if a.installGuideEnabled() || a.getInstallGuideManager() != nil {
		t.Fatal("expected install guide disabled after plugin toggle off")
	}

	// Re-enabling restores the service and wakes pollVMs to attach running VMs.
	if err := mgr.Registry().SetDesired(context.Background(), guest.ID, true); err != nil {
		t.Fatal(err)
	}
	if !a.installGuideEnabled() {
		t.Fatal("expected install guide enabled after plugin toggle on")
	}
	select {
	case <-a.pollWake:
	default:
		t.Fatal("expected re-enabling builtin.install-guide to wake poll")
	}
}

func newInstallGuideTestApp(t *testing.T) (*App, *plugin.Manager) {
	t.Helper()
	dataRoot := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = dataRoot
	cfg.Locale = i18n.ZhCN
	a := &App{
		cfg:       cfg,
		themeMode: "dark",
		pollWake:  make(chan struct{}, 1),
	}
	var mgr *plugin.Manager
	var err error
	mgr, err = plugin.NewManager(plugin.ManagerOptions{
		DataRoot:    dataRoot,
		HostVersion: "0.3.0",
		HostHandlers: func(pluginID string) map[string]plugin.RPCRequestHandler {
			return a.hostAPISvc().Handlers(mgr, pluginID)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mgr.Close() })
	a.pluginMgr = mgr

	cb := builtin.HostCallbacks{
		GetConfig:         func() config.Config { return *cfg },
		SyncInstallGuides: a.wakePoll,
		GetSetting: func(pluginID, vmName, key string) (any, bool) {
			v, ok := mgr.GetSettings(pluginID, vmName, false)[key]
			return v, ok
		},
		PluginDataDir: mgr.Layout().DataDir,
		PluginLogPath: mgr.Layout().LogPath,
		CallHostAPI:   mgr.CallHostAPI,
	}
	if err := builtin.RegisterAll(mgr.Registry(), cb, mgr.DesiredFor); err != nil {
		t.Fatal(err)
	}
	if err := guest.Register(mgr.Registry(), cb, mgr.DesiredFor); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().OnChange(func() {
		a.stopAgentSessionsForInactivePlugins(mgr)
	})
	mgr.Registry().Reconcile(context.Background())

	// Drain initial SyncInstallGuides wakeup.
	select {
	case <-a.pollWake:
	default:
	}
	return a, mgr
}

func drainWake(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func macOSRecoveryVM(name, dir string, pid int, installerPath string) (driver.VMListItem, driver.VMInfo) {
	p := pid
	item := driver.VMListItem{
		Name:         name,
		DriverID:     driver.BuiltinReimsMacOSDriverID,
		Dir:          dir,
		PID:          &p,
		State:        "running",
		Capabilities: []string{driver.CapOpenCore},
	}
	det := vmInfoFromMacOSDetail(reims.VMDetail{
		Name:          name,
		Directory:     dir,
		State:         "running",
		HasInstaller:  installerPath != "",
		InstallerPath: installerPath,
	})
	return item, det
}

func TestAutoInstallManualExitRestoresInstallGuide(t *testing.T) {
	a, mgr := newInstallGuideTestApp(t)
	gm := a.getInstallGuideManager()
	if gm == nil {
		t.Fatal("expected install guide manager active by default")
	}
	defer gm.Close()

	vmDir := t.TempDir()
	const vmName = "tahoe-stop"
	const pid = 41001
	item, det := macOSRecoveryVM(vmName, vmDir, pid, "offline-installer-tahoe.img")
	vmKey := det.Ref().Key()
	checked := map[int]bool{}
	shown := map[string]driver.VMInfo{vmKey: det}

	// 1. Initial boot starts the manual install guide and marks PID checked.
	if !syncGuidesForTest(t.Context(), a, gm, []driver.VMListItem{item}, shown, checked, i18n.ZhCN) {
		t.Fatal("expected initial poll to start manual install guide")
	}
	if !gm.HasActive(vmName, pid) || !checked[pid] {
		t.Fatalf("expected active guide and checked PID, active=%v checked=%v", gm.HasActive(vmName, pid), checked[pid])
	}

	// 2. Starting auto-install suppresses the manual guide.
	a.beginAgentSession(mgr, guest.IDAutoInstall, det, "macOS 自动装机助手", "stage1_boot_recovery", "lock", true)
	a.setAgentSessionAutoInstallConfig(vmKey, guest.IDAutoInstall, "recovery_only", "", false)
	drainWake(a.pollWake)
	if gm.HasActive(vmName, pid) {
		t.Fatal("auto-install session must suppress active manual install guide")
	}
	// Polling while session is active must NOT start the guide or keep PID poisoned as checked.
	if syncGuidesForTest(t.Context(), a, gm, []driver.VMListItem{item}, shown, checked, i18n.ZhCN) {
		t.Fatal("poll must not start manual install guide while auto-install is active")
	}
	if gm.HasActive(vmName, pid) {
		t.Fatal("manual guide must stay suppressed while auto-install is active")
	}

	// 3. User manually exits auto-install -> wakes poll and restores manual guide on the SAME PID.
	if err := a.StopAgentSession(det.DriverID, vmName); err != nil {
		t.Fatalf("StopAgentSession: %v", err)
	}
	if !drainWake(a.pollWake) {
		t.Fatal("StopAgentSession must wake pollVMs to restore manual install guide")
	}
	// Even if checked[pid] had remained true (e.g. session began & stopped between two polls),
	// the recheck flag must clear checked[pid] and restore the manual guide.
	checked[pid] = true
	if !syncGuidesForTest(t.Context(), a, gm, []driver.VMListItem{item}, shown, checked, i18n.ZhCN) {
		t.Fatal("expected manual install guide to be restored after user stops auto-install")
	}
	if !gm.HasActive(vmName, pid) {
		t.Fatal("expected manual install guide active again after StopAgentSession")
	}

	// 4. Starting auto-install again and failing mid-run (non-completed EndSession) also restores manual guide.
	a.beginAgentSession(mgr, guest.IDAutoInstall, det, "macOS 自动装机助手", "stage2a_offline_terminal", "lock", true)
	a.setAgentSessionAutoInstallConfig(vmKey, guest.IDAutoInstall, "recovery_only", "", false)
	drainWake(a.pollWake)
	if gm.HasActive(vmName, pid) {
		t.Fatal("second auto-install run must suppress manual guide")
	}
	a.sessionMu.Lock()
	a.agentSessions[vmKey].status = "failed"
	a.sessionMu.Unlock()
	a.endAgentSession(mgr, guest.IDAutoInstall, vmKey, "session_ended")
	if !drainWake(a.pollWake) {
		t.Fatal("failed endAgentSession must wake pollVMs to restore manual install guide")
	}
	if !syncGuidesForTest(t.Context(), a, gm, []driver.VMListItem{item}, shown, checked, i18n.ZhCN) || !gm.HasActive(vmName, pid) {
		t.Fatal("expected manual install guide restored after failed auto-install session")
	}

	// 5. Disabling the auto-install plugin mid-run also restores the manual guide.
	a.beginAgentSession(mgr, guest.IDAutoInstall, det, "macOS 自动装机助手", "stage1_boot_recovery", "lock", true)
	a.setAgentSessionAutoInstallConfig(vmKey, guest.IDAutoInstall, "recovery_only", "", false)
	drainWake(a.pollWake)
	if gm.HasActive(vmName, pid) {
		t.Fatal("expected manual guide suppressed before plugin disable")
	}
	if err := mgr.Disable(t.Context(), guest.IDAutoInstall); err != nil {
		t.Fatalf("Disable auto-install plugin: %v", err)
	}
	if !drainWake(a.pollWake) {
		t.Fatal("disabling auto-install plugin must wake pollVMs to restore manual guide")
	}
	if !syncGuidesForTest(t.Context(), a, gm, []driver.VMListItem{item}, shown, checked, i18n.ZhCN) || !gm.HasActive(vmName, pid) {
		t.Fatal("expected manual install guide restored after disabling auto-install plugin")
	}
}

func TestAutoInstallCompletionRestoresManualGuideAcrossModes(t *testing.T) {
	t.Run("recovery_only completes to setup guide without completed overlay overlap", func(t *testing.T) {
		a, mgr := newInstallGuideTestApp(t)
		gm := a.getInstallGuideManager()
		defer gm.Close()

		vmDir := t.TempDir()
		const vmName = "tahoe-rec-only"
		oldPID, newPID := 51001, 51002
		recItem, recDet := macOSRecoveryVM(vmName, vmDir, oldPID, "offline-installer-tahoe.img")
		vmKey := recDet.Ref().Key()
		checked := map[int]bool{}

		// Start auto-install before first poll (as CreateWizard does).
		a.beginAgentSession(mgr, guest.IDAutoInstall, recDet, "macOS 自动装机助手", "stage0_preflight", "lock", true)
		a.setAgentSessionAutoInstallConfig(vmKey, guest.IDAutoInstall, "recovery_only", "", false)
		drainWake(a.pollWake)
		syncGuidesForTest(t.Context(), a, gm, []driver.VMListItem{recItem}, map[string]driver.VMInfo{vmKey: recDet}, checked, i18n.ZhCN)
		if gm.HasActive(vmName, oldPID) {
			t.Fatal("guide must stay suppressed during recovery_only auto-install")
		}

		// Stage 4: finish_install commits post-install handoff pinned to oldPID.
		commitHandoff := a.prepareInstallGuideFinishHandoff(recDet)
		if !commitHandoff(true, oldPID) {
			t.Fatal("expected prepareInstallGuideFinishHandoff commit to succeed")
		}
		a.markAgentSessionFinishInstallDone(vmKey)

		// VM restarts with newPID and installer ejected (HasInstaller=false).
		postItem, postDet := macOSRecoveryVM(vmName, vmDir, newPID, "")
		syncGuidesForTest(t.Context(), a, gm, []driver.VMListItem{postItem}, map[string]driver.VMInfo{vmKey: postDet}, checked, i18n.ZhCN)
		if gm.HasActive(vmName, newPID) {
			t.Fatal("guide must stay suppressed until recovery_only completes")
		}

		// Stage 5: recovery_only completes and ends session.
		a.sessionMu.Lock()
		a.agentSessions[vmKey].stage = "stage6_desktop_ready"
		a.agentSessions[vmKey].status = "completed"
		a.agentSessions[vmKey].message = "已完成恢复模式安装并进入 macOS，画面输入已解锁"
		a.sessionMu.Unlock()
		a.endAgentSession(mgr, guest.IDAutoInstall, vmKey, "session_ended")

		if a.isCompletedOverlay(vmKey) {
			t.Fatal("must not retain overlapping completed session overlay when manual install guide takes over")
		}
		if !drainWake(a.pollWake) {
			t.Fatal("completed auto-install session must wake pollVMs to show manual guide")
		}
		if !syncGuidesForTest(t.Context(), a, gm, []driver.VMListItem{postItem}, map[string]driver.VMInfo{vmKey: postDet}, checked, i18n.ZhCN) {
			t.Fatal("expected manual install guide to start after recovery_only completion")
		}
		if !gm.HasActive(vmName, newPID) {
			t.Fatal("expected manual install guide active on post-restart PID")
		}
		// Verify checkpoint hands off to Setup Assistant (step="setup", not desktop).
		raw, err := os.ReadFile(filepath.Join(vmDir, ".reims-go-install-guide.json"))
		if err != nil {
			t.Fatalf("read guide checkpoint: %v", err)
		}
		var cp struct {
			Step        string `json:"step"`
			RestartFrom uint32 `json:"restart_from"`
		}
		if err := json.Unmarshal(raw, &cp); err != nil {
			t.Fatalf("parse guide checkpoint: %v", err)
		}
		if cp.Step != string(installguide.StepSetup) || cp.RestartFrom != uint32(oldPID) {
			t.Fatalf("recovery_only checkpoint = %+v, want step=%s restart_from=%d", cp, installguide.StepSetup, oldPID)
		}
	})

	t.Run("full mode completes to desktop guide without completed overlay overlap", func(t *testing.T) {
		a, mgr := newInstallGuideTestApp(t)
		gm := a.getInstallGuideManager()
		defer gm.Close()

		vmDir := t.TempDir()
		const vmName = "tahoe-full"
		oldPID, newPID := 52001, 52002
		_, recDet := macOSRecoveryVM(vmName, vmDir, oldPID, "offline-installer-tahoe.img")
		vmKey := recDet.Ref().Key()
		checked := map[int]bool{}

		a.beginAgentSession(mgr, guest.IDAutoInstall, recDet, "macOS 自动装机助手", "stage0_preflight", "lock", true)
		a.setAgentSessionAutoInstallConfig(vmKey, guest.IDAutoInstall, "full", "", false)
		commitHandoff := a.prepareInstallGuideFinishHandoff(recDet)
		if !commitHandoff(true, oldPID) {
			t.Fatal("expected finish_install handoff commit")
		}
		a.markAgentSessionFinishInstallDone(vmKey)

		postItem, postDet := macOSRecoveryVM(vmName, vmDir, newPID, "")
		a.sessionMu.Lock()
		a.agentSessions[vmKey].stage = "stage6_desktop_ready"
		a.agentSessions[vmKey].status = "completed"
		a.agentSessions[vmKey].sawSetupAssistant = true
		a.sessionMu.Unlock()
		drainWake(a.pollWake)
		a.endAgentSession(mgr, guest.IDAutoInstall, vmKey, "session_ended")

		if a.isCompletedOverlay(vmKey) {
			t.Fatal("must not retain overlapping completed session overlay when manual install guide takes over")
		}
		if !drainWake(a.pollWake) {
			t.Fatal("full mode completion must wake pollVMs")
		}
		if !syncGuidesForTest(t.Context(), a, gm, []driver.VMListItem{postItem}, map[string]driver.VMInfo{vmKey: postDet}, checked, i18n.ZhCN) || !gm.HasActive(vmName, newPID) {
			t.Fatal("expected manual install guide active on desktop after full mode completion")
		}
		// Verify checkpoint advanced to desktop (step="desktop", restart_from=0).
		raw, err := os.ReadFile(filepath.Join(vmDir, ".reims-go-install-guide.json"))
		if err != nil {
			t.Fatalf("read guide checkpoint: %v", err)
		}
		var cp struct {
			Step        string `json:"step"`
			RestartFrom uint32 `json:"restart_from"`
		}
		if err := json.Unmarshal(raw, &cp); err != nil {
			t.Fatalf("parse guide checkpoint: %v", err)
		}
		if cp.Step != string(installguide.StepDesktop) || cp.RestartFrom != 0 {
			t.Fatalf("full mode checkpoint = %+v, want step=%s restart_from=0", cp, installguide.StepDesktop)
		}
	})

	t.Run("stopping after finish_install before restart restores manual guide at restartPending", func(t *testing.T) {
		a, mgr := newInstallGuideTestApp(t)
		gm := a.getInstallGuideManager()
		defer gm.Close()

		vmDir := t.TempDir()
		const vmName = "tahoe-pre-restart-stop"
		const oldPID = 53001
		_, recDet := macOSRecoveryVM(vmName, vmDir, oldPID, "offline-installer-tahoe.img")
		vmKey := recDet.Ref().Key()
		checked := map[int]bool{oldPID: true}

		a.beginAgentSession(mgr, guest.IDAutoInstall, recDet, "macOS 自动装机助手", "stage4_finish_install", "lock", true)
		a.setAgentSessionAutoInstallConfig(vmKey, guest.IDAutoInstall, "recovery_only", "", false)
		commitHandoff := a.prepareInstallGuideFinishHandoff(recDet)
		if !commitHandoff(true, oldPID) {
			t.Fatal("expected finish_install handoff commit")
		}
		a.markAgentSessionFinishInstallDone(vmKey)
		drainWake(a.pollWake)

		// User exits before VM restarts (installer already ejected on disk, same PID still running).
		if err := a.StopAgentSession(recDet.DriverID, vmName); err != nil {
			t.Fatalf("StopAgentSession: %v", err)
		}
		if !drainWake(a.pollWake) {
			t.Fatal("expected StopAgentSession to wake pollVMs")
		}
		postItem, postDet := macOSRecoveryVM(vmName, vmDir, oldPID, "")
		if !syncGuidesForTest(t.Context(), a, gm, []driver.VMListItem{postItem}, map[string]driver.VMInfo{vmKey: postDet}, checked, i18n.ZhCN) || !gm.HasActive(vmName, oldPID) {
			t.Fatal("expected manual guide to reappear after pre-restart stop")
		}
	})

	t.Run("non-autoinstall session on already-installed VM does not pop spurious guide", func(t *testing.T) {
		a, mgr := newInstallGuideTestApp(t)
		gm := a.getInstallGuideManager()
		defer gm.Close()

		vmDir := t.TempDir()
		const vmName = "tahoe-normal"
		const pid = 54001
		item, det := macOSRecoveryVM(vmName, vmDir, pid, "")
		vmKey := det.Ref().Key()
		checked := map[int]bool{}

		a.beginAgentSession(mgr, "reims.agent", det, "MCP Agent", "working", "auto", false)
		a.sessionMu.Lock()
		a.agentSessions[vmKey].status = "completed"
		a.sessionMu.Unlock()
		a.endAgentSession(mgr, "reims.agent", vmKey, "session_ended")

		if !a.isCompletedOverlay(vmKey) {
			t.Fatal("expected completed overlay retained when no manual guide applies")
		}
		if syncGuidesForTest(t.Context(), a, gm, []driver.VMListItem{item}, map[string]driver.VMInfo{vmKey: det}, checked, i18n.ZhCN) || gm.HasActive(vmName, pid) {
			t.Fatal("must not start manual install guide for normal installed VM with non-autoinstall session")
		}
	})

	t.Run("disabled install_guide retains completed overlay as fallback", func(t *testing.T) {
		a, mgr := newInstallGuideTestApp(t)
		if err := mgr.Registry().SetDesired(t.Context(), guest.ID, false); err != nil {
			t.Fatal(err)
		}
		if a.installGuideEnabled() {
			t.Fatal("expected install guide disabled")
		}
		vmDir := t.TempDir()
		const vmName = "tahoe-no-guide"
		_, det := macOSRecoveryVM(vmName, vmDir, 55001, "")
		vmKey := det.Ref().Key()
		a.beginAgentSession(mgr, guest.IDAutoInstall, det, "macOS 自动装机助手", "stage6_desktop_ready", "lock", true)
		a.setAgentSessionAutoInstallConfig(vmKey, guest.IDAutoInstall, "recovery_only", "", false)
		a.sessionMu.Lock()
		a.agentSessions[vmKey].status = "completed"
		a.sessionMu.Unlock()
		a.endAgentSession(mgr, guest.IDAutoInstall, vmKey, "session_ended")
		if !a.isCompletedOverlay(vmKey) {
			t.Fatal("expected completed overlay retained when VM-window manual install guide is disabled")
		}
	})

	t.Run("pending handoff restores manual guide when vmDir becomes known on poll", func(t *testing.T) {
		a, mgr := newInstallGuideTestApp(t)
		gm := a.getInstallGuideManager()
		defer gm.Close()

		vmDir := t.TempDir()
		const vmName = "tahoe-lazy-dir"
		const pid = 56001
		// Start session with empty Directory so handoff queues in pendingGuideHandoffs.
		noDirDet := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: vmName, State: "running"}
		vmKey := noDirDet.Ref().Key()
		a.beginAgentSession(mgr, guest.IDAutoInstall, noDirDet, "macOS 自动装机助手", "stage5_wait_reboot", "lock", true)
		a.setAgentSessionAutoInstallConfig(vmKey, guest.IDAutoInstall, "recovery_only", "", false)
		a.sessionMu.Lock()
		a.agentSessions[vmKey].status = "completed"
		a.sessionMu.Unlock()
		a.endAgentSession(mgr, guest.IDAutoInstall, vmKey, "session_ended")
		if a.isCompletedOverlay(vmKey) {
			t.Fatal("must hand off to manual guide even when vmDir is resolved on poll")
		}

		postItem, postDet := macOSRecoveryVM(vmName, vmDir, pid, "")
		checked := map[int]bool{}
		if !syncGuidesForTest(t.Context(), a, gm, []driver.VMListItem{postItem}, map[string]driver.VMInfo{vmKey: postDet}, checked, i18n.ZhCN) || !gm.HasActive(vmName, pid) {
			t.Fatal("expected pending handoff applied on poll to start manual guide")
		}
		if !installguide.HasPostInstallCheckpoint(vmDir, vmName) {
			t.Fatal("expected pending handoff persisted to vmDir on poll")
		}
	})
}

type permissionDenialGuideEnv struct {
	a     *App
	mgr   *plugin.Manager
	gm    *installguide.Manager
	item  driver.VMListItem
	det   driver.VMInfo
	vmDir string
}

func (e *permissionDenialGuideEnv) syncAndActive(ctx context.Context, shown map[string]driver.VMInfo, checked map[int]bool, vmName string, pid int) bool {
	return syncGuidesForTest(ctx, e.a, e.gm, []driver.VMListItem{e.item}, shown, checked, i18n.ZhCN) && e.gm.HasActive(vmName, pid)
}

func (e *permissionDenialGuideEnv) cancelGuide(vmName string) {
	e.gm.Cancel(vmName)
}

func newPermissionDenialGuideTestEnv(t *testing.T, vmName string, pid int, installerPath string) *permissionDenialGuideEnv {
	t.Helper()
	dataRoot := t.TempDir()
	vmDir := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = dataRoot
	cfg.Locale = i18n.ZhCN
	a := &App{
		cfg:       cfg,
		themeMode: "dark",
		pollWake:  make(chan struct{}, 1),
	}
	var mgr *plugin.Manager
	var err error
	mgr, err = plugin.NewManager(plugin.ManagerOptions{
		DataRoot:    dataRoot,
		HostVersion: "0.3.0",
		HostHandlers: func(pluginID string) map[string]plugin.RPCRequestHandler {
			return a.hostAPISvc().Handlers(mgr, pluginID)
		},
		OnSettingsChanged: func(pluginID, vmName string) {
			a.onPluginSettingsChanged(pluginID, vmName)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mgr.Close() })
	a.pluginMgr = mgr

	cb := builtin.HostCallbacks{
		GetConfig:         func() config.Config { return *cfg },
		SyncInstallGuides: a.wakePoll,
		GetSetting: func(pluginID, vmName, key string) (any, bool) {
			v, ok := mgr.GetSettings(pluginID, vmName, false)[key]
			return v, ok
		},
		PluginDataDir: mgr.Layout().DataDir,
		PluginLogPath: mgr.Layout().LogPath,
		CallHostAPI:   mgr.CallHostAPI,
	}
	if err := builtin.RegisterAll(mgr.Registry(), cb, mgr.DesiredFor); err != nil {
		t.Fatal(err)
	}
	if err := guest.Register(mgr.Registry(), cb, mgr.DesiredFor); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().OnChange(func() {
		a.stopAgentSessionsForInactivePlugins(mgr)
	})
	mgr.Registry().Reconcile(context.Background())

	item, det := macOSRecoveryVM(vmName, vmDir, pid, installerPath)
	p := pid
	det.PID = &p
	det.Phase = driver.PhaseInstaller
	det.Capabilities = []string{driver.CapOpenCore, driver.CapQMP}
	det.GuestOS = &driver.GuestOSInfo{Family: "macos"}

	drvReg := plugin.NewRegistry(nil)
	stubDrv := &stubMacOSRecoveryDriver{vm: det}
	if err := drvReg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      "test.macos.driver",
			Version: "1.0.0",
			Name:    plugin.LocalizedText{EnUS: "macOS Stub"},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterGuestDriver(sc, driver.BuiltinReimsMacOSDriverID, stubDrv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	drvReg.Reconcile(context.Background())
	router := driver.NewRouter(drvReg, func() string { return dataRoot })
	stateTable := driver.NewStateTable()
	router.SetStateTable(stateTable)
	a.driverRouter = router
	a.vmStateTable = stateTable
	a.lifecycleSvc = vmlifecycle.New(drvReg, router, nil)
	a.lastVMs = []driver.VMListItem{item}

	gm := a.getInstallGuideManager()
	if gm == nil {
		t.Fatal("expected install guide manager active")
	}
	t.Cleanup(func() { gm.Close() })
	drainWake(a.pollWake)
	return &permissionDenialGuideEnv{a: a, mgr: mgr, gm: gm, item: item, det: det, vmDir: vmDir}
}
