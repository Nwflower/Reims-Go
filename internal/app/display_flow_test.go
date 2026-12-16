package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmlifecycle "github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func newDisplayTestApp(t *testing.T, d driver.Driver) *App {
	t.Helper()
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.display", Version: "1.0.0"},
		Source:   plugin.SourceBuiltin,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, d.ID(), d)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(context.Background())
	router := driver.NewRouter(reg, nil)
	return &App{
		cfg:          config.Default(),
		driverRouter: router,
		lifecycleSvc: vmlifecycle.New(reg, router, nil),
	}
}

func TestGetAndSetVMDisplay(t *testing.T) {
	const driverID = driver.BuiltinReimsMacOSDriverID
	const name = "test-vm"
	pid := 123
	vm := driver.VMInfo{Name: name, DriverID: driverID, Directory: t.TempDir(), State: "stopped"}
	d := &appSecondDriver{id: driverID, vms: []driver.VMInfo{vm}}
	a := newDisplayTestApp(t, d)
	displays := []host.DisplayInfo{
		{Name: "DISPLAY1", Primary: true, Width: 1920, Height: 1080},
		{Name: "DISPLAY2", Width: 3840, Height: 2160, WorkWidth: 3840, WorkHeight: 2120},
	}
	moveCalls := 0
	var moveErr error
	a.display.displayHost = vmDisplayHost{
		displays: func() []host.DisplayInfo { return displays },
		move: func(gotPID uint32, target string, borderless bool) (bool, error) {
			moveCalls++
			if gotPID != uint32(pid) || target != "DISPLAY2" || borderless {
				t.Fatalf("move(%d, %q, %t)", gotPID, target, borderless)
			}
			if cfg := vmstart.ReadVMDisplay(vm.Directory); cfg.TargetDisplay != "display2" {
				t.Fatalf("config when moving = %+v", cfg)
			}
			return moveErr == nil, moveErr
		},
	}

	status, err := a.GetVMDisplay(driverID, name)
	if err != nil || status.TargetDisplay != "" || status.EffectiveDisplay != "DISPLAY1" ||
		!status.Connected || status.FallbackToPrimary || status.Running || len(status.Displays) != 2 {
		t.Fatalf("get default = %+v, %v", status, err)
	}
	if _, err := a.SetVMDisplay(driverID, name, "DISCONNECTED"); !errors.Is(err, host.ErrDisplayNotFound) {
		t.Fatalf("new offline display error = %v", err)
	}
	status, err = a.SetVMDisplay(driverID, name, " DISPLAY2 ")
	if err != nil || status.TargetDisplay != "DISPLAY2" || status.EffectiveDisplay != "DISPLAY2" || moveCalls != 0 {
		t.Fatalf("set while stopped = %+v, %v, %d moves", status, err, moveCalls)
	}
	wantPresets, _ := host.RecommendDisplayPresets(&displays[1])
	if !slices.Equal(status.DisplayPresets, wantPresets) || !status.FullscreenHiDPI || status.HiDPIAdvice != host.HiDPIAdvice(&displays[1], wantPresets) {
		t.Fatalf("display recommendations = %+v", status)
	}
	displays = displays[:1]
	status, err = a.GetVMDisplay(driverID, name)
	if err != nil || status.TargetDisplay != "DISPLAY2" || status.EffectiveDisplay != "DISPLAY1" || status.Connected || !status.FallbackToPrimary {
		t.Fatalf("get offline display = %+v, %v", status, err)
	}
	if status, err := a.SetVMDisplay(driverID, name, "display2"); err != nil || !status.FallbackToPrimary {
		t.Fatalf("keep offline display = %+v, %v", status, err)
	}
	if status, err := a.SetVMDisplay(driverID, name, " PRIMARY "); err != nil || status.TargetDisplay != "" ||
		status.FallbackToPrimary || vmstart.ReadVMDisplay(vm.Directory).TargetDisplay != "" {
		t.Fatalf("clear offline display = %+v, %v", status, err)
	}

	displays = append(displays, host.DisplayInfo{Name: "DISPLAY2"})
	d.vms[0].State = "running"
	// The detail view for the built-in driver gets its PID from the list.
	a.vm.lastVMsAt = time.Now()
	a.vm.lastVMs = []driver.VMListItem{{Name: name, DriverID: driverID, State: "running", PID: &pid}}
	status, err = a.SetVMDisplay(driverID, name, "display2")
	if err != nil || !status.Running || !status.Connected || status.EffectiveDisplay != "DISPLAY2" ||
		!status.AppliedLive || status.MoveError != "" || moveCalls != 1 {
		t.Fatalf("set while running = %+v, %v, %d moves", status, err, moveCalls)
	}
	moveErr = host.ErrDisplayWindowNotFound
	if status, err := a.SetVMDisplay(driverID, name, "display2"); err != nil || status.AppliedLive || status.MoveError != "" || moveCalls != 2 {
		t.Fatalf("set before window creation = %+v, %v, %d moves", status, err, moveCalls)
	}
	if logs := strings.Join(a.obs.recentLogs, "\n"); !strings.Contains(logs, "Moved VM window") || !strings.Contains(logs, "Display window not ready") {
		t.Fatalf("VM display logs = %s", logs)
	}
	if _, err := vmstart.SaveVMDisplay(vm.Directory, vmstart.VMDisplayConfig{}); err != nil {
		t.Fatal(err)
	}
	moveErr = errors.New("move failed")
	status, err = a.SetVMDisplay(driverID, name, "display2")
	if err != nil || status.AppliedLive || !strings.Contains(status.MoveError, moveErr.Error()) || moveCalls != 3 {
		t.Fatalf("set with move failure = %+v, %v, %d moves", status, err, moveCalls)
	}
	if cfg := vmstart.ReadVMDisplay(vm.Directory); cfg.TargetDisplay != "display2" {
		t.Fatalf("config after move failure = %+v", cfg)
	}
}

