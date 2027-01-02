package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/macos/macosdriver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/tray"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func TestMacOSLaunchUsesLatestRuntimeSelection(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir(), ActiveRuntime: "current", QEMUASLR: true}
	for _, version := range []string{"current", "backup"} {
		dir := folderTestDir(t, cfg.RuntimesDir(), version)
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{cfg: &cfg}
	d := macosdriver.NewReimsMacOSDriver(a.runtimeConfig, macosdriver.Options{OwnerID: "test.macos", LegacyRuntime: true})
	ref := driver.NewVMRef(d.ID(), "test")
	for _, version := range []string{"current", "backup", "current"} {
		saved := cfg
		saved.ActiveRuntime = version
		if err := config.Save("", &saved); err != nil {
			t.Fatal(err)
		}
		want := rt.Installed{Dir: filepath.Join(cfg.RuntimesDir(), version)}
		prep, err := a.prep(ref.Name)
		if err != nil {
			t.Fatal(err)
		}
		c, err := a.client()
		if err != nil {
			t.Fatal(err)
		}
		if c.Binary != want.ControlPath() || prep.Client.Binary != c.Binary || a.activeQemuPath() != want.QemuPath() {
			t.Fatalf("%s: native clients or bridge selected the wrong runtime", version)
		}
		// Only manifests are installed. The attempted control executable
		// identifies which runtime the same driver used for each new request.
		_, startErr := d.Start(t.Context(), driver.StartRequest{Ref: ref})
		_, resumeErr := d.Resume(t.Context(), driver.ResumeRequest{Ref: ref})
		for _, err := range []error{startErr, resumeErr} {
			if err == nil || !strings.Contains(err.Error(), want.ControlPath()) {
				t.Fatalf("expected a launch attempt with %q, got %v", want.ControlPath(), err)
			}
		}
	}
}

type appSecondDriver struct {
	id                           string
	vms                          []driver.VMInfo
	listErr                      error
	onStop                       func() error
	starts, stops, deletes, sets int
	actions                      []string
	actionResults                map[string]any
}

func (d *appSecondDriver) ID() string                                    { return d.id }
func (d *appSecondDriver) DisplayName() plugin.LocalizedText             { return plugin.LocalizedText{EnUS: d.id} }
func (d *appSecondDriver) RuntimeKind() string                           { return "test-runtime" }
func (d *appSecondDriver) RuntimeAPIRange() string                       { return "^1.0.0" }
func (d *appSecondDriver) Capabilities() []string                        { return nil }
func (d *appSecondDriver) CreateSchema() *plugin.SettingsSchema          { return nil }
func (d *appSecondDriver) SettingsSchema() *plugin.SettingsSchema        { return nil }
func (d *appSecondDriver) List(context.Context) ([]driver.VMInfo, error) { return d.vms, d.listErr }
func (d *appSecondDriver) Show(_ context.Context, name string) (driver.VMInfo, error) {
	for _, vm := range d.vms {
		if vm.Name == name {
			return vm, nil
		}
	}
	return driver.VMInfo{}, os.ErrNotExist
}
func (d *appSecondDriver) ValidateCreate(context.Context, driver.CreateRequest) []driver.ValidationIssue {
	return nil
}
func (d *appSecondDriver) Create(context.Context, driver.CreateRequest, io.Writer, io.Writer) error {
	return nil
}
func (d *appSecondDriver) ValidateSet(context.Context, driver.SetRequest) []driver.ValidationIssue {
	return nil
}
func (d *appSecondDriver) Set(context.Context, driver.SetRequest, io.Writer, io.Writer) error {
	d.sets++
	return nil
}
func (d *appSecondDriver) Start(context.Context, driver.StartRequest) (driver.StartResult, error) {
	d.starts++
	return driver.StartResult{}, nil
}
func (d *appSecondDriver) Stop(context.Context, string, bool, io.Writer, io.Writer) error {
	d.stops++
	if d.onStop != nil {
		return d.onStop()
	}
	return nil
}
func (d *appSecondDriver) Delete(context.Context, string, bool, io.Writer, io.Writer) error {
	d.deletes++
	return nil
}
func (d *appSecondDriver) InvokeAction(_ context.Context, _ string, action string, _ map[string]any) (any, error) {
	d.actions = append(d.actions, action)
	return d.actionResults[action], nil
}

