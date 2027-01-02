package app

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/macosdriver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func TestNativeAspectLockTracksLaunchPID(t *testing.T) {
	a := &App{
		cfg:     &config.Config{},
		display: displayInputController{aspectLockProcessCreateTime: func(uint32) (int64, bool) { return 100, true }},
	}
	key := vmKey("mac")
	a.beginAspectLockLaunch(key)
	if !a.aspectLockSuppressedLocked(key, 42) {
		t.Fatal("client lock was available during launch")
	}
	sampledBeforeLaunch := time.Now().Add(-time.Second)
	a.finishAspectLockLaunch(key, driver.StartResult{NativeWindowAspectLock: true}, nil)
	a.observeNativeAspectLocks(nil, sampledBeforeLaunch)
	if !a.aspectLockSuppressedLocked(key, 42) {
		t.Fatal("stale stopped listing cleared the launch")
	}
	pid := 42
	vm := driver.VMListItem{Name: "mac", Dir: t.TempDir(), DriverID: driver.BuiltinReimsMacOSDriverID, PID: &pid, State: "running"}
	a.observeNativeAspectLocks([]driver.VMListItem{vm}, time.Now())
	if got := a.display.nativeAspectLocks[key].pid; got != pid || !a.aspectLockSuppressedLocked(key, pid) {
		t.Fatalf("protected native PID = %d, want %d", got, pid)
	}
	if record, err := vmstart.ReadNativeAspectLockRuntime(vm.Dir); err != nil || record.PID != pid || record.CreatedAt != 100 {
		t.Fatalf("record from the first list PID before qemu.pid = %+v, %v", record, err)
	}
	nextPID := 43
	vm.PID = &nextPID
	a.observeNativeAspectLocks([]driver.VMListItem{vm}, time.Now())
	if a.aspectLockSuppressedLocked(key, nextPID) || len(a.display.nativeAspectLocks) != 0 {
		t.Fatal("the previous launch suppressed a replacement process")
	}
	if _, err := vmstart.ReadNativeAspectLockRuntime(vm.Dir); !os.IsNotExist(err) {
		t.Fatalf("record after PID change: %v", err)
	}
}

func TestNativeAspectLockRestoredAfterClientRestart(t *testing.T) {
	original, fixture := newDisplayCtlApp(t, displayCtlFixture{State: "running", Resolution: "1280x800"}, true)
	dir := fixture().Dir
	key := vmKey(displayFixtureVM)
	const createdAt = 123456
	pid := 42
	lookup := func(query uint32) (int64, bool) { return createdAt, query == uint32(pid) }
	vm := driver.VMListItem{Name: displayFixtureVM, Dir: dir, DriverID: driver.BuiltinReimsMacOSDriverID, PID: &pid, State: "running"}
	if _, err := vmstart.SaveVMLockAspectRatio(dir, true); err != nil {
		t.Fatal(err)
	}
	original.display.aspectLockProcessCreateTime = lookup
	original.beginAspectLockLaunch(key)
	original.finishAspectLockLaunch(key, driver.StartResult{NativeWindowAspectLock: true}, nil)
	original.observeNativeAspectLocks([]driver.VMListItem{vm}, time.Now())
	if detail, err := original.GetVMDetail(displayFixtureVM); err != nil || !detail.NativeWindowAspectLock {
		t.Fatalf("detail after the first list but before qemu.pid = %+v, %v", detail, err)
	}

	reopen := func() *App {
		a := newDisplayTestApp(t, macosdriver.NewReimsMacOSDriver(func() config.Config { return *original.cfg }, macosdriver.Options{LegacyRuntime: true}))
		a.cfg = original.cfg
		a.vm.pendingChanges = make(map[string][]PendingChange)
		a.display.aspectLockProcessCreateTime = lookup
		return a
	}
	// Before qemu.pid appears, a reopened client still verifies the persisted record.
	if detail, err := reopen().GetVMDetail(displayFixtureVM); err != nil || !detail.NativeWindowAspectLock {
		t.Fatalf("reopened detail before qemu.pid = %+v, %v", detail, err)
	}
	beforePIDFile := reopen()
	enabled := false
	if err := beforePIDFile.ApplyVMSettings(reims.SetOpts{Name: displayFixtureVM, LockAspectRatio: &enabled}); err != nil {
		t.Fatal(err)
	}
	want := []PendingChange{{Field: "lock_aspect_ratio", From: "true", To: "false"}}
	if got := beforePIDFile.vm.pendingChanges[key]; !slices.Equal(got, want) {
		t.Fatalf("pending changes before qemu.pid and first poll = %v, want %v", got, want)
	}
	beforePIDFile.observeNativeAspectLocks([]driver.VMListItem{vm}, time.Now())
	if got := beforePIDFile.vm.pendingChanges[key]; !slices.Equal(got, want) {
		t.Fatalf("pending changes after first poll = %v, want %v", got, want)
	}
	if _, err := vmstart.SaveVMLockAspectRatio(dir, true); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(pid)), 0o600); err != nil {
		t.Fatal(err)
	}

	a := reopen()
	a.observeNativeAspectLocks([]driver.VMListItem{vm}, time.Now())
	if got, ok := a.aspectLockTarget(vm); ok {
		t.Fatalf("client snap selected the native PID: %+v", got)
	}
	detail, err := reopen().GetVMDetail(displayFixtureVM)
	if err != nil || !detail.NativeWindowAspectLock {
		t.Fatalf("detail before the first poll = %+v, %v", detail, err)
	}
	a = reopen()
	if err := a.ApplyVMSettings(reims.SetOpts{Name: displayFixtureVM, LockAspectRatio: &enabled}); err != nil {
		t.Fatal(err)
	}
	if got := a.vm.pendingChanges[key]; !slices.Equal(got, want) {
		t.Fatalf("pending changes before the first poll = %v, want %v", got, want)
	}
	detail, err = a.GetVMDetail(displayFixtureVM)
	if err != nil || !detail.NativeWindowAspectLock || detail.LockAspectRatio {
		t.Fatalf("detail after disabling the setting = %+v, %v", detail, err)
	}
}