func TestSetVMDisplayPreservesAutoResolution(t *testing.T) {
	const driverID = driver.BuiltinReimsMacOSDriverID
	vm := driver.VMInfo{Name: "test-vm", DriverID: driverID, Directory: t.TempDir(), State: "stopped"}
	a := newDisplayTestApp(t, &appSecondDriver{id: driverID, vms: []driver.VMInfo{vm}})
	a.display.displayHost.displays = func() []host.DisplayInfo {
		return []host.DisplayInfo{{Name: "DISPLAY1", Primary: true}, {Name: "DISPLAY2"}}
	}
	if _, err := vmstart.SaveVMAutoResolution(vm.Directory, true); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"DISPLAY2", ""} {
		if _, err := a.SetVMDisplay(driverID, vm.Name, target); err != nil {
			t.Fatal(err)
		}
		if got := vmstart.ReadVMDisplay(vm.Directory); got != (vmstart.VMDisplayConfig{TargetDisplay: target, AutoResolution: true}) {
			t.Fatalf("selection %q saved %+v", target, got)
		}
	}
}

func TestSetVMDisplayReadOnly(t *testing.T) {
	const driverID = driver.BuiltinReimsMacOSDriverID
	vm := driver.VMInfo{Name: "test-vm", DriverID: driverID, Directory: t.TempDir(), State: "stopped"}
	a := newDisplayTestApp(t, &appSecondDriver{id: driverID, vms: []driver.VMInfo{vm}})
	a.root = dataroot.Status{Dir: vm.Directory, ReadOnly: true, Reason: dataroot.ReasonNewer}
	a.display.displayHost.displays = func() []host.DisplayInfo {
		return []host.DisplayInfo{{Name: "DISPLAY1", Primary: true}, {Name: "DISPLAY2"}}
	}
	path := filepath.Join(vm.Directory, ".reims-go-display.json")
	const original = "{\"target_display\":\"DISPLAY1\"}\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"DISPLAY2", ""} {
		_, err := a.SetVMDisplay(driverID, vm.Name, target)
		var coded *i18n.CodedError
		if !errors.As(err, &coded) || coded.Code != "E_DATAROOT_NEWER" {
			t.Fatalf("set %q on read-only data root: %v", target, err)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != original {
			t.Fatalf("config after setting %q = %q, %v", target, data, err)
		}
	}
}

func TestVMDisplayRejectsUnknownDriverWithoutLifecycleService(t *testing.T) {
	a := &App{cfg: config.Default()}
	const driverID = "test.driver.other"
	_, getErr := a.GetVMDisplay(driverID, "test-vm")
	_, setErr := a.SetVMDisplay(driverID, "test-vm", "")
	for _, err := range []error{getErr, setErr} {
		if !errors.Is(err, ErrServiceUnavailable) {
			t.Fatalf("unknown driver error = %v, want ErrServiceUnavailable", err)
		}
	}
}

type displayPIDTestDriver struct {
	appSecondDriver
	listPID *int
	listErr error
}

