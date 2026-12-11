package app

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/plugin"
)

type stubMultiVMMacOSDriver struct {
	vms []driver.VMInfo
}

func (d *stubMultiVMMacOSDriver) ID() string { return driver.BuiltinReimsMacOSDriverID }
func (d *stubMultiVMMacOSDriver) DisplayName() plugin.LocalizedText {
	return plugin.LocalizedText{EnUS: "macOS Stub"}
}
func (d *stubMultiVMMacOSDriver) RuntimeKind() string     { return "reims-vgpu" }
func (d *stubMultiVMMacOSDriver) RuntimeAPIRange() string { return ">=1.0.0" }
func (d *stubMultiVMMacOSDriver) Capabilities() []string {
	return []string{driver.CapOpenCore, driver.CapQMP}
}
func (d *stubMultiVMMacOSDriver) CreateSchema() *plugin.SettingsSchema   { return nil }
func (d *stubMultiVMMacOSDriver) SettingsSchema() *plugin.SettingsSchema { return nil }
func (d *stubMultiVMMacOSDriver) List(context.Context) ([]driver.VMInfo, error) {
	return append([]driver.VMInfo(nil), d.vms...), nil
}
func (d *stubMultiVMMacOSDriver) Show(_ context.Context, name string) (driver.VMInfo, error) {
	for _, vm := range d.vms {
		if vm.Name == name {
			return vm, nil
		}
	}
	return driver.VMInfo{}, os.ErrNotExist
}
func (d *stubMultiVMMacOSDriver) ValidateCreate(context.Context, driver.CreateRequest) []driver.ValidationIssue {
	return nil
}
func (d *stubMultiVMMacOSDriver) Create(context.Context, driver.CreateRequest, io.Writer, io.Writer) error {
	return nil
}
func (d *stubMultiVMMacOSDriver) ValidateSet(context.Context, driver.SetRequest) []driver.ValidationIssue {
	return nil
}
func (d *stubMultiVMMacOSDriver) Set(context.Context, driver.SetRequest, io.Writer, io.Writer) error {
	return nil
}
func (d *stubMultiVMMacOSDriver) Start(context.Context, driver.StartRequest) (driver.StartResult, error) {
	return driver.StartResult{}, nil
}
func (d *stubMultiVMMacOSDriver) Stop(context.Context, string, bool, io.Writer, io.Writer) error {
	return nil
}
func (d *stubMultiVMMacOSDriver) Delete(context.Context, string, bool, io.Writer, io.Writer) error {
	return nil
}

func TestSingleVMNotAuthorizedDoesNotAbortOtherVMSession(t *testing.T) {
	dataRoot := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = dataRoot
	a := &App{cfg: cfg, pollWake: make(chan struct{}, 4)}

	mgr, err := plugin.NewManager(plugin.ManagerOptions{
		DataRoot:    dataRoot,
		HostVersion: "0.3.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	a.pluginMgr = mgr

	const pid = "test.multi.vm.agent"
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:      1,
			ID:          pid,
			Version:     "1.0.0",
			Name:        plugin.LocalizedText{EnUS: "Multi VM Agent"},
			Permissions: []string{"vm:read", "vm:screen", "qmp:write", "vm:control"},
		},
		Source:  plugin.SourceBuiltin,
		Trust:   plugin.TrustOfficial,
		Desired: true,
		Activate: func(_ context.Context, _ *plugin.Scope) error {
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())

	vmA := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "vm-a", State: "running", Phase: driver.PhaseNormal}
	vmB := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "vm-b", State: "running", Phase: driver.PhaseNormal}
	drvReg := plugin.NewRegistry(nil)
	stubDrv := &stubMultiVMMacOSDriver{vms: []driver.VMInfo{vmA, vmB}}
	if err := drvReg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      "test.macos.driver.multi",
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

	a.mu.Lock()
	a.vm.lastVMs = []driver.VMListItem{
		{DriverID: vmA.DriverID, Name: vmA.Name, State: "running"},
		{DriverID: vmB.DriverID, Name: vmB.Name, State: "running"},
	}
	a.vm.lastVMsAt = time.Now()
	a.mu.Unlock()

	// Authorize VM A only; leave VM B unauthorized.
	a.grantEphemeralVMAccess(pid, vmA.Ref().Key())
	a.beginAgentSession(mgr, pid, vmA, "Agent", "stage1", "auto", true)

	// Calling host/session.begin on unauthorized VM B must fail with not_authorized
	// WITHOUT tearing down the plugin's active session on VM A.
	rawB, _ := json.Marshal(map[string]any{"vm": vmB.Ref().Key(), "label": "B"})
	if _, err := a.handleSessionBegin(context.Background(), rawB, mgr, pid); err == nil || !strings.Contains(err.Error(), "not_authorized") {
		t.Fatalf("expected not_authorized for VM B, got %v", err)
	}
	if !a.hasActiveAgentSessionOwnedBy(vmA.Ref().Key(), pid) {
		t.Fatal("single-VM not_authorized on VM B must NOT abort active session on VM A")
	}

	// Same isolation for resolveComputerUseVM on unauthorized VM B.
	if _, _, err := a.resolveComputerUseVM(context.Background(), mgr, pid, vmB.Ref().Key(), false); err == nil || !strings.Contains(err.Error(), "not_authorized") {
		t.Fatalf("expected not_authorized from resolveComputerUseVM for VM B, got %v", err)
	}
	if !a.hasActiveAgentSessionOwnedBy(vmA.Ref().Key(), pid) {
		t.Fatal("resolveComputerUseVM not_authorized on VM B must NOT abort active session on VM A")
	}
}