func TestNativeAspectLockRejectsStaleRuntimeRecord(t *testing.T) {
	for _, tc := range []struct {
		name, state     string
		saved, creation int64
		known           bool
	}{
		{"reused PID", "running", 100, 101, true},
		{"no current creation time", "running", 100, 0, false},
		{"no saved creation time", "running", 0, 100, true},
		{"stopped VM", "stopped", 100, 100, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, fixture := newDisplayCtlApp(t, displayCtlFixture{State: tc.state, Resolution: "1280x800"}, true)
			dir := fixture().Dir
			pid := 42
			if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(pid)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := vmstart.SaveNativeAspectLockRuntime(dir, vmstart.NativeAspectLockRuntime{PID: pid, CreatedAt: tc.saved}); err != nil {
				t.Fatal(err)
			}
			if _, err := vmstart.SaveVMLockAspectRatio(dir, true); err != nil {
				t.Fatal(err)
			}
			a.display.aspectLockProcessCreateTime = func(uint32) (int64, bool) { return tc.creation, tc.known }
			detail, err := a.GetVMDetail(displayFixtureVM)
			if err != nil || detail.NativeWindowAspectLock || len(a.display.nativeAspectLocks) != 0 {
				t.Fatalf("stale record enabled native lock: %+v, %v", detail, err)
			}
			if _, err := vmstart.ReadNativeAspectLockRuntime(dir); !os.IsNotExist(err) {
				t.Fatalf("stale record was retained: %v", err)
			}
			if tc.state == "running" {
				vm := driver.VMListItem{Name: displayFixtureVM, Dir: dir, DriverID: driver.BuiltinReimsMacOSDriverID, PID: &pid, State: tc.state}
				if target, ok := a.aspectLockTarget(vm); !ok || target.PID != uint32(pid) {
					t.Fatalf("client snap did not take over for the non-native process: %+v", target)
				}
			}
		})
	}
}

func TestApplyLockAspectRatioWhileRunning(t *testing.T) {
	for _, tc := range []struct {
		name             string
		native, starting bool
	}{
		{"client lock", false, false},
		{"native lock", true, false},
		{"native lock during launch", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, fixture := newDisplayCtlApp(t, displayCtlFixture{State: "running", Resolution: "1280x800"}, true)
			t.Cleanup(a.display.aspectLock.Close)
			dir := fixture().Dir
			if _, err := vmstart.SaveVMLockAspectRatio(dir, true); err != nil {
				t.Fatal(err)
			}
			key := vmKey(displayFixtureVM)
			pid := 42
			var pending []PendingChange
			if tc.starting {
				a.beginAspectLockLaunch(key)
			} else if tc.native {
				if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte("42"), 0o600); err != nil {
					t.Fatal(err)
				}
				a.display.aspectLockProcessCreateTime = func(uint32) (int64, bool) { return 100, true }
				a.display.nativeAspectLocks = map[string]nativeAspectLock{key: {pid: 42, createdAt: 100}}
			} else {
				a.vm.lastVMs = []driver.VMListItem{{Name: displayFixtureVM, Dir: dir, DriverID: driver.BuiltinReimsMacOSDriverID, PID: &pid, State: "running"}}
			}
			if tc.native {
				pending = []PendingChange{{Field: "lock_aspect_ratio", From: "true", To: "false"}}
			}
			for _, enabled := range []bool{false, true} {
				if err := a.ApplyVMSettings(reims.SetOpts{Name: displayFixtureVM, LockAspectRatio: &enabled}); err != nil {
					t.Fatal(err)
				}
				if tc.starting && !enabled {
					a.finishAspectLockLaunch(key, driver.StartResult{NativeWindowAspectLock: true}, nil)
				}
				if enabled {
					if !tc.native && runtime.GOOS != "windows" {
						pending = []PendingChange{{Field: "lock_aspect_ratio", From: "false", To: "true"}}
					} else {
						pending = nil
					}
				}
				if got := vmstart.ReadVMDisplay(dir).LockAspectRatio; got != enabled || !slices.Equal(a.vm.pendingChanges[key], pending) {
					t.Fatalf("stored aspect lock = %t, pending = %v, want %t and %v", got, a.vm.pendingChanges[key], enabled, pending)
				}
			}
			if got := fixture().Commands; len(got) != 0 {
				t.Fatalf("client setting went to reims-ctl: %v", got)
			}
		})
	}
}

