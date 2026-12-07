//go:build windows

package host

import (
	"log"
	"maps"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const (
	aspectMoveSizeStart = 0x000A
	aspectMoveSizeEnd   = 0x000B
	swpNoActivate       = 0x0010
	swpAsyncWindowPos   = 0x4000
)

var (
	procSetWinEventHook   = user32.NewProc("SetWinEventHook")
	procUnhookWinEvent    = user32.NewProc("UnhookWinEvent")
	procIsZoomed          = user32.NewProc("IsZoomed")
	procIsWindowArranged  = user32.NewProc("IsWindowArranged")
	aspectArrangedPresent = sync.OnceValue(func() bool { return procIsWindowArranged.Find() == nil })
	aspectLockCallback    = sync.OnceValue(func() uintptr { return syscall.NewCallback(aspectWinEvent) })
	aspectLockHooks       sync.Map // WinEvent hook handle to *aspectLockHook
)

type aspectLockHook struct {
	service  *AspectLockService
	threadID uintptr
	done     chan struct{}
	drags    map[uintptr]aspectDrag
	resize   func(uintptr, WindowRect, uintptr) error
}

type aspectDrag struct {
	target         *AspectLockTarget
	client, window WindowRect
}

func startAspectLockHook(service *AspectLockService) *aspectLockHook {
	h := &aspectLockHook{service: service, done: make(chan struct{}), drags: make(map[uintptr]aspectDrag), resize: setWindowRect}
	ready := make(chan bool)
	go h.run(ready)
	if !<-ready {
		<-h.done
		return nil
	}
	return h
}

func (h *aspectLockHook) run(ready chan<- bool) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(h.done)
	h.threadID, _, _ = procGetCurrentThreadId.Call()
	var msg winMsg
	procPeekMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, pmNoRemove)
	hook, _, err := procSetWinEventHook.Call(aspectMoveSizeStart, aspectMoveSizeEnd, 0, aspectLockCallback(), 0, 0, 0)
	if hook == 0 {
		log.Printf("[host] aspect lock SetWinEventHook: %v", err)
		ready <- false
		return
	}
	aspectLockHooks.Store(hook, h)
	defer aspectLockHooks.Delete(hook)
	defer procUnhookWinEvent.Call(hook)
	ready <- true
	for {
		result, _, err := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(result) <= 0 {
			if int32(result) < 0 {
				log.Printf("[host] aspect lock GetMessageW: %v", err)
			}
			return
		}
		vcDispatchMsg.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (h *aspectLockHook) active() bool {
	select {
	case <-h.done:
		return false
	default:
		return true
	}
}

func (h *aspectLockHook) Close() {
	if h.active() {
		procPostThreadMessageW.Call(h.threadID, wmQuit, 0, 0)
	}
	<-h.done
}

func aspectWinEvent(hook, event, hwnd, object, child, _, _ uintptr) uintptr {
	// WinEventProc receives 32-bit DWORD/LONG arguments (idChild is on the x64 stack,
	// where the upper 32 bits can hold non-zero garbage when read as a 64-bit uintptr).
	if hwnd == 0 || int32(object) != 0 || int32(child) != 0 {
		return 0
	}
	if h, ok := aspectLockHooks.Load(hook); ok {
		h.(*aspectLockHook).handle(uintptr(uint32(event)), hwnd)
	}
	return 0
}

func (h *aspectLockHook) handle(event, hwnd uintptr) {
	pid := windowPID(hwnd)
	target := h.service.target(pid)
	before := h.drags[hwnd]
	delete(h.drags, hwnd)
	if target == nil || (event == aspectMoveSizeEnd && before.target != target) {
		return
	}
	unlock, locked := fullscreenState.tryLock(hwnd)
	if !locked {
		return
	}
	defer unlock()
	client, window, work, ok := aspectWindowRects(hwnd, pid)
	if !ok {
		return
	}
	if event == aspectMoveSizeStart {
		maps.DeleteFunc(h.drags, func(hwnd uintptr, drag aspectDrag) bool {
			return liveWindowPID(hwnd) != drag.target.PID || h.service.target(drag.target.PID) != drag.target
		})
		h.drags[hwnd] = aspectDrag{target: target, client: client, window: window}
		return
	}
	snapped, ok := ComputeAspectSnappedRect(before.client, client, before.window, window, work,
		target.RatioW, target.RatioH, aspectMinClientW, aspectMinClientH)
	if ok {
		if err := h.apply(hwnd, target, snapped); err != nil {
			log.Printf("[host] aspect lock: %v", err)
		}
	}
}

func (h *aspectLockHook) apply(hwnd uintptr, target *AspectLockTarget, rect WindowRect) error {
	h.service.applyMu.RLock()
	defer h.service.applyMu.RUnlock()
	if h.service.target(target.PID) != target {
		return nil
	}
	return h.resize(hwnd, rect, swpNoZOrder|swpNoActivate|swpAsyncWindowPos)
}

func aspectWindowRects(hwnd uintptr, pid uint32) (client, window, work WindowRect, ok bool) {
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		return
	}
	if zoomed, _, _ := procIsZoomed.Call(hwnd); zoomed != 0 {
		return
	}
	if aspectArrangedPresent() {
		if arranged, _, _ := procIsWindowArranged.Call(hwnd); arranged != 0 {
			return
		}
	}
	if !isProcessDisplayWindow(hwnd, pid) {
		return
	}
	style, err := getWindowLong(hwnd, gwlStyle)
	if err != nil {
		return
	}
	window, monitor, err := getFullscreenGeometry(hwnd, 0, false, savedWindowState{})
	if err != nil || isBorderlessFullscreenRect(style, window, WindowRect(monitor.Monitor)) {
		return
	}
	read, _, _ := procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&client)))
	return client, window, WindowRect(monitor.Work), read != 0 && client.Right >= aspectMinClientW && client.Bottom >= aspectMinClientH
}