func TestCallHostAPIEnforcesCatalogPermissionsAndAuditForBuiltinPlugins(t *testing.T) {
	dataRoot := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = dataRoot
	a := &App{cfg: cfg, pollWake: make(chan struct{}, 4)}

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
	defer mgr.Close()
	a.pluginMgr = mgr

	const pid = "builtin.readonly.test"
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:      1,
			ID:          pid,
			Version:     "1.0.0",
			Name:        plugin.LocalizedText{EnUS: "Readonly Builtin"},
			Permissions: []string{"vm:read"},
		},
		Source:   plugin.SourceBuiltin,
		Trust:    plugin.TrustOfficial,
		Desired:  true,
		Activate: func(_ context.Context, _ *plugin.Scope) error { return nil },
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())

	// Calling host/vm.restart without vm:control must be denied via catalog authorization.
	err = mgr.CallHostAPI(context.Background(), pid, "host/vm.restart", map[string]any{"vm": "demo"}, nil)
	if err == nil || !strings.Contains(err.Error(), `lacks permission "vm:control"`) {
		t.Fatalf("expected lacks permission vm:control, got %v", err)
	}
	logRaw, readErr := os.ReadFile(mgr.Layout().LogPath(pid))
	if readErr != nil || !strings.Contains(string(logRaw), "undeclared permission") {
		t.Fatalf("expected DENY audit entry in plugin log, err=%v log=%q", readErr, string(logRaw))
	}
}

func TestHasUnboundAgentSessionIgnoresStoppedAndSuspendedVMs(t *testing.T) {
	vmStopped := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "vm-stopped", State: "stopped"}
	vmSuspended := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "vm-suspended", State: "suspended"}
	vmRunning := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "vm-running", State: "running"}

	a := &App{
		vm: vmInventoryController{
			transitions: map[string]string{},
			lastVMs: []driver.VMListItem{
				{DriverID: vmStopped.DriverID, Name: vmStopped.Name, State: "stopped"},
				{DriverID: vmSuspended.DriverID, Name: vmSuspended.Name, State: "suspended"},
				{DriverID: vmRunning.DriverID, Name: vmRunning.Name, State: "running"},
			},
		},
		sessions: agentSessionController{active: map[string]*agentSession{
			vmStopped.Ref().Key():   {vmKey: vmStopped.Ref().Key(), driverID: vmStopped.DriverID, vmName: vmStopped.Name, startedAt: time.Now()},
			vmSuspended.Ref().Key(): {vmKey: vmSuspended.Ref().Key(), driverID: vmSuspended.DriverID, vmName: vmSuspended.Name, startedAt: time.Now()},
		}},
	}

	if a.hasUnboundAgentSession() {
		t.Fatal("stopped/suspended VMs with lastOverlayPID==0 must NOT force 500ms fast polling")
	}

	// Transitioning to starting must re-enable fast discovery.
	a.vm.transitions[vmStopped.Ref().Key()] = "starting"
	if !a.hasUnboundAgentSession() {
		t.Fatal("starting VM with unbound overlay PID should enable fast discovery")
	}
	delete(a.vm.transitions, vmStopped.Ref().Key())

	// Running VM with unbound overlay PID must enable fast discovery until PID binds.
	a.sessions.active[vmRunning.Ref().Key()] = &agentSession{
		vmKey: vmRunning.Ref().Key(), driverID: vmRunning.DriverID, vmName: vmRunning.Name, startedAt: time.Now(),
	}
	if !a.hasUnboundAgentSession() {
		t.Fatal("running VM with lastOverlayPID==0 should enable fast discovery")
	}
	a.sessions.active[vmRunning.Ref().Key()].lastOverlayPID = 4321
	if a.hasUnboundAgentSession() {
		t.Fatal("once running VM PID is bound and other sessions are stopped/suspended, fast polling must stop")
	}
}

