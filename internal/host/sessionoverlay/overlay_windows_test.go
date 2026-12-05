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

func TestRenderIslandFramePremultipliedAlphaAndContent(t *testing.T) {
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		t.Fatal("GetDC(0) returned 0")
	}
	defer procReleaseDC.Call(0, screenDC)

	var dw dwriteEngine
	defer dw.release()
	var canvas, scratch dibSurface
	defer canvas.release()
	defer scratch.release()

	st := State{
		VMKey:         "builtin.guest.macos:render-test",
		Locale:        "zh-CN",
		Title:         "AI 正在操作（安装器已授权）",
		StepBadge:     "当前步骤",
		StepText:      "步骤 2 · 磁盘工具抹盘",
		StatusLine:    "画面已锁定防干扰 · 正在抹掉目标磁盘并准备恢复环境，稍候自动继续",
		CanPause:      true,
		PauseLabel:    "暂停",
		ResumeLabel:   "继续",
		StopLabel:     "停止",
		CollapseLabel: "收起",
		InputLocked:   true,
		Dark:          true,
	}

	for _, tc := range []struct {
		name      string
		dpi       int32
		morph     float64
		pulse     float64
		paused    bool
		completed bool
	}{
		{"compact-96dpi", 96, 0, 0, false, false},
		{"mid-morph-96dpi", 96, 0.5, 0, false, false},
		{"expanded-96dpi", 96, 1, 0, false, false},
		{"expanded-96dpi-pulse", 96, 1, 0.8, false, false},
		{"expanded-144dpi-paused", 144, 1, 0, true, false},
		{"compact-96dpi-completed", 96, 0, 0, false, true},
		{"expanded-96dpi-completed", 96, 1, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cur := st
			if tc.paused {
				cur.CanPause = false
				cur.CanResume = true
				cur.InputLocked = false
			}
			if tc.completed {
				cur.Title = "macOS 自动装机助手"
				cur.StepText = "已完成"
				cur.StatusLine = "已完成恢复模式安装并进入 macOS，画面输入已解锁"
				cur.Completed = true
				cur.CanPause = false
				cur.CanResume = false
				cur.InputLocked = false
				cur.CloseLabel = "关闭"
			}
			fonts := getIslandFonts(tc.dpi, scriptForLocale(cur.Locale))
			titleW := measureLineWidthDC(screenDC, fonts.compactTitle, cur.Title)
			lines := wrapStatusLines(screenDC, fonts.status, cur.StatusLine, scaleDP(tc.dpi, 324), 2)
			layout := computeIslandLayout(cur, tc.dpi, 1280, titleW, max(1, len(lines)), tc.morph)

			ok := renderIslandFrame(&canvas, &scratch, screenDC, renderParams{
				state:       cur,
				layout:      layout,
				statusLines: lines,
				fonts:       fonts,
				dw:          &dw,
				hoverZone:   zoneToggle,
				breath:      0.7,
				pulse:       tc.pulse,
			})
			if !ok {
				t.Fatal("renderIslandFrame returned false")
			}
			if canvas.w != layout.CanvasW || canvas.h != layout.CanvasH {
				t.Fatalf("canvas size = %dx%d, want %dx%d", canvas.w, canvas.h, layout.CanvasW, layout.CanvasH)
			}

			// Verify premultiplied alpha invariant (B,G,R <= A) across every pixel.
			nonZeroAlpha := 0
			for i := 0; i < len(canvas.bits); i += 4 {
				b, g, r, a := canvas.bits[i], canvas.bits[i+1], canvas.bits[i+2], canvas.bits[i+3]
				if b > a || g > a || r > a {
					t.Fatalf("pixel %d violates premultiplied alpha: BGRA=(%d,%d,%d,%d)", i/4, b, g, r, a)
				}
				if a > 0 {
					nonZeroAlpha++
				}
			}
			if nonZeroAlpha < int(layout.PillW*layout.PillH/2) {
				t.Fatalf("too few visible pixels rendered: %d", nonZeroAlpha)
			}
			// Corner pixel of outer shadow gutter should be fully transparent.
			if canvas.bits[3] != 0 {
				t.Fatalf("top-left outer corner alpha = %d, want 0", canvas.bits[3])
			}
			// Interior surface must be 100% solid opaque light macOS card (no frosted glass translucency).
			bgX := int(layout.PadX + scaleDP(tc.dpi, 12))
			bgY := int(layout.PadTop + layout.PillH - scaleDP(tc.dpi, 5))
			off := (bgY*int(canvas.w) + bgX) * 4
			bgB, bgG, bgR, bgA := canvas.bits[off], canvas.bits[off+1], canvas.bits[off+2], canvas.bits[off+3]
			if bgA != 255 || bgR < 235 || bgG < 235 || bgB < 235 {
				t.Fatalf("solid light macOS interior BGRA=(%d,%d,%d,%d), want opaque light (>=235,235,235,255)", bgB, bgG, bgR, bgA)
			}
		})
	}
}

