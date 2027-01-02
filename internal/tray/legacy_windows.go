package tray

import (
	"context"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// LegacyTarget publishes an invisible top-level target for Wails v2's
// FindWindowW. The old desktop itself creates a message-only window.
// Never trust WM_COPYDATA for VM operations. Only request foreground focus.
func LegacyTarget(id string, focus chan<- struct{}) (func(), error) {
	class := windows.StringToUTF16Ptr(id + "-sic")
	title := windows.StringToUTF16Ptr(id + "-siw")
	if old, _, _ := procFindWindowExW.Call(^uintptr(2), 0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title))); old != 0 {
		return nil, windows.ERROR_ALREADY_EXISTS
	}
	ctx, stop := context.WithCancel(context.Background())
	ready := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)
		inst, _, _ := procGetModuleHandle.Call(0)
		wc := wndClassExW{CbSize: uint32(unsafe.Sizeof(wndClassExW{})), HInstance: inst, LpszClassName: class}
		wc.LpfnWndProc = windows.NewCallback(func(hwnd uintptr, msg uint32, w, l uintptr) uintptr {
			switch msg {
			case 0x004A: // WM_COPYDATA
				select {
				case focus <- struct{}{}:
				default:
				}
				return 1
			case wmClose:
				return 0
			}
			ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), w, l)
			return ret
		})
		if atom, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
			ready <- err
			return
		}
		defer user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(class)), inst)
		hwnd, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)), 0, 0, 0, 0, 0, 0, 0, inst, 0)
		if hwnd == 0 {
			ready <- err
			return
		}
		defer procDestroyWindow.Call(hwnd)
		wake := context.AfterFunc(ctx, func() { procPostMessageW.Call(hwnd, 0, 0, 0) })
		defer wake()
		ready <- nil
		var msg winMsg
		for ctx.Err() == nil {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(ret) <= 0 {
				return
			}
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}()
	closeTarget := func() { stop(); <-done }
	if err := <-ready; err != nil {
		closeTarget()
		return nil, err
	}
	return closeTarget, nil
}