func TestTelemetryPreservedOnResumeAndColdRebootButResetOnFreshBoot(t *testing.T) {
	vmDir := t.TempDir()
	vmKey := vmKeyForDriver(driver.BuiltinReimsMacOSDriverID, "tel-vm")
	a := &App{}

	a.recordTelemetryMilestone(vmKey, "serial:xnu")
	a.recordTelemetryMilestone(vmKey, "serial:xnu")
	a.recordTelemetryQemuError(vmKey, "fatal: sample")

	// 1. Resume from suspended state must preserve milestones & errors.
	a.preserveTelemetryForResume(vmKey, vmDir)
	a.obs.telemetryMu.Lock()
	xnuAfterResume := a.obs.vmTelemetry[vmKey].milestones["serial:xnu"].Count
	errsAfterResume := len(a.obs.vmTelemetry[vmKey].qemuErrors)
	a.obs.telemetryMu.Unlock()
	if xnuAfterResume != 2 || errsAfterResume != 1 {
		t.Fatalf("preserveTelemetryForResume lost telemetry: xnu=%d errs=%d", xnuAfterResume, errsAfterResume)
	}

	// 2. Win10 cold-reboot restart must preserve milestones & errors across StartVM.
	a.recordTelemetryColdReboot(vmKey)
	a.resetTelemetryForBoot(vmKey, vmDir)
	a.obs.telemetryMu.Lock()
	xnuAfterCold := a.obs.vmTelemetry[vmKey].milestones["serial:xnu"].Count
	errsAfterCold := len(a.obs.vmTelemetry[vmKey].qemuErrors)
	a.obs.telemetryMu.Unlock()
	if xnuAfterCold != 2 || errsAfterCold != 1 {
		t.Fatalf("cold-reboot resetTelemetryForBoot lost telemetry: xnu=%d errs=%d", xnuAfterCold, errsAfterCold)
	}

	// 3. Subsequent normal fresh cold boot must reset transient milestones & errors
	//    while preserving the persisted .reims-go-provision-ready marker.
	installer.WriteProvisionReadyMarker(vmDir)
	a.resetTelemetryForBoot(vmKey, vmDir)
	a.obs.telemetryMu.Lock()
	_, hasXNU := a.obs.vmTelemetry[vmKey].milestones["serial:xnu"]
	_, hasReady := a.obs.vmTelemetry[vmKey].milestones["serial:provision_ready"]
	errsAfterFresh := len(a.obs.vmTelemetry[vmKey].qemuErrors)
	a.obs.telemetryMu.Unlock()
	if hasXNU || errsAfterFresh != 0 || !hasReady {
		t.Fatalf("fresh cold boot reset unexpected state: hasXNU=%v errs=%d hasReady=%v", hasXNU, errsAfterFresh, hasReady)
	}
}