func TestWindowsOverlayOwnershipShieldPulseAndCallbacks(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	const (
		wsVisible = 0x10000000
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

func TestScriptForStateResolvesAutoAndMixedCJK(t *testing.T) {
	cases := []struct {
		name string
		st   State
		want scriptKind
	}{
		{
			name: "auto locale with Simplified Chinese step text",
			st:   State{Locale: "auto", Title: "AI 正在操作", StepText: "步骤 1 · 进入恢复环境"},
			want: scriptHans,
		},
		{
			name: "empty locale with Chinese text",
			st:   State{Locale: "", StatusLine: "画面已锁定防干扰"},
			want: scriptHans,
		},
		{
			name: "en-US locale displaying Chinese text avoids Latin CJK fallback",
			st:   State{Locale: "en-US", StepText: "步骤 2 · 磁盘工具抹盘"},
			want: scriptHans,
		},
		{
			name: "explicit Traditional Chinese locale preserved",
			st:   State{Locale: "zh-TW", StepText: "步驟 1 · 進入復原環境"},
			want: scriptHant,
		},
		{
			name: "auto locale with Japanese kana",
			st:   State{Locale: "auto", StepText: "ステップ 1 · リカバリ起動"},
			want: scriptJpan,
		},
		{
			name: "auto locale with Korean hangul",
			st:   State{Locale: "auto", StepText: "단계 1 · 복구 모드"},
			want: scriptKore,
		},
		{
			name: "pure English stays Latin",
			st:   State{Locale: "en-US", Title: "AI controlling VM", StepText: "Step 1 · Boot into Recovery", StopLabel: "Stop"},
			want: scriptLatn,
		},
	}
	for _, tc := range cases {
		if got := scriptForState(tc.st); got != tc.want {
			t.Errorf("%s: scriptForState(%+v) = %v, want %v", tc.name, tc.st, got, tc.want)
		}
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

func TestDWriteEngineRenderTextAndEndDraw(t *testing.T) {
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		t.Skip("no desktop DC available")
	}
	defer procReleaseDC.Call(0, screenDC)

	var dw dwriteEngine
	defer dw.release()
	if !dw.ensureInit() {
		t.Fatal("dwriteEngine.ensureInit() returned false; Direct2D/DirectWrite vtable init failed")
	}
	var canvas dibSurface
	defer canvas.release()
	if !canvas.ensure(screenDC, 240, 48) {
		t.Fatal("dibSurface.ensure failed")
	}
	canvas.clear()
	if !dw.beginSurface(&canvas) {
		t.Fatal("dwriteEngine.beginSurface failed (BindDC / BeginDraw)")
	}
	ok := dw.drawText(96, scriptHans, styleHero, "macOS 自动装机", rect2i{Left: 8, Top: 8, Right: 232, Bottom: 40}, dwAlignLeading, 1, rgba{29, 29, 31}, 1.0)
	endOK := dw.endSurface()
	if !ok || !endOK {
		t.Fatalf("dwrite draw/end failed: drawOK=%v endOK=%v", ok, endOK)
	}
	nonZero := 0
	for i := 3; i < len(canvas.bits); i += 4 {
		if canvas.bits[i] > 0 {
			nonZero++
		}
	}
	if nonZero < 40 {
		t.Fatalf("expected rendered text pixels with non-zero alpha, got %d", nonZero)
	}
}

func TestCachedBaseFrameMatchesFullRenderAcrossBreathLevels(t *testing.T) {
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		t.Skip("no desktop DC available")
	}
	defer procReleaseDC.Call(0, screenDC)

	st := State{
		VMKey:         "builtin.guest.macos:cache-test",
		Locale:        "zh-CN",
		Title:         "macOS 自动装机助手",
		StepBadge:     "当前步骤",
		StepText:      "步骤 2 · 安装系统",
		StatusLine:    "正在写入 macOS 系统文件",
		CanPause:      true,
		PauseLabel:    "暂停",
		StopLabel:     "停止",
		CollapseLabel: "收起",
		InputLocked:   true,
	}
	layout := computeIslandLayout(st, 96, 1280, 120, 1, 1)
	fonts := getIslandFonts(96, scriptForState(st))

	var dw dwriteEngine
	defer dw.release()
	var fullCanvas, cachedCanvas, scratch dibSurface
	var baseCache islandBaseCache
	defer fullCanvas.release()
	defer cachedCanvas.release()
	defer scratch.release()
	defer baseCache.release()

	for _, breath := range []float64{0.15, 0.85} {
		params := renderParams{
			state:       st,
			layout:      layout,
			statusLines: []string{st.StatusLine},
			fonts:       fonts,
			dw:          &dw,
			breath:      breath,
		}
		if !renderIslandFrame(&fullCanvas, &scratch, screenDC, params) {
			t.Fatalf("full render failed at breath=%v", breath)
		}
		cachedParams := params
		cachedParams.baseCache = &baseCache
		if !renderIslandFrame(&cachedCanvas, &scratch, screenDC, cachedParams) {
			t.Fatalf("cached render failed at breath=%v", breath)
		}
		if !baseCache.valid {
			t.Fatal("expected baseCache to remain valid")
		}
		if string(fullCanvas.bits) != string(cachedCanvas.bits) {
			t.Fatalf("cached render diverged from full render at breath=%v", breath)
		}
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