func TestApplyLockAspectRatioPendingWhenClientSnapInactive(t *testing.T) {
	a, fixture := newDisplayCtlApp(t, displayCtlFixture{State: "running", Resolution: "1280x800"}, true)
	t.Cleanup(a.display.aspectLock.Close)
	dir := fixture().Dir
	key := vmKey(displayFixtureVM)

	// Without a live PID in lastVMs, client snap cannot attach yet, so enabling records a pending change.
	enable := true
	if err := a.ApplyVMSettings(reims.SetOpts{Name: displayFixtureVM, LockAspectRatio: &enable}); err != nil {
		t.Fatal(err)
	}
	want := []PendingChange{{Field: "lock_aspect_ratio", From: "false", To: "true"}}
	if got := a.vm.pendingChanges[key]; !slices.Equal(got, want) {
		t.Fatalf("pending after enable without active client snap = %v, want %v", got, want)
	}
	// Turning it back off clears the pending change cleanly.
	disable := false
	if err := a.ApplyVMSettings(reims.SetOpts{Name: displayFixtureVM, LockAspectRatio: &disable}); err != nil {
		t.Fatal(err)
	}
	if got := a.vm.pendingChanges[key]; len(got) != 0 {
		t.Fatalf("pending after revert to false = %v, want empty", got)
	}
	// Re-enable, then once Windows sync activates the client snap target, the pending enable clears.
	if err := a.ApplyVMSettings(reims.SetOpts{Name: displayFixtureVM, LockAspectRatio: &enable}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		pid := 42
		a.vm.lastVMs = []driver.VMListItem{{Name: displayFixtureVM, Dir: dir, DriverID: driver.BuiltinReimsMacOSDriverID, PID: &pid, State: "running"}}
		active := a.syncAspectLockTargets()
		if !active[key] || len(a.vm.pendingChanges[key]) != 0 {
			t.Fatalf("after client snap activation: active=%t pending=%v, want active=true and empty pending", active[key], a.vm.pendingChanges[key])
		}
	}
}

func TestAspectLockTargetCachesResolutionPerPID(t *testing.T) {
	a, fixture := newDisplayCtlApp(t, displayCtlFixture{State: "running", Resolution: "1280x800"}, true)
	dir := fixture().Dir
	if _, err := vmstart.SaveVMLockAspectRatio(dir, true); err != nil {
		t.Fatal(err)
	}
	pid := 42
	vm := driver.VMListItem{Name: displayFixtureVM, Dir: dir, DriverID: driver.BuiltinReimsMacOSDriverID, PID: &pid, State: "running"}
	target, ok := a.aspectLockTarget(vm)
	if !ok || target.RatioW != 1280 || target.RatioH != 800 {
		t.Fatalf("first aspectLockTarget = %+v, %t, want 1280x800", target, ok)
	}
	// Break runtime resolution lookup: a cached lookup for the same PID must not invoke reims-ctl show again.
	origRoot := a.cfg.DataRoot
	a.cfg.DataRoot = t.TempDir()
	cached, ok := a.aspectLockTarget(vm)
	if !ok || cached != target {
		t.Fatalf("cached aspectLockTarget = %+v, %t, want %+v", cached, ok, target)
	}
	// A new PID bypasses the old PID's cache and queries reims-ctl again.
	a.cfg.DataRoot = origRoot
	nextPID := 43
	vm.PID = &nextPID
	refreshed, ok := a.aspectLockTarget(vm)
	if !ok || refreshed.PID != uint32(nextPID) || refreshed.RatioW != 1280 || refreshed.RatioH != 800 {
		t.Fatalf("refreshed aspectLockTarget for new PID = %+v, %t", refreshed, ok)
	}
}
