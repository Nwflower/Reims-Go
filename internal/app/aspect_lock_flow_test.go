package app

import (
	"os"
	"path/filepath"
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
		cfg:                         &config.Config{},
		aspectLockProcessCreateTime: func(uint32) (int64, bool) { return 100, true },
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
	if got := a.nativeAspectLocks[key].pid; got != pid || !a.aspectLockSuppressedLocked(key, pid) {
		t.Fatalf("protected native PID = %d, want %d", got, pid)
	}
	if record, err := vmstart.ReadNativeAspectLockRuntime(vm.Dir); err != nil || record.PID != pid || record.CreatedAt != 100 {
		t.Fatalf("record from the first list PID before qemu.pid = %+v, %v", record, err)
	}
	nextPID := 43
	vm.PID = &nextPID
	a.observeNativeAspectLocks([]driver.VMListItem{vm}, time.Now())
	if a.aspectLockSuppressedLocked(key, nextPID) || len(a.nativeAspectLocks) != 0 {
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
	original.aspectLockProcessCreateTime = lookup
	original.beginAspectLockLaunch(key)
	original.finishAspectLockLaunch(key, driver.StartResult{NativeWindowAspectLock: true}, nil)
	original.observeNativeAspectLocks([]driver.VMListItem{vm}, time.Now())
	if detail, err := original.GetVMDetail(displayFixtureVM); err != nil || !detail.NativeWindowAspectLock {
		t.Fatalf("detail after the first list but before qemu.pid = %+v, %v", detail, err)
	}

	reopen := func() *App {
		a := newDisplayTestApp(t, macosdriver.NewReimsMacOSDriver(func() config.Config { return *original.cfg }))
		a.cfg = original.cfg
		a.pendingChanges = make(map[string][]PendingChange)
		a.aspectLockProcessCreateTime = lookup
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
	if got := beforePIDFile.pendingChanges[key]; !slices.Equal(got, want) {
		t.Fatalf("pending changes before qemu.pid and first poll = %v, want %v", got, want)
	}
	beforePIDFile.observeNativeAspectLocks([]driver.VMListItem{vm}, time.Now())
	if got := beforePIDFile.pendingChanges[key]; !slices.Equal(got, want) {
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
	if got := a.pendingChanges[key]; !slices.Equal(got, want) {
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
			a.aspectLockProcessCreateTime = func(uint32) (int64, bool) { return tc.creation, tc.known }
			detail, err := a.GetVMDetail(displayFixtureVM)
			if err != nil || detail.NativeWindowAspectLock || len(a.nativeAspectLocks) != 0 {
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
			dir := fixture().Dir
			if _, err := vmstart.SaveVMLockAspectRatio(dir, true); err != nil {
				t.Fatal(err)
			}
			key := vmKey(displayFixtureVM)
			var pending []PendingChange
			if tc.starting {
				a.beginAspectLockLaunch(key)
			} else if tc.native {
				if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte("42"), 0o600); err != nil {
					t.Fatal(err)
				}
				a.aspectLockProcessCreateTime = func(uint32) (int64, bool) { return 100, true }
				a.nativeAspectLocks = map[string]nativeAspectLock{key: {pid: 42, createdAt: 100}}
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
					pending = nil
				}
				if got := vmstart.ReadVMDisplay(dir).LockAspectRatio; got != enabled || !slices.Equal(a.pendingChanges[key], pending) {
					t.Fatalf("stored aspect lock = %t, pending = %v, want %t and %v", got, a.pendingChanges[key], enabled, pending)
				}
			}
			if got := fixture().Commands; len(got) != 0 {
				t.Fatalf("client setting went to reims-ctl: %v", got)
			}
		})
	}
}