func TestPrepareVMProvisionLogsWarningWhenGuestToolsBridgeDisabled(t *testing.T) {
	dataRoot := t.TempDir()
	vmDir := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = dataRoot
	a := &App{cfg: cfg}

	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: dataRoot, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	a.pluginMgr = mgr

	wantGT := true
	err = a.prepareVMProvisionForDir("prov-warn", vmDir, ProvisionRequest{
		FullName:          "Reims User",
		AccountName:       "reims",
		Password:          "Pass1234!",
		SLAAccepted:       true,
		InstallGuestTools: &wantGT,
	})
	if err != nil {
		t.Fatalf("prepareVMProvisionForDir failed: %v", err)
	}
	a.mu.Lock()
	joined := strings.Join(a.obs.recentLogs, "\n")
	a.mu.Unlock()
	if !strings.Contains(joined, "Warning: skipped Guest Tools in REIMSPROV") {
		t.Fatalf("expected warning log when Guest Tools bridge unavailable, got logs=%q", joined)
	}
}

func TestTrackVMPhaseTransitionsRevokesGrantsWhenVMVanishes(t *testing.T) {
	a := &App{}
	vmKey := vmKeyForDriver(driver.BuiltinReimsMacOSDriverID, "vanish-vm")
	a.trackVMPhaseTransitions([]driver.VMListItem{{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "vanish-vm",
		State:    "running",
		Phase:    driver.PhaseInstaller,
	}})
	a.grantProtectedPhase("ext.agent", vmKey, driver.PhaseInstaller, 0, true)
	if _, ok := a.lookupProtectedPhaseGrant("ext.agent", vmKey); !ok {
		t.Fatal("expected active untilPhaseExit grant")
	}

	// VM disappears from polled list -> protected-phase grant MUST be revoked immediately.
	a.trackVMPhaseTransitions(nil)
	if _, ok := a.lookupProtectedPhaseGrant("ext.agent", vmKey); ok {
		t.Fatal("untilPhaseExit grant must be revoked when VM disappears from polled list")
	}
}

func TestStartAutoInstallRejectsNonSecretPasswordSetting(t *testing.T) {
	dataRoot := t.TempDir()
	cfg := config.Default()
	cfg.DataRoot = dataRoot
	a := &App{cfg: cfg, pollWake: make(chan struct{}, 4)}

	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: dataRoot, HostVersion: "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	a.pluginMgr = mgr

	const pid = "thirdparty.unsafe.autoinstall"
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:      1,
			ID:          pid,
			Version:     "1.0.0",
			Name:        plugin.LocalizedText{EnUS: "Unsafe Installer"},
			Permissions: []string{"vm:read", "vm:screen", "qmp:write", "vm:control"},
			Contributes: plugin.Contributes{
				AutoInstallers: []plugin.AutoInstallerContribution{{
					ID:            "unsafe",
					Title:         plugin.LocalizedText{EnUS: "Unsafe"},
					GuestFamilies: []string{"macos"},
					SecretSetting: "plain_password",
				}},
			},
			Settings: &plugin.SettingsSchema{
				Scope: "vm",
				Properties: map[string]plugin.SettingProperty{
					"plain_password": {Type: "string", Secret: false, Scope: "vm"},
				},
			},
		},
		Source:   plugin.SourceBuiltin,
		Trust:    plugin.TrustOfficial,
		Desired:  true,
		Activate: func(_ context.Context, _ *plugin.Scope) error { return nil },
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())

	vmKey := vmKeyForDriver(driver.BuiltinReimsMacOSDriverID, "secret-check-vm")
	a.mu.Lock()
	a.vm.lastVMs = []driver.VMListItem{{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "secret-check-vm",
		State:    "stopped",
	}}
	a.vm.lastVMsAt = time.Now()
	a.mu.Unlock()

	if err := validatePluginSecretSetting(mgr, pid, "plain_password"); err == nil || !strings.Contains(err.Error(), "not declared as secret") {
		t.Fatalf("expected non-secret setting rejection, got %v", err)
	}
	if err := validatePluginSecretSetting(mgr, pid, ""); err == nil {
		t.Fatal("expected empty secret_setting rejection")
	}
	// Ensure no plaintext password was persisted under the VM key.
	if val, ok := mgr.GetSettings(pid, vmKey, false)["plain_password"]; ok && val != "" {
		t.Fatalf("plaintext password must not be stored in non-secret setting, got %v", val)
	}
}
