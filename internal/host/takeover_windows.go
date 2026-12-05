//go:build windows

package host

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	wmMouseMove    = 0x0200
	wmLButtonDown  = 0x0201
	wmRButtonDown  = 0x0204
	wmMButtonDown  = 0x0207
	wmXButtonDown  = 0x020B
	llkhfLowerInj  = 0x00000002
	llmhfLowerInj  = 0x00000002
)

type takeoverHookBinding struct {
	mon *TakeoverMonitor
}

var (
	procTakeoverGetClientRect      = user32.NewProc("GetClientRect")
	procTakeoverClientToScreen     = user32.NewProc("ClientToScreen")
	procTakeoverGetCurrentThreadID = kernel32.NewProc("GetCurrentThreadId")

	activeTakeoverBinding atomic.Pointer[takeoverHookBinding]
	takeoverKbdCBOnce     sync.Once
	takeoverKbdCB         uintptr
	takeoverMouseCBOnce   sync.Once
	takeoverMouseCB       uintptr
)

type takeoverRect struct {
	Left, Top, Right, Bottom int32
}

type takeoverKbdLLHookStruct struct {
	vkCode      uint32
	scanCode    uint32
	flags       uint32
	time        uint32
	dwExtraInfo uintptr
}

func getTakeoverKbdCallback() uintptr {
	takeoverKbdCBOnce.Do(func() {
		takeoverKbdCB = syscall.NewCallback(takeoverKbdLowLevelProc)
	})
	return takeoverKbdCB
}

func getTakeoverMouseCallback() uintptr {
	takeoverMouseCBOnce.Do(func() {
		takeoverMouseCB = syscall.NewCallback(takeoverMouseLowLevelProc)
	})
	return takeoverMouseCB
}

