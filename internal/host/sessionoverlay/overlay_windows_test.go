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

func TestWindowsOverlayOwnershipShieldPulseAndCallbacks(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	const (
		wsVisible  = 0x10000000
		gwHwndPrev = 3
	)
	procGetWindow := user32.NewProc("GetWindow")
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
		t.Fatalf("CreateWindowExW offscreen owner failed: %v", err)
	}
	defer procDestroyWindow.Call(owner)

	pausedCh := make(chan string, 1)
	resumedCh := make(chan string, 1)
	stoppedCh := make(chan string, 1)

	mgr := NewManager(Callbacks{
		OnPause:  func(vmKey string) { pausedCh <- vmKey },
		OnResume: func(vmKey string) { resumedCh <- vmKey },
		OnStop:   func(vmKey string) { stoppedCh <- vmKey },
	})
	defer mgr.Close()

	vmKey := "builtin.guest.macos:win-island-test"
	initSt := State{
		VMKey:         vmKey,
		PID:           uint32(os.Getpid()),
		Locale:        "zh-CN",
		Title:         "AI 正在操作",
		StepBadge:     "当前步骤",
		StepText:      "步骤 1 · 进入恢复环境",
		StatusLine:    "画面已锁定防干扰 · 正在安装",
		CanPause:      true,
		PauseLabel:    "暂停",
		ResumeLabel:   "继续",
		StopLabel:     "停止",
		CollapseLabel: "收起",
		InputLocked:   true,
		Dark:          true,
	}
	mgr.Upsert(initSt)

	// Wait until the overlay thread finds our offscreen owner window and shows HUD + shield.
	var ent *entry
	var hudHwnd, shieldHwnd uintptr
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mgr.mu.Lock()
		ent = mgr.items[vmKey]
		mgr.mu.Unlock()
		if ent != nil {
			ent.mu.Lock()
			hudHwnd = ent.hwnd
			ent.mu.Unlock()
		}
		if hudHwnd != 0 {
			vis, _, _ := procIsWindowVisible.Call(hudHwnd)
			if vis != 0 {
				// Find shield and verify owner attachment.
				own, _, _ := procGetWindowLongPtr.Call(hudHwnd, ^uintptr(7))
				if own == owner {
					hwndMapMu.RLock()
					for sh, se := range shieldToEnt {
						if se == ent {
							shieldHwnd = sh
							break
						}
					}
					hwndMapMu.RUnlock()
					if shieldHwnd != 0 {
						sVis, _, _ := procIsWindowVisible.Call(shieldHwnd)
						if sVis != 0 {
							break
						}
					}
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if hudHwnd == 0 || shieldHwnd == 0 {
		t.Fatalf("overlay failed to attach to offscreen owner: hud=%#x shield=%#x", hudHwnd, shieldHwnd)
	}

	// Verify shield sits strictly behind hudHwnd in Z-order.
	foundHudAboveShield := false
	for cur, _, _ := procGetWindow.Call(shieldHwnd, gwHwndPrev); cur != 0; cur, _, _ = procGetWindow.Call(cur, gwHwndPrev) {
		if cur == hudHwnd {
			foundHudAboveShield = true
			break
		}
	}
	if !foundHudAboveShield {
		t.Fatal("expected hudHwnd to be above shieldHwnd in Z-order")
	}

	// Simulate clicking the locked VM shield -> triggers wmLockedClick on hudHwnd.
	_, _, _ = procPostMessageW.Call(shieldHwnd, wmLButtonDown, 0, 0)
	time.Sleep(80 * time.Millisecond)

	// Island starts expanded by default — click the expanded Pause button directly.
	dpi := queryWindowDPI(owner)
	expLayout := computeIslandLayout(initSt, dpi, 1280, 110, 1, 1)
	pauseX := expLayout.PadX + (expLayout.ExpandedToggleBtn.Left+expLayout.ExpandedToggleBtn.Right)/2
	pauseY := expLayout.PadTop + (expLayout.ExpandedToggleBtn.Top+expLayout.ExpandedToggleBtn.Bottom)/2
	pauseLP := uintptr(uint32(pauseX)&0xFFFF | (uint32(pauseY)&0xFFFF)<<16)
	_, _, _ = procPostMessageW.Call(hudHwnd, wmLButtonDown, 0, pauseLP)
	_, _, _ = procPostMessageW.Call(hudHwnd, wmLButtonUp, 0, pauseLP)
	select {
	case got := <-pausedCh:
		if got != vmKey {
			t.Fatalf("OnPause vmKey = %q, want %q", got, vmKey)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnPause callback")
	}

	// Transition to paused (CanResume=true, InputLocked=false) and click Resume.
	mgr.Upsert(State{
		VMKey:         vmKey,
		PID:           uint32(os.Getpid()),
		Locale:        "zh-CN",
		Title:         "AI 已暂停",
		StepBadge:     "当前步骤",
		StepText:      "步骤 1 · 进入恢复环境",
		StatusLine:    "已暂停，等待手动继续",
		CanPause:      false,
		CanResume:     true,
		PauseLabel:    "暂停",
		ResumeLabel:   "继续",
		StopLabel:     "停止",
		CollapseLabel: "收起",
		InputLocked:   false,
		Dark:          true,
	})
	time.Sleep(80 * time.Millisecond)
	// Shield should be hidden once InputLocked becomes false.
	if sVis, _, _ := procIsWindowVisible.Call(shieldHwnd); sVis != 0 {
		t.Fatal("expected shieldHwnd to hide when InputLocked is false")
	}
	_, _, _ = procPostMessageW.Call(hudHwnd, wmLButtonDown, 0, pauseLP)
	_, _, _ = procPostMessageW.Call(hudHwnd, wmLButtonUp, 0, pauseLP)
	select {
	case got := <-resumedCh:
		if got != vmKey {
			t.Fatalf("OnResume vmKey = %q, want %q", got, vmKey)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnResume callback")
	}

	// Click Stop button.
	stopX := expLayout.PadX + (expLayout.ExpandedStopBtn.Left+expLayout.ExpandedStopBtn.Right)/2
	stopY := expLayout.PadTop + (expLayout.ExpandedStopBtn.Top+expLayout.ExpandedStopBtn.Bottom)/2
	stopLP := uintptr(uint32(stopX)&0xFFFF | (uint32(stopY)&0xFFFF)<<16)
	_, _, _ = procPostMessageW.Call(hudHwnd, wmLButtonDown, 0, stopLP)
	_, _, _ = procPostMessageW.Call(hudHwnd, wmLButtonUp, 0, stopLP)
	select {
	case got := <-stoppedCh:
		if got != vmKey {
			t.Fatalf("OnStop vmKey = %q, want %q", got, vmKey)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnStop callback")
	}

	// Confirm zero HWND leaks after Remove.
	mgr.Remove(vmKey)

	if ok, _, _ := procIsWindow.Call(hudHwnd); ok != 0 {
		t.Fatal("hudHwnd leaked after Remove")
	}
	if ok, _, _ := procIsWindow.Call(shieldHwnd); ok != 0 {
		t.Fatal("shieldHwnd leaked after Remove")
	}
}

func TestWindowsOverlayCompletedHidesShieldAndFiresOnDismiss(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	const wsVisible = 0x10000000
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
		t.Fatalf("CreateWindowExW owner failed: %v", err)
	}
	defer procDestroyWindow.Call(owner)

	dismissCh := make(chan string, 1)
	stopCh := make(chan string, 1)
	mgr := NewManager(Callbacks{
		OnDismiss: func(vmKey string) { dismissCh <- vmKey },
		OnStop:    func(vmKey string) { stopCh <- vmKey },
	})
	defer mgr.Close()

	vmKey := "builtin.guest.macos:completed-overlay-test"
	mgr.Upsert(State{
		VMKey:       vmKey,
		PID:         uint32(os.Getpid()),
		Locale:      "zh-CN",
		Title:       "AI 正在操作",
		StepText:    "步骤 3 · 等待系统安装",
		StatusLine:  "画面已锁定防干扰",
		CanPause:    true,
		InputLocked: true,
	})

	var ent *entry
	var hudHwnd, shieldHwnd uintptr
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mgr.mu.Lock()
		ent = mgr.items[vmKey]
		mgr.mu.Unlock()
		if ent != nil {
			ent.mu.Lock()
			hudHwnd = ent.hwnd
			ent.mu.Unlock()
		}
		if hudHwnd != 0 {
			if vis, _, _ := procIsWindowVisible.Call(hudHwnd); vis != 0 {
				hwndMapMu.RLock()
				for sh, se := range shieldToEnt {
					if se == ent {
						shieldHwnd = sh
						break
					}
				}
				hwndMapMu.RUnlock()
				if shieldHwnd != 0 {
					if sVis, _, _ := procIsWindowVisible.Call(shieldHwnd); sVis != 0 {
						break
					}
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if hudHwnd == 0 || shieldHwnd == 0 {
		t.Fatalf("overlay failed to attach before completion: hud=%#x shield=%#x", hudHwnd, shieldHwnd)
	}

	// Transition to Completed -> shield must immediately hide while HUD remains visible.
	doneSt := State{
		VMKey:       vmKey,
		PID:         uint32(os.Getpid()),
		Locale:      "zh-CN",
		Title:       "macOS 自动装机助手",
		StepText:    "已完成",
		StatusLine:  "已完成恢复模式安装并进入 macOS，画面输入已解锁",
		Completed:   true,
		CloseLabel:  "关闭",
		InputLocked: true, // Manager.Upsert must defensively force false when Completed=true
	}
	mgr.Upsert(doneSt)
	time.Sleep(80 * time.Millisecond)

	if sVis, _, _ := procIsWindowVisible.Call(shieldHwnd); sVis != 0 {
		t.Fatal("expected input shield to hide immediately when Completed=true")
	}
	if vis, _, _ := procIsWindowVisible.Call(hudHwnd); vis == 0 {
		t.Fatal("expected completed HUD overlay to stay visible until dismissed")
	}

	// Click the full-width Close button -> must fire OnDismiss, not OnStop.
	dpi := queryWindowDPI(owner)
	expLayout := computeIslandLayout(doneSt, dpi, 1280, 90, 1, 1)
	closeX := expLayout.PadX + (expLayout.ExpandedStopBtn.Left+expLayout.ExpandedStopBtn.Right)/2
	closeY := expLayout.PadTop + (expLayout.ExpandedStopBtn.Top+expLayout.ExpandedStopBtn.Bottom)/2
	closeLP := uintptr(uint32(closeX)&0xFFFF | (uint32(closeY)&0xFFFF)<<16)
	_, _, _ = procPostMessageW.Call(hudHwnd, wmLButtonDown, 0, closeLP)
	_, _, _ = procPostMessageW.Call(hudHwnd, wmLButtonUp, 0, closeLP)
	select {
	case got := <-dismissCh:
		if got != vmKey {
			t.Fatalf("OnDismiss vmKey = %q, want %q", got, vmKey)
		}
	case got := <-stopCh:
		t.Fatalf("unexpected OnStop(%q) on completed overlay close click", got)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnDismiss callback")
	}

	mgr.Remove(vmKey)
	if ok, _, _ := procIsWindow.Call(hudHwnd); ok != 0 {
		t.Fatal("hudHwnd leaked after Remove")
	}
	if ok, _, _ := procIsWindow.Call(shieldHwnd); ok != 0 {
		t.Fatal("shieldHwnd leaked after Remove")
	}
}

func TestUpsertRecreatesDeadOverlayEntry(t *testing.T) {
	mgr := NewManager(Callbacks{})
	defer mgr.Close()

	vmKey := "builtin.guest.macos:dead-entry"
	dead := &entry{mgr: mgr, state: State{VMKey: vmKey}, done: make(chan struct{})}
	close(dead.done)
	mgr.mu.Lock()
	mgr.items[vmKey] = dead
	mgr.mu.Unlock()

	mgr.Upsert(State{VMKey: vmKey, Title: "Recovered"})
	mgr.mu.Lock()
	cur := mgr.items[vmKey]
	mgr.mu.Unlock()
	if cur == nil || cur == dead {
		t.Fatal("expected Upsert to replace dead exited overlay entry")
	}
}