func (d *displayPIDTestDriver) List(context.Context) ([]driver.VMInfo, error) {
	vm := d.vms[0]
	vm.PID = d.listPID
	return []driver.VMInfo{vm}, d.listErr
}

func TestSetVMDisplayRefreshesStoppedPIDCache(t *testing.T) {
	const driverID = driver.BuiltinReimsMacOSDriverID
	pid := 123
	vm := driver.VMInfo{Name: "test-vm", DriverID: driverID, Directory: t.TempDir(), State: "running"}
	d := &displayPIDTestDriver{appSecondDriver: appSecondDriver{id: driverID, vms: []driver.VMInfo{vm}}, listPID: &pid}
	a := newDisplayTestApp(t, d)
	a.vm.lastVMsAt = time.Now()
	a.vm.lastVMs = []driver.VMListItem{{Name: vm.Name, DriverID: driverID, State: "stopped"}}
	moveCalls := 0
	a.display.displayHost = vmDisplayHost{
		displays: func() []host.DisplayInfo { return []host.DisplayInfo{{Name: "DISPLAY1"}, {Name: "DISPLAY2"}} },
		move: func(gotPID uint32, target string, _ bool) (bool, error) {
			moveCalls++
			if gotPID != uint32(pid) || target != "DISPLAY1" {
				t.Fatalf("move(%d, %q)", gotPID, target)
			}
			return true, nil
		},
	}
	status, err := a.SetVMDisplay(driverID, vm.Name, "DISPLAY1")
	if err != nil || !status.Running || !status.AppliedLive || status.MoveError != "" || moveCalls != 1 {
		t.Fatalf("set with stale cache = %+v, %v, %d moves", status, err, moveCalls)
	}

	d.listErr = errors.New("PID lookup failed")
	status, err = a.SetVMDisplay(driverID, vm.Name, "DISPLAY2")
	if err != nil || status.AppliedLive || !strings.Contains(status.MoveError, d.listErr.Error()) || moveCalls != 1 {
		t.Fatalf("set with PID lookup failure = %+v, %v, %d moves", status, err, moveCalls)
	}
	if cfg := vmstart.ReadVMDisplay(vm.Directory); cfg.TargetDisplay != "DISPLAY2" {
		t.Fatalf("config after PID lookup failure = %+v", cfg)
	}
}

