package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

func TestFullscreenHotkeySettings(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}
	t.Cleanup(a.display.fullscreenHotkey.Close)
	want := FullscreenHotkeyStatus{Hotkey: host.DefaultFullscreenHotkey, DefaultHotkey: host.DefaultFullscreenHotkey}
	if got := a.GetFullscreenHotkey(); got != want {
		t.Fatalf("default status = %+v, want %+v", got, want)
	}

	want.Enabled = true
	want.Hotkey = "Ctrl+Alt+Enter"
	got, err := a.SetFullscreenHotkey(FullscreenHotkeyConfig{Enabled: true, Hotkey: "option+return+control"})
	if err != nil || got != want {
		t.Fatalf("enabled status = %+v, %v, want %+v", got, err, want)
	}
	path := filepath.Join(a.cfg.DataRoot, "reims-go.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetFullscreenHotkey(FullscreenHotkeyConfig{Hotkey: "Alt+Tab"}); err == nil {
		t.Fatal("invalid request succeeded")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) || a.GetFullscreenHotkey() != want {
		t.Fatalf("invalid update changed settings: read error = %v, status = %+v", err, a.GetFullscreenHotkey())
	}

	want.Enabled = false
	got, err = a.SetFullscreenHotkey(FullscreenHotkeyConfig{})
	if err != nil || got != want {
		t.Fatalf("disabled status = %+v, %v, want %+v", got, err, want)
	}
	saved, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if saved.FullscreenHotkeyEnabled || saved.FullscreenHotkey != want.Hotkey {
		t.Fatalf("saved settings = %t, %q", saved.FullscreenHotkeyEnabled, saved.FullscreenHotkey)
	}
	want.Enabled = true
	got, err = a.SetFullscreenHotkey(FullscreenHotkeyConfig{Enabled: true})
	if err != nil || got != want {
		t.Fatalf("re-enabled status = %+v, %v, want %+v", got, err, want)
	}
}

