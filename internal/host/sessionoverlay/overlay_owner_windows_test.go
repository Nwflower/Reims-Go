//go:build windows

package sessionoverlay

import (
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// TestOverlayAppearsAboveLaterCreatedOwnerWindow reproduces the real startup
// race where StartAutoInstall opens the overlay with PID=0 before QEMU spawns
// its display window, then binds the live PID afterwards. The overlay must
// immediately move strictly above the newer owner window in Z-order rather
// than remaining hidden behind it.
func TestOverlayAppearsAboveLaterCreatedOwnerWindow(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	const (
		wsVisible  = 0x10000000
		gwHwndPrev = 3
	)
	procGetWindow := user32.NewProc("GetWindow")
	isAbove := func(top, bottom uintptr) bool {
		for cur, _, _ := procGetWindow.Call(bottom, gwHwndPrev); cur != 0; cur, _, _ = procGetWindow.Call(cur, gwHwndPrev) {
			if cur == top {
				return true
			}
		}
		return false
	}

	mgr := NewManager(Callbacks{})
	defer mgr.Close()

	vmKey := "builtin.guest.macos:late-owner-test"
	// Step 1: Create overlay while VM is still stopped (PID=0).
	mgr.Upsert(State{
		VMKey:       vmKey,
		PID:         0,
		Locale:      "zh-CN",
		Title:       "AI 正在操作",
		StepText:    "环境准备",
		StatusLine:  "画面已锁定防干扰",
		CanPause:    true,
		InputLocked: true,
		Dark:        true,
	})

	// Wait until overlay HWND exists on its UI thread (created BEFORE owner!).
	var ent *entry
	var hudHwnd uintptr
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mgr.mu.Lock()
		ent = mgr.items[vmKey]
		mgr.mu.Unlock()
		if ent != nil {
			ent.mu.Lock()
			hudHwnd = ent.hwnd
			ent.mu.Unlock()
			if hudHwnd != 0 {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if hudHwnd == 0 {
		t.Fatal("overlay HWND was not created")
	}

	// Step 2: Now create the VM owner window AFTER hudHwnd (so owner starts higher in Z-order).
	clsPtr, _ := syscall.UTF16PtrFromString("STATIC")
	offscreen := int32(-16000)
	owner, _, err := procCreateWindowExW.Call(
		wsExToolWin|wsExNoAct,
		uintptr(unsafe.Pointer(clsPtr)),
		0,
		wsPopup|wsVisible,
		uintptr(offscreen), uintptr(offscreen), 1280, 720,
		0, 0, 0, 0,
	)
	if owner == 0 {
		t.Fatalf("CreateWindowExW late owner failed: %v", err)
	}
	defer procDestroyWindow.Call(owner)

	// Step 3: Bind the live PID to the existing overlay.
	start := time.Now()
	mgr.Upsert(State{
		VMKey:       vmKey,
		PID:         uint32(os.Getpid()),
		Locale:      "zh-CN",
		Title:       "AI 正在操作",
		StepText:    "步骤 1 · 进入恢复环境",
		StatusLine:  "画面已锁定防干扰",
		CanPause:    true,
		InputLocked: true,
		Dark:        true,
	})

	deadline = time.Now().Add(2 * time.Second)
	attached := false
	var shieldHwnd uintptr
	for time.Now().Before(deadline) {
		vis, _, _ := procIsWindowVisible.Call(hudHwnd)
		own, _, _ := procGetWindowLongPtr.Call(hudHwnd, ^uintptr(7))
		hwndMapMu.RLock()
		for sh, se := range shieldToEnt {
			if se == ent {
				shieldHwnd = sh
				break
			}
		}
		hwndMapMu.RUnlock()
		if vis != 0 && own == owner && isAbove(hudHwnd, owner) && shieldHwnd != 0 {
			sVis, _, _ := procIsWindowVisible.Call(shieldHwnd)
			if sVis != 0 && isAbove(shieldHwnd, owner) && isAbove(hudHwnd, shieldHwnd) {
				attached = true
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !attached {
		vis, _, _ := procIsWindowVisible.Call(hudHwnd)
		own, _, _ := procGetWindowLongPtr.Call(hudHwnd, ^uintptr(7))
		t.Fatalf("late-attached overlay failed to appear above owner: vis=%d own=%#x wantOwner=%#x hudAboveOwner=%v shield=%#x shieldAboveOwner=%v hudAboveShield=%v",
			vis, own, owner, isAbove(hudHwnd, owner), shieldHwnd, isAbove(shieldHwnd, owner), isAbove(hudHwnd, shieldHwnd))
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("overlay took too long to appear above late owner: %v", elapsed)
	}

	// Simulate user bringing the VM window to the top of Z-order; HUD must remain above it.
	_, _, _ = procSetWindowPos.Call(owner, 0, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
	_, _, _ = procPostMessageW.Call(hudHwnd, wmOwnerEvent, 0, 0)
	recheck := time.Now().Add(time.Second)
	for time.Now().Before(recheck) && !isAbove(hudHwnd, owner) {
		time.Sleep(15 * time.Millisecond)
	}
	if !isAbove(hudHwnd, owner) {
		t.Fatal("overlay fell behind owner after owner moved to top of Z-order")
	}
}

func TestOverlaySwitchesWhenOwnerHiddenAndReplaced(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	const wsVisible = 0x10000000
	isAbove := func(top, bottom uintptr) bool {
		for cur, _, _ := procGetWindow.Call(bottom, gwHwndPrev); cur != 0; cur, _, _ = procGetWindow.Call(cur, gwHwndPrev) {
			if cur == top {
				return true
			}
		}
		return false
	}

	clsPtr, _ := syscall.UTF16PtrFromString("STATIC")
	offscreen := int32(-16000)
	owner1, _, err := procCreateWindowExW.Call(
		wsExToolWin|wsExNoAct,
		uintptr(unsafe.Pointer(clsPtr)),
		0,
		wsPopup|wsVisible,
		uintptr(offscreen), uintptr(offscreen), 640, 480,
		0, 0, 0, 0,
	)
	if owner1 == 0 {
		t.Fatalf("CreateWindowExW owner1 failed: %v", err)
	}
	defer procDestroyWindow.Call(owner1)

	mgr := NewManager(Callbacks{})
	defer mgr.Close()

	vmKey := "builtin.guest.macos:swap-owner-test"
	mgr.Upsert(State{
		VMKey:       vmKey,
		PID:         uint32(os.Getpid()),
		Locale:      "zh-CN",
		Title:       "AI 正在操作",
		StepText:    "步骤 1 · 进入恢复环境",
		CanPause:    true,
		InputLocked: false,
		Dark:        true,
	})

	var hudHwnd uintptr
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mgr.mu.Lock()
		ent := mgr.items[vmKey]
		mgr.mu.Unlock()
		if ent != nil {
			ent.mu.Lock()
			hudHwnd = ent.hwnd
			ent.mu.Unlock()
		}
		if hudHwnd != 0 {
			vis, _, _ := procIsWindowVisible.Call(hudHwnd)
			own, _, _ := procGetWindowLongPtr.Call(hudHwnd, ^uintptr(7))
			if vis != 0 && own == owner1 {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if hudHwnd == 0 {
		t.Fatal("overlay failed to attach to initial owner1")
	}

	// Hide owner1 (without destroying it) and show a replacement display window owner2.
	_, _, _ = procShowWindow.Call(owner1, swHide)
	owner2, _, err := procCreateWindowExW.Call(
		wsExToolWin|wsExNoAct,
		uintptr(unsafe.Pointer(clsPtr)),
		0,
		wsPopup|wsVisible,
		uintptr(offscreen), uintptr(offscreen), 1280, 720,
		0, 0, 0, 0,
	)
	if owner2 == 0 {
		t.Fatalf("CreateWindowExW owner2 failed: %v", err)
	}
	defer procDestroyWindow.Call(owner2)

	switched := false
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		vis, _, _ := procIsWindowVisible.Call(hudHwnd)
		own, _, _ := procGetWindowLongPtr.Call(hudHwnd, ^uintptr(7))
		if vis != 0 && own == owner2 && isAbove(hudHwnd, owner2) {
			switched = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !switched {
		vis, _, _ := procIsWindowVisible.Call(hudHwnd)
		own, _, _ := procGetWindowLongPtr.Call(hudHwnd, ^uintptr(7))
		t.Fatalf("overlay did not switch to replacement owner2: vis=%d own=%#x want=%#x above=%v", vis, own, owner2, isAbove(hudHwnd, owner2))
	}
}

func TestOverlayAppearsAboveTopmostOwner(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	const wsVisible = 0x10000000
	isAbove := func(top, bottom uintptr) bool {
		for cur, _, _ := procGetWindow.Call(bottom, gwHwndPrev); cur != 0; cur, _, _ = procGetWindow.Call(cur, gwHwndPrev) {
			if cur == top {
				return true
			}
		}
		return false
	}

	clsPtr, _ := syscall.UTF16PtrFromString("STATIC")
	offscreen := int32(-16000)
	owner, _, err := procCreateWindowExW.Call(
		wsExTopmost|wsExToolWin|wsExNoAct,
		uintptr(unsafe.Pointer(clsPtr)),
		0,
		wsPopup|wsVisible,
		uintptr(offscreen), uintptr(offscreen), 1280, 720,
		0, 0, 0, 0,
	)
	if owner == 0 {
		t.Fatalf("CreateWindowExW topmost owner failed: %v", err)
	}
	defer procDestroyWindow.Call(owner)

	mgr := NewManager(Callbacks{})
	defer mgr.Close()

	vmKey := "builtin.guest.macos:topmost-owner-test"
	mgr.Upsert(State{
		VMKey:       vmKey,
		PID:         uint32(os.Getpid()),
		Locale:      "zh-CN",
		Title:       "AI 正在操作",
		StepText:    "步骤 1 · 进入恢复环境",
		CanPause:    true,
		InputLocked: false,
		Dark:        true,
	})

	start := time.Now()
	var hudHwnd uintptr
	attached := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mgr.mu.Lock()
		ent := mgr.items[vmKey]
		mgr.mu.Unlock()
		if ent != nil {
			ent.mu.Lock()
			hudHwnd = ent.hwnd
			ent.mu.Unlock()
		}
		if hudHwnd != 0 {
			vis, _, _ := procIsWindowVisible.Call(hudHwnd)
			own, _, _ := procGetWindowLongPtr.Call(hudHwnd, ^uintptr(7))
			if vis != 0 && own == owner && isAbove(hudHwnd, owner) {
				attached = true
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !attached {
		t.Fatalf("overlay failed to appear above topmost owner: hud=%#x above=%v", hudHwnd, isAbove(hudHwnd, owner))
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("overlay took too long to appear above topmost owner: %v", elapsed)
	}
}