type nativeViewerDriver struct {
	*appSecondDriver
	shown string
}

func (d *nativeViewerDriver) ShowWindow(_ context.Context, name string) error {
	d.shown = name
	return nil
}

func TestHostedViewerIsOpenedThroughTheOwningDriver(t *testing.T) {
	const id = "test.driver.viewer"
	drv := &nativeViewerDriver{appSecondDriver: &appSecondDriver{id: id, vms: []driver.VMInfo{{
		Name: "desktop", State: "running", Capabilities: []string{driver.CapHosted, driver.CapWindow},
	}}}}
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{Manifest: plugin.Manifest{ID: id, Version: "1.0.0"},
		Source: plugin.SourceBuiltin, Desired: true, Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, id, drv)
			return nil
		}}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(t.Context())
	router := driver.NewRouter(reg, nil)
	a := &App{driverRouter: router, lifecycleSvc: vmlifecycle.New(reg, router, nil)}
	if err := a.FocusVMWindow(id, "desktop"); err != nil || drv.shown != "desktop" {
		t.Fatalf("focus hosted viewer: shown=%q, err=%v", drv.shown, err)
	}
	drv.shown, drv.vms[0].State = "", "stopped"
	if err := a.FocusVMWindow(id, "desktop"); err == nil || drv.shown != "" {
		t.Fatalf("focus stopped VM: shown=%q, err=%v", drv.shown, err)
	}
}