func TestSetVMDisplayDoesNotBlockOtherVMs(t *testing.T) {
	const driverID = driver.BuiltinReimsMacOSDriverID
	pid := 123
	vmA := driver.VMInfo{Name: "VM-A", DriverID: driverID, Directory: t.TempDir(), State: "running", PID: &pid}
	vmB := driver.VMInfo{Name: "VM-B", DriverID: driverID, Directory: t.TempDir(), State: "stopped"}
	a := newDisplayTestApp(t, &appSecondDriver{id: driverID, vms: []driver.VMInfo{vmA, vmB}})
	moving := make(chan struct{})
	release := make(chan struct{})
	a.display.displayHost = vmDisplayHost{
		displays: func() []host.DisplayInfo { return []host.DisplayInfo{{Name: "DISPLAY2"}} },
		move: func(uint32, string, bool) (bool, error) {
			close(moving)
			<-release
			return true, nil
		},
	}
	var pending sync.WaitGroup
	defer func() {
		close(release)
		pending.Wait()
	}()
	aResult := make(chan error, 1)
	pending.Go(func() {
		_, err := a.SetVMDisplay(driverID, vmA.Name, "DISPLAY2")
		aResult <- err
	})
	select {
	case <-moving:
	case err := <-aResult:
		t.Fatalf("VM-A returned before moving: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("VM-A did not begin moving")
	}
	bResult := make(chan error, 1)
	pending.Go(func() {
		_, err := a.SetVMDisplay(driverID, vmB.Name, "DISPLAY2")
		bResult <- err
	})
	select {
	case err := <-bResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("VM-B could not save while VM-A was moving")
	}
	if status, err := a.GetVMDisplay(driverID, vmB.Name); err != nil || status.TargetDisplay != "DISPLAY2" {
		t.Fatalf("get VM-B while VM-A is moving = %+v, %v", status, err)
	}
}

func TestPositionVMDisplayOnStartAfterManualSelection(t *testing.T) {
	for _, manualMoved := range []bool{true, false} {
		name := "manual window unavailable"
		if manualMoved {
			name = "manual move succeeded"
		}
		t.Run(name, func(t *testing.T) {
			const driverID = driver.BuiltinReimsMacOSDriverID
			pid := 123
			vm := vmInfoFromMacOSDetail(reims.VMDetail{Name: "test-vm", Directory: t.TempDir(), State: "running", Borderless: true})
			vm.PID = &pid
			if _, err := vmstart.SaveVMDisplay(vm.Directory, vmstart.VMDisplayConfig{TargetDisplay: "DISPLAY1"}); err != nil {
				t.Fatal(err)
			}
			a := newDisplayTestApp(t, &appSecondDriver{id: driverID, vms: []driver.VMInfo{vm}})
			manualMoves, startMoves := 0, 0
			a.display.displayHost = vmDisplayHost{
				displays: func() []host.DisplayInfo { return []host.DisplayInfo{{Name: "DISPLAY1"}, {Name: "DISPLAY2"}} },
				move: func(_ uint32, target string, borderless bool) (bool, error) {
					if target != "DISPLAY2" {
						t.Fatalf("move used stale target %q", target)
					}
					if borderless {
						startMoves++
						return true, nil
					}
					manualMoves++
					if !manualMoved {
						return false, host.ErrDisplayWindowNotFound
					}
					return true, nil
				},
			}
			ticks := make(chan time.Time, 1)
			ticks <- time.Time{}
			close(ticks)
			a.positionVMDisplayOnStart(context.Background(), vm, ticks, func(context.Context) (int, error) {
				status, err := a.SetVMDisplay(driverID, vm.Name, "DISPLAY2")
				if err != nil || status.AppliedLive != manualMoved || status.MoveError != "" {
					t.Fatalf("manual move = %+v, %v", status, err)
				}
				return pid, nil
			})
			wantStartMoves := 1
			if manualMoved {
				wantStartMoves = 0
			}
			if manualMoves != 1 || startMoves != wantStartMoves {
				t.Fatalf("got %d manual moves and %d start moves, want 1 and %d", manualMoves, startMoves, wantStartMoves)
			}
		})
	}
}

func TestPositionVMDisplayOnStart(t *testing.T) {
	vm := vmInfoFromMacOSDetail(reims.VMDetail{Name: "test-vm", Directory: t.TempDir(), Borderless: true})
	if _, err := vmstart.SaveVMDisplay(vm.Directory, vmstart.VMDisplayConfig{TargetDisplay: "DISPLAY2"}); err != nil {
		t.Fatal(err)
	}
	displays := []host.DisplayInfo{{Name: "DISPLAY1", Primary: true}, {Name: "DISPLAY2"}}
	probes, moves := 0, 0
	a := &App{
		display: displayInputController{displayHost: vmDisplayHost{
			displays: func() []host.DisplayInfo { return displays },
			move: func(pid uint32, target string, borderless bool) (bool, error) {
				moves++
				want := displays[len(displays)-1].Name
				if pid != 123 || target != want || !borderless {
					t.Fatalf("start move(%d, %q, %t)", pid, target, borderless)
				}
				if moves == 1 {
					return false, host.ErrDisplayWindowNotFound
				}
				return true, nil
			},
		}},
	}
	ticks := make(chan time.Time, 4)
	for range cap(ticks) {
		ticks <- time.Time{}
	}
	a.positionVMDisplayOnStart(context.Background(), vm, ticks, func(context.Context) (int, error) {
		probes++
		switch probes {
		case 1:
			return 0, nil
		case 2, 3:
			return 123, nil
		default:
			t.Fatal("continued probing after moving the window")
			return 0, nil
		}
	})
	if probes != 3 || moves != 2 || !strings.Contains(strings.Join(a.obs.recentLogs, "\n"), "Moved VM window") {
		t.Fatalf("start: %d probes, %d moves, logs %v", probes, moves, a.obs.recentLogs)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.positionVMDisplayOnStart(ctx, vm, ticks, func(context.Context) (int, error) {
		t.Fatal("probed after cancellation")
		return 0, nil
	})
	displays = displays[:1]
	ticks <- time.Time{}
	a.positionVMDisplayOnStart(context.Background(), vm, ticks, func(context.Context) (int, error) {
		return 123, nil
	})
	if moves != 3 || vmstart.ReadVMDisplay(vm.Directory).TargetDisplay != "DISPLAY2" {
		t.Fatalf("expected a primary-display move with the saved target retained, got %d moves", moves)
	}
	if logs := strings.Join(a.obs.recentLogs, "\n"); !strings.Contains(logs, "Using the primary display") {
		t.Fatalf("fallback log missing: %s", logs)
	}
}