func TestFullscreenHotkeySyncWithInputPluginDisabled(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "reims-go.json")
	if err := os.WriteFile(path, []byte(`{"fullscreen_hotkey_enabled":true,"fullscreen_hotkey":"Alt+Tab","auto_pin_pcores":false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	// Far above real process IDs, so no live process supplies a creation time.
	pid := 0x7ffffff0
	svgaPID := pid + 4
	const driverID = driver.BuiltinReimsMacOSDriverID
	d := &fullscreenHotkeyTestDriver{appSecondDriver: appSecondDriver{id: driverID, vms: []driver.VMInfo{
		{Name: "mac", DriverID: driverID, Directory: dir, State: "running", PID: &pid},
		{Name: "svga", DriverID: driverID, Directory: dir, State: "running", PID: &svgaPID, DriverData: map[string]any{"graphics": "vmware-svga"}},
	}}}
	a := newDisplayTestApp(t, d)
	a.cfg = cfg
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: dir, HostVersion: "0.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	t.Cleanup(a.display.fullscreenHotkey.Close)
	a.pluginMgr = mgr
	if err := builtin.RegisterAll(mgr.Registry(), builtin.HostCallbacks{}, mgr.DesiredFor); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())
	if a.getInputService() == nil {
		t.Fatal("input plugin did not start")
	}
	if err := mgr.Disable(context.Background(), builtin.IDInput); err != nil {
		t.Fatal(err)
	}
	if a.getInputService() != nil {
		t.Fatal("input service is still present after disabling the plugin")
	}
	a.vm.lastVMs, err = a.listVMsInternal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantTargets := []host.IMETarget{{VMName: "mac", VMDir: dir, PID: uint32(pid), DriverID: driverID}}
	if got, _ := a.fullscreenHotkeyTargets(a.vm.lastVMs, nil); !slices.Equal(got, wantTargets) {
		t.Fatalf("fullscreen targets = %+v, want %+v", got, wantTargets)
	}
	a.syncFullscreenHotkeyTargets()
	d.shows = 0
	samePID := pid
	a.vm.lastVMs[0].PID = &samePID
	a.syncFullscreenHotkeyTargets()
	if d.shows != 0 {
		t.Fatalf("steady poll resolved %d VM details", d.shows)
	}
	newPID := pid + 8
	a.vm.lastVMs[0].PID = &newPID
	a.syncFullscreenHotkeyTargets()
	if d.shows != 1 {
		t.Fatalf("PID change resolved %d VM details, want 1", d.shows)
	}
	a.vm.lastVMs[0].PID = &pid
	a.syncFullscreenHotkeyTargets()
	got := a.GetFullscreenHotkey()
	if !got.Enabled || got.Hotkey != host.DefaultFullscreenHotkey || got.HookActive != (runtime.GOOS == "windows") ||
		cfg.AutoPinPCores || cfg.FullscreenHotkey != "Alt+Tab" {
		t.Fatalf("unexpected fallback status or config: %+v, %+v", got, cfg)
	}
	logCount := len(a.obs.recentLogs)
	a.onFullscreenHotkey(wantTargets[0], 0)
	if len(a.obs.recentLogs) != logCount {
		t.Fatal("shortcut attempted to toggle a VM without its foreground window")
	}
	if runtime.GOOS == "windows" {
		blocked := newDisplayTestApp(t, d)
		blocked.cfg.DataRoot = t.TempDir()
		blocked.vm.lastVMs = a.vm.lastVMs
		t.Cleanup(blocked.display.fullscreenHotkey.Close)
		status, err := blocked.SetFullscreenHotkey(FullscreenHotkeyConfig{Enabled: true, Hotkey: "F8"})
		if err != nil || !status.Enabled || status.HookActive {
			t.Fatalf("failed hook installation status = %+v, %v", status, err)
		}
	}
	a.vm.lastVMs = slices.DeleteFunc(a.vm.lastVMs, func(vm driver.VMListItem) bool { return vm.Name == "mac" })
	a.syncFullscreenHotkeyTargets()
	if got := a.GetFullscreenHotkey(); got.HookActive {
		t.Fatalf("hook still installed with only SVGA running: %+v", got)
	}
}

type fullscreenHotkeyTestDriver struct {
	appSecondDriver
	shows int
}

func (d *fullscreenHotkeyTestDriver) Show(ctx context.Context, name string) (driver.VMInfo, error) {
	d.shows++
	return d.appSecondDriver.Show(ctx, name)
}

func TestFullscreenHotkeySaveFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "reims-go.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: &config.Config{DataRoot: dir, FullscreenHotkey: "F8"}}
	t.Cleanup(a.display.fullscreenHotkey.Close)
	if _, err := a.SetFullscreenHotkey(FullscreenHotkeyConfig{Enabled: true, Hotkey: "F9"}); err == nil {
		t.Fatal("save to a directory succeeded")
	}
	if got := a.GetFullscreenHotkey(); got.Enabled || got.Hotkey != "F8" || got.HookActive {
		t.Fatalf("failed save changed app settings: %+v", got)
	}
}

type hostedNativeDisplayDriver struct {
	appSecondDriver
	caps          []string
	state         driver.NativeDisplayState
	fullscreenSet []bool
	focused       int
}

func (d *hostedNativeDisplayDriver) Capabilities() []string { return d.caps }

func (d *hostedNativeDisplayDriver) DisplayState(context.Context, string) (driver.NativeDisplayState, error) {
	return d.state, nil
}

func (d *hostedNativeDisplayDriver) SetFullscreen(_ context.Context, _ string, fullscreen bool) (bool, error) {
	d.fullscreenSet = append(d.fullscreenSet, fullscreen)
	d.state.Fullscreen = fullscreen
	return fullscreen, nil
}

func (d *hostedNativeDisplayDriver) FocusDisplay(context.Context, string) error {
	d.focused++
	return nil
}

func TestHostedNativeDisplayFullscreenAndHotkeyTargets(t *testing.T) {
	const drvID = "reims.driver.linux-fyrun"
	dir := t.TempDir()
	pid := uint32(os.Getpid())
	ct, _ := host.ProcessCreateTime(pid)
	drv := &hostedNativeDisplayDriver{
		appSecondDriver: appSecondDriver{
			id: drvID,
			vms: []driver.VMInfo{
				{Name: "gui", DriverID: drvID, Directory: dir, State: "running", Capabilities: []string{driver.CapHosted, driver.CapNativeDisplay}},
				{Name: "headless", DriverID: drvID, Directory: dir, State: "running", Capabilities: []string{driver.CapHosted}},
			},
		},
		caps: []string{driver.CapHosted, driver.CapNativeDisplay},
		state: driver.NativeDisplayState{
			SessionGen:        7,
			DisplayPID:        pid,
			ProcessCreateTime: ct,
			Active:            true,
			WindowCreated:     true,
		},
	}
	a := newDisplayTestApp(t, drv)
	t.Cleanup(a.display.fullscreenHotkey.Close)
	vms, err := a.listVMsInternal(context.Background())
	if err != nil {
		t.Fatalf("listVMsInternal: %v", err)
	}
	targets, _ := a.fullscreenHotkeyTargets(vms, nil)
	if len(targets) != 1 || targets[0].VMName != "gui" || targets[0].PID != pid || targets[0].SessionGen != 7 || targets[0].DriverID != drvID {
		t.Fatalf("hosted fullscreen targets = %+v, want single gui target with PID=%d SessionGen=7", targets, pid)
	}

	// ToggleVMFullscreen routes hosted+CapNativeDisplay VM to NativeDisplayDriver.
	fs, err := a.ToggleVMFullscreen(drvID, "gui")
	if err != nil || !fs || !slices.Equal(drv.fullscreenSet, []bool{true}) {
		t.Fatalf("ToggleVMFullscreen(gui) = (%v, %v), calls=%v", fs, err, drv.fullscreenSet)
	}
	// FocusVMWindow routes hosted+CapNativeDisplay VM to FocusDisplay.
	if err := a.FocusVMWindow(drvID, "gui"); err != nil || drv.focused != 1 {
		t.Fatalf("FocusVMWindow(gui) err=%v focused=%d", err, drv.focused)
	}
	// Hosted VM without instance-level CapNativeDisplay is still rejected.
	if _, err := a.ToggleVMFullscreen(drvID, "headless"); err == nil {
		t.Fatal("ToggleVMFullscreen(headless) succeeded, want error")
	}
}