func TestAppSecondDriverUserEntry(t *testing.T) {
	const driverID = "test.driver.linux"
	drv := &appSecondDriver{id: driverID, vms: []driver.VMInfo{{Name: "ubuntu", DriverID: driverID, Directory: t.TempDir(), State: "stopped"}}}
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{Manifest: plugin.Manifest{ID: "test.linux", Version: "1.0.0"},
		Source: plugin.SourceBuiltin, Desired: true, Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, driverID, drv)
			return nil
		}}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	router := driver.NewRouter(reg, nil)
	a := &App{
		cfg:          &config.Config{DataRoot: t.TempDir()},
		lifecycleSvc: vmlifecycle.New(reg, router, nil),
		vm: vmInventoryController{
			transitions:    map[string]string{},
			pendingChanges: map[string][]PendingChange{},
		},
	}
	info, err := a.GetVMInfo(driverID, "ubuntu")
	if err != nil || info.DriverID != driverID {
		t.Fatalf("GetVMInfo = %+v, %v", info, err)
	}
	vms, err := a.listVMsInternal(context.Background())
	if err != nil || len(vms) != 1 || vms[0].DriverID != driverID {
		t.Fatalf("list = %+v, %v", vms, err)
	}
	if err := a.StartVM(driverID, "ubuntu"); err != nil {
		t.Fatal(err)
	}
	if err := a.StopVM(driverID, "ubuntu", false); err != nil {
		t.Fatal(err)
	}
	if err := a.startVMWithMode(driverID, "ubuntu", false, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.lifecycleSvc.Set(context.Background(), driver.NewVMRef(driverID, "ubuntu"), map[string]any{"memory": "8G"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := a.RestartVM(driverID, "ubuntu"); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteVM(driverID, "ubuntu", false); err != nil {
		t.Fatal(err)
	}
	if drv.starts != 3 || drv.stops != 2 || drv.deletes != 1 || drv.sets != 1 {
		t.Fatalf("starts=%d stops=%d deletes=%d", drv.starts, drv.stops, drv.deletes)
	}
}

func TestForceQuitWithUnreachableVMDriver(t *testing.T) {
	const driverID = "test.driver.unreachable"
	listErr := errors.New("runtime unavailable")
	drv := &appSecondDriver{id: driverID, listErr: listErr}
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.unreachable", Version: "1.0.0"},
		Source:   plugin.SourceBuiltin, Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, driverID, drv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(t.Context())
	a := &App{
		cfg:          &config.Config{DataRoot: t.TempDir()},
		lifecycleSvc: vmlifecycle.New(reg, driver.NewRouter(reg, nil), nil),
	}
	if err := a.ForceQuitApp(); !errors.Is(err, listErr) || a.shell.allowQuit {
		t.Fatalf("force quit: err=%v, allowQuit=%v", err, a.shell.allowQuit)
	}
}

func TestAppRecoveryActionsUseLifecycle(t *testing.T) {
	const driverID = driver.BuiltinReimsMacOSDriverID
	drv := &appSecondDriver{id: driverID, vms: []driver.VMInfo{{Name: "ubuntu", DriverID: driverID, Directory: t.TempDir(), State: "running"}}, actionResults: map[string]any{
		"enter_recovery": map[string]any{"running": true, "scheduled": true},
		"finish_install": map[string]any{"running": true, "installer_ejected": true, "network_enabled": true, "upgraded_nvme": true, "disk_controller_from": "ahci", "recovery_pending": true},
	}}
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{Manifest: plugin.Manifest{ID: "test.recovery", Version: "1.0.0"}, Source: plugin.SourceBuiltin, Desired: true, Activate: func(_ context.Context, sc *plugin.Scope) error {
		reg.RegisterGuestDriver(sc, driverID, drv)
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}, lifecycleSvc: vmlifecycle.New(reg, driver.NewRouter(reg, nil), nil), vm: vmInventoryController{transitions: map[string]string{}, pendingChanges: map[string][]PendingChange{}}}
	if err := a.EnterRecovery("ubuntu"); err != nil {
		t.Fatal(err)
	}
	if got := a.vm.pendingChanges[vmKey("ubuntu")]; len(got) != 1 || got[0].Field != "recovery" {
		t.Fatalf("enter pending = %+v", got)
	}
	a.vm.pendingChanges = map[string][]PendingChange{}
	if err := a.FinishInstall("ubuntu"); err != nil {
		t.Fatal(err)
	}
	if got := a.vm.pendingChanges[vmKey("ubuntu")]; len(got) != 4 {
		t.Fatalf("finish pending = %+v", got)
	}
	if len(drv.actions) != 2 || drv.actions[0] != "enter_recovery" || drv.actions[1] != "finish_install" {
		t.Fatalf("actions = %v", drv.actions)
	}
}

// A same-named VM in another driver must not make macOS-native flows or tray
// actions ambiguous once the owning driver is known.
func TestSameNameVMsAcrossDriversStayIndependent(t *testing.T) {
	mac := &appSecondDriver{id: driver.BuiltinReimsMacOSDriverID, vms: []driver.VMInfo{{Name: "dup", DriverID: driver.BuiltinReimsMacOSDriverID, Directory: t.TempDir(), State: "running"}}}
	lin := &appSecondDriver{id: "test.driver.linux", vms: []driver.VMInfo{{Name: "dup", DriverID: "test.driver.linux", Directory: t.TempDir(), State: "running"}}}
	reg := plugin.NewRegistry(nil)
	for _, d := range []*appSecondDriver{mac, lin} {
		d := d
		if err := reg.Register(plugin.PluginDef{Manifest: plugin.Manifest{ID: "test." + d.id, Version: "1.0.0"}, Source: plugin.SourceBuiltin, Desired: true,
			Activate: func(_ context.Context, sc *plugin.Scope) error { reg.RegisterGuestDriver(sc, d.id, d); return nil }}); err != nil {
			t.Fatal(err)
		}
	}
	reg.Reconcile(context.Background())
	a := &App{
		cfg:          &config.Config{DataRoot: t.TempDir()},
		lifecycleSvc: vmlifecycle.New(reg, driver.NewRouter(reg, nil), nil),
		vm: vmInventoryController{
			transitions:    map[string]string{},
			pendingChanges: map[string][]PendingChange{},
		},
	}

	if err := a.StopVM("", "dup", false); err == nil {
		t.Fatal("bare-name stop must stay ambiguous")
	}
	d, err := a.GetVMDetail("dup")
	if err != nil || d.Directory != mac.vms[0].Directory {
		t.Fatalf("GetVMDetail = %+v, %v", d, err)
	}
	if err := a.RestartVM(driver.BuiltinReimsMacOSDriverID, "dup"); err != nil {
		t.Fatal(err)
	}
	if mac.stops != 1 || mac.starts != 1 || lin.stops != 0 || lin.starts != 0 {
		t.Fatalf("macOS restart: mac stops=%d starts=%d, linux stops=%d starts=%d", mac.stops, mac.starts, lin.stops, lin.starts)
	}
	a.trayVMAction(lin.id, "dup", tray.ActRestart)
	if lin.stops != 1 || lin.starts != 1 || mac.stops != 1 || mac.starts != 1 {
		t.Fatalf("tray restart: mac stops=%d starts=%d, linux stops=%d starts=%d", mac.stops, mac.starts, lin.stops, lin.starts)
	}
}

func TestDeleteVMClearsTelemetryAndAgentSession(t *testing.T) {
	const driverID = "test.driver.cleanup"
	drv := &appSecondDriver{
		id:  driverID,
		vms: []driver.VMInfo{{Name: "dev", DriverID: driverID, Directory: t.TempDir(), State: "stopped"}},
	}
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.cleanup", Version: "1.0.0"},
		Source:   plugin.SourceBuiltin, Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, driverID, drv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	a := &App{
		cfg:          &config.Config{DataRoot: t.TempDir()},
		lifecycleSvc: vmlifecycle.New(reg, driver.NewRouter(reg, nil), nil),
		vm: vmInventoryController{
			transitions:    map[string]string{},
			pendingChanges: map[string][]PendingChange{},
		},
	}
	key := drv.vms[0].Ref().Key()
	a.recordTelemetryMilestone(key, "boot")
	a.beginAgentSession(nil, "test.plugin", drv.vms[0], "Auto", "stage1", "manual", true)

	if err := a.DeleteVM(driverID, "dev", false); err != nil {
		t.Fatal(err)
	}
	if a.hasActiveAgentSession(key) {
		t.Fatal("agent session remained active after deleting VM")
	}
	a.obs.telemetryMu.Lock()
	_, hasTelemetry := a.obs.vmTelemetry[key]
	a.obs.telemetryMu.Unlock()
	if hasTelemetry {
		t.Fatal("telemetry state remained after deleting VM")
	}
}

type coldRebootLockWait struct {
	context.Context
	waiting chan struct{}
}

func (ctx coldRebootLockWait) Done() <-chan struct{} {
	select {
	case ctx.waiting <- struct{}{}:
	default:
	}
	return ctx.Context.Done()
}

func TestStopVMCleansUpWatcherAndMonitorOnlyOnSuccess(t *testing.T) {
	const driverID = driver.BuiltinReimsMacOSDriverID
	vm := driver.VMInfo{Name: "stop-lifecycle-test", DriverID: driverID, Directory: t.TempDir(), State: "running"}
	key := vm.Ref().Key()
	drv := &appSecondDriver{id: driverID, vms: []driver.VMInfo{vm}}
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.stop", Version: "1.0.0"},
		Source:   plugin.SourceBuiltin, Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, driverID, drv)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(t.Context())
	watchCtx, cancelWatcher := context.WithCancel(t.Context())
	a := &App{
		cfg:          &config.Config{DataRoot: t.TempDir()},
		lifecycleSvc: vmlifecycle.New(reg, driver.NewRouter(reg, nil), nil),
		vm: vmInventoryController{
			transitions:    map[string]string{},
			rebootWatchers: map[string]rebootWatcherEntry{key: {id: 1, cancel: cancelWatcher}},
		},
	}
	t.Cleanup(func() { a.cancelRebootWatcher(vm.Name) })
	a.startVMMonitor(vm.Name, vm, time.Now())
	t.Cleanup(func() { a.stopVMMonitor(vm.Name) })
	a.obs.vmMonitors.mu.Lock()
	monitor := a.obs.vmMonitors.entries[vm.Name]
	a.obs.vmMonitors.mu.Unlock()
	if monitor.done == nil {
		t.Fatal("VM monitor did not start")
	}
	assertActive := func(wantTransition string, wantStopping int) {
		t.Helper()
		a.mu.Lock()
		watcher, hasWatcher := a.vm.rebootWatchers[key]
		transition, hasTransition := a.vm.transitions[key]
		stopping := a.vm.stoppingVMs[key]
		a.mu.Unlock()
		a.obs.vmMonitors.mu.Lock()
		currentMonitor, hasMonitor := a.obs.vmMonitors.entries[vm.Name]
		a.obs.vmMonitors.mu.Unlock()
		if !hasWatcher || watcher.id != 1 || watchCtx.Err() != nil || !hasMonitor || currentMonitor.id != monitor.id {
			t.Fatal("original reboot watcher or VM monitor was removed")
		}
		if transition != wantTransition || hasTransition != (wantTransition != "") {
			t.Fatalf("transition = %q, present=%t, want %q", transition, hasTransition, wantTransition)
		}
		if stopping != wantStopping {
			t.Fatalf("stopping count = %d, want %d", stopping, wantStopping)
		}
	}
	stopErr := errors.New("driver could not stop VM")
	drv.onStop = func() error {
		assertActive("stopping", 1)
		return stopErr
	}
	if err := a.StopVM(driverID, vm.Name, false); !errors.Is(err, stopErr) {
		t.Fatalf("StopVM = %v, want %v", err, stopErr)
	}
	assertActive("", 0)

	stopEntered := make(chan struct{})
	releaseStop := make(chan struct{})
	drv.onStop = func() error {
		close(stopEntered)
		select {
		case <-releaseStop:
			return nil
		case <-t.Context().Done():
			return t.Context().Err()
		}
	}
	stopResult := make(chan error, 1)
	go func() { stopResult <- a.StopVM(driverID, vm.Name, false) }()
	select {
	case <-stopEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("StopVM did not reach the driver")
	}
	assertActive("stopping", 1)
	a.recordVMList([]driver.VMListItem{{Name: vm.Name, DriverID: driverID, State: "stopped"}})
	assertActive("", 1)

	queued := coldRebootLockWait{Context: watchCtx, waiting: make(chan struct{}, 1)}
	rebootResult := make(chan error, 1)
	go func() {
		started, err := a.startColdRebootVM(queued, 1, vm.Name, false)
		if started {
			t.Error("cold reboot started a VM during manual stop")
		}
		rebootResult <- err
	}()
	select {
	case <-queued.waiting:
	case err := <-rebootResult:
		t.Fatalf("cold reboot returned before waiting for the VM lock: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("cold reboot did not wait for the VM lock")
	}
	close(releaseStop)
	select {
	case err := <-stopResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StopVM did not finish")
	}
	select {
	case err := <-rebootResult:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cold reboot did not exit")
	}
	if drv.starts != 0 {
		t.Fatalf("driver start calls = %d, want 0", drv.starts)
	}
	a.mu.Lock()
	_, hasWatcher := a.vm.rebootWatchers[key]
	_, stillStopping := a.vm.stoppingVMs[key]
	a.mu.Unlock()
	if stillStopping {
		t.Fatal("stop count remained after StopVM succeeded")
	}
	a.obs.vmMonitors.mu.Lock()
	_, hasMonitor := a.obs.vmMonitors.entries[vm.Name]
	a.obs.vmMonitors.mu.Unlock()
	if hasWatcher || !errors.Is(watchCtx.Err(), context.Canceled) || hasMonitor {
		t.Fatal("successful stop did not cancel the reboot watcher and remove the VM monitor")
	}
	select {
	case <-monitor.done:
	default:
		t.Fatal("successful stop did not wait for the VM monitor to exit")
	}
}

func TestStopVMMonitorWaitsForExitAndAllowsDirRemoval(t *testing.T) {
	vmDir := t.TempDir()
	logDir := filepath.Join(vmDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logDir, "qemu.log"), []byte("boot\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}
	if _, err := vmstart.SaveVMDisplay(vmDir, vmstart.VMDisplayConfig{TargetDisplay: "DISPLAY2"}); err != nil {
		t.Fatal(err)
	}
	const vmName = "monitor-wait-test"
	a.startVMMonitor(vmName, driver.VMInfo{
		Name:      vmName,
		DriverID:  driver.BuiltinReimsMacOSDriverID,
		Directory: vmDir,
	}, time.Now())
	a.stopVMMonitor(vmName)

	a.obs.vmMonitors.mu.Lock()
	_, stillRegistered := a.obs.vmMonitors.entries[vmName]
	a.obs.vmMonitors.mu.Unlock()
	if stillRegistered {
		t.Fatal("monitor entry still registered after stopVMMonitor")
	}
	if err := os.RemoveAll(vmDir); err != nil {
		t.Fatalf("removing VM dir after stopVMMonitor failed: %v", err)
	}
}

func TestStoppingVMMonitorStaysRegisteredUntilExit(t *testing.T) {
	const name = "monitor-concurrent-stop-test"
	a := &App{}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	a.obs.vmMonitors.mu.Lock()
	a.obs.vmMonitors.entries = map[string]vmMonitorEntry{name: {cancel: cancel, done: done}}
	a.obs.vmMonitors.mu.Unlock()

	stopped := make(chan struct{})
	go func() {
		a.stopVMMonitor(name)
		close(stopped)
	}()
	defer func() {
		close(done)
		<-stopped
	}()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("stop did not cancel the monitor")
	}
	a.obs.vmMonitors.mu.Lock()
	entry, ok := a.obs.vmMonitors.entries[name]
	a.obs.vmMonitors.mu.Unlock()
	if !ok || entry.done != done {
		t.Fatal("concurrent callers lost the monitor completion channel before exit")
	}
}

func TestStopVMMonitorRespectsTimeoutWhenStuck(t *testing.T) {
	origTimeout := vmMonitorStopTimeout
	vmMonitorStopTimeout = 30 * time.Millisecond
	t.Cleanup(func() { vmMonitorStopTimeout = origTimeout })

	const name = "monitor-stuck-timeout-test"
	a := &App{}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	a.obs.vmMonitors.mu.Lock()
	a.obs.vmMonitors.entries = map[string]vmMonitorEntry{name: {cancel: cancel, done: done}}
	a.obs.vmMonitors.mu.Unlock()
	t.Cleanup(func() {
		close(done)
	})

	finished := make(chan struct{})
	go func() {
		a.stopVMMonitor(name)
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("stopVMMonitor hung indefinitely when monitor goroutine did not exit")
	}
	if ctx.Err() == nil {
		t.Fatal("stopVMMonitor did not cancel the monitor context")
	}

	allFinished := make(chan struct{})
	go func() {
		a.stopAllVMMonitors()
		close(allFinished)
	}()
	select {
	case <-allFinished:
	case <-time.After(time.Second):
		t.Fatal("stopAllVMMonitors hung indefinitely when monitor goroutine did not exit")
	}
}

func TestValidateCreateProtectsDirectoryOfAnotherDriver(t *testing.T) {
	const driverID = "test.driver.linux"
	target := t.TempDir()
	child := filepath.Join(target, "ubuntu")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, ".reims-ctl-creating"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	drv := &appSecondDriver{id: driverID, vms: []driver.VMInfo{{Name: "ubuntu", DriverID: driverID, Directory: child}}}
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{Manifest: plugin.Manifest{ID: "test.linux", Version: "1.0.0"},
		Source: plugin.SourceBuiltin, Desired: true, Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, driverID, drv)
			return nil
		}}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(t.Context())
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}, lifecycleSvc: vmlifecycle.New(reg, driver.NewRouter(reg, nil), nil)}
	issues := a.ValidateCreate(reims.CreateOpts{Name: "new-mac", Dir: target})
	for _, issue := range issues {
		if issue.Field == "dir" && issue.Code == "dir_not_empty" {
			return
		}
	}
	t.Fatalf("expected directory conflict for VM registered by another driver, got %+v", issues)
}