func takeoverKbdLowLevelProc(nCode int32, wParam uintptr, kb *takeoverKbdLLHookStruct) uintptr {
	if nCode == hcAction && kb != nil {
		if b := activeTakeoverBinding.Load(); b != nil && b.mon != nil {
			mon := b.mon
			if target, ok := mon.matchForegroundVM(); ok {
				if target.LockInput {
					if shouldSwallowLockedKey(wParam, kb.vkCode, kb.flags) {
						return 1
					}
				} else if (wParam == wmKeyDown || wParam == wmSysKeyDown) && (kb.flags&(llkhfInjected|llkhfLowerInj)) == 0 {
					mon.emit(target.VMKey, "keyboard")
				}
			}
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, uintptr(unsafe.Pointer(kb)))
	return r
}

func takeoverMouseLowLevelProc(nCode int32, wParam uintptr, ms *msLLHookStruct) uintptr {
	if nCode == hcAction && ms != nil {
		if (ms.flags&(llmhfInjected|llmhfLowerInj)) == 0 {
			if b := activeTakeoverBinding.Load(); b != nil && b.mon != nil {
				mon := b.mon
				if target, ok := mon.matchVMClientAtPoint(ms.pt); ok {
					if target.LockInput {
						if mon.handleLockedMouseEvent(wParam, ms.mouseData, true) {
							return 1
						}
					} else {
						mon.handleLockedMouseEvent(wParam, ms.mouseData, false)
						switch wParam {
						case wmLButtonDown, wmRButtonDown, wmMButtonDown, wmXButtonDown:
							mon.emit(target.VMKey, "mouse_click")
						case wmMouseWheel, wmMouseHWheel:
							mon.emit(target.VMKey, "mouse_wheel")
						case wmMouseMove:
							if mon.evalMouseMove(target.VMKey, ms.pt.X, ms.pt.Y, time.Now()) {
								mon.emit(target.VMKey, "mouse_move")
							}
						}
					}
				} else {
					mon.handleLockedMouseEvent(wParam, ms.mouseData, false)
					if wParam == wmMouseMove {
						mon.evalMouseMove("", 0, 0, time.Now())
					}
				}
			}
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, uintptr(unsafe.Pointer(ms)))
	return r
}

func (m *TakeoverMonitor) matchForegroundVM() (TakeoverTarget, bool) {
	targets := m.targets.Load()
	if targets == nil || len(*targets) == 0 {
		return TakeoverTarget{}, false
	}
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return TakeoverTarget{}, false
	}
	var pid uint32
	_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if target, ok := (*targets)[pid]; ok {
		return target, true
	}
	return TakeoverTarget{}, false
}

func (m *TakeoverMonitor) matchVMClientAtPoint(pt point) (TakeoverTarget, bool) {
	targets := m.targets.Load()
	if targets == nil || len(*targets) == 0 {
		return TakeoverTarget{}, false
	}
	var hwnd uintptr
	if unsafe.Sizeof(uintptr(0)) == 8 {
		packed := uintptr(uint32(pt.X)) | (uintptr(uint32(pt.Y)) << 32)
		hwnd, _, _ = procWindowFromPoint.Call(packed)
	}
	if hwnd == 0 {
		return TakeoverTarget{}, false
	}
	root := hwnd
	if r, _, _ := procGetAncestor.Call(hwnd, gaRoot); r != 0 {
		root = r
	}
	var pid uint32
	_, _, _ = procGetWindowThreadProcessId.Call(root, uintptr(unsafe.Pointer(&pid)))
	target, ok := (*targets)[pid]
	if !ok {
		return TakeoverTarget{}, false
	}
	var cr takeoverRect
	if okRect, _, _ := procTakeoverGetClientRect.Call(root, uintptr(unsafe.Pointer(&cr))); okRect == 0 {
		return TakeoverTarget{}, false
	}
	origin := point{X: cr.Left, Y: cr.Top}
	if okOrigin, _, _ := procTakeoverClientToScreen.Call(root, uintptr(unsafe.Pointer(&origin))); okOrigin == 0 {
		return TakeoverTarget{}, false
	}
	if pt.X < origin.X || pt.Y < origin.Y || pt.X >= origin.X+(cr.Right-cr.Left) || pt.Y >= origin.Y+(cr.Bottom-cr.Top) {
		return TakeoverTarget{}, false
	}
	return target, true
}

func (m *TakeoverMonitor) startPlatformHooks(onUnexpectedExit func()) (func(), error) {
	type startResult struct {
		tid uint32
		err error
	}
	done := make(chan struct{})
	ready := make(chan startResult, 1)
	var stopRequested atomic.Bool
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		rawTID, _, _ := procTakeoverGetCurrentThreadID.Call()
		tid := uint32(rawTID)
		// Force creation of this thread's message queue before signaling ready so
		// PostThreadMessageW(WM_QUIT) from stop() can never race ahead of GetMessageW.
		var msg struct {
			hwnd    uintptr
			message uint32
			wParam  uintptr
			lParam  uintptr
			time    uint32
			pt      point
			private uint32
		}
		_, _, _ = procPeekMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, pmNoRemove)

		binding := &takeoverHookBinding{mon: m}
		activeTakeoverBinding.Store(binding)
		defer func() {
			activeTakeoverBinding.CompareAndSwap(binding, nil)
		}()

		hMod, _, _ := procGetModuleHandleW.Call(0)
		hKbd, _, kbdErr := procSetWindowsHookExW.Call(whKeyboardLL, getTakeoverKbdCallback(), hMod, 0)
		hMouse, _, mouseErr := procSetWindowsHookExW.Call(whMouseLL, getTakeoverMouseCallback(), hMod, 0)
		if hKbd == 0 || hMouse == 0 {
			if hKbd != 0 {
				_, _, _ = procUnhookWindowsHookEx.Call(hKbd)
			}
			if hMouse != 0 {
				_, _, _ = procUnhookWindowsHookEx.Call(hMouse)
			}
			ready <- startResult{err: fmt.Errorf("install takeover hooks failed (kbd=%v, mouse=%v)", kbdErr, mouseErr)}
			return
		}
		defer func() {
			_, _, _ = procUnhookWindowsHookEx.Call(hKbd)
			_, _, _ = procUnhookWindowsHookEx.Call(hMouse)
		}()
		ready <- startResult{tid: tid}
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
		}
		if !stopRequested.Load() && onUnexpectedExit != nil {
			onUnexpectedExit()
		}
	}()
	res := <-ready
	if res.err != nil {
		<-done
		return nil, res.err
	}
	return func() {
		stopRequested.Store(true)
		if res.tid != 0 {
			_, _, _ = procPostThreadMessageW.Call(uintptr(res.tid), wmQuit, 0, 0)
		}
		<-done
	}, nil
}