func TestValidateCreateRejectsLeftoverNonEmptyVMDir(t *testing.T) {
	dataRoot := t.TempDir()
	a := &App{cfg: &config.Config{DataRoot: dataRoot}}
	leftoverDir := filepath.Join(a.cfg.XDGDataDir(), "reims-ctl", "vms", "macos-tahoe2")
	if err := os.MkdirAll(leftoverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftoverDir, "vm.toml"), []byte("name = \"macos-tahoe2\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	opts := reims.CreateOpts{
		Name:       "macos-tahoe2",
		SourceMode: "apple",
		MacOS:      "tahoe",
		CPUs:       2,
		Memory:     "4G",
		DiskSize:   "64G",
	}
	hasDirIssue := func(issues []reims.ValidationIssue) bool {
		for _, is := range issues {
			if is.Field == "dir" && is.Code == "dir_not_empty" {
				return true
			}
		}
		return false
	}
	if issues := a.ValidateCreate(opts); !hasDirIssue(issues) {
		t.Fatalf("expected dir_not_empty issue for leftover directory, got %+v", issues)
	}

	if err := os.RemoveAll(leftoverDir); err != nil {
		t.Fatal(err)
	}
	if issues := a.ValidateCreate(opts); hasDirIssue(issues) {
		t.Fatalf("unexpected dir_not_empty issue after clearing directory: %+v", issues)
	}
}
