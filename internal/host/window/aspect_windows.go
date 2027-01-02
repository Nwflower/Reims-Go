package window

import "unsafe"

// TryLock serializes aspect correction with fullscreen and monitor changes.
func TryLock(hwnd uintptr) (func(), bool) { return fullscreenState.tryLock(hwnd) }

// AspectRects returns the client, window and work area for a resizable display.
// The caller holds the window lock while checking and applying the resize.
func AspectRects(hwnd uintptr, pid uint32, minW, minH int32) (client, window, work WindowRect, ok bool) {
	if !IsProcessDisplayWindow(hwnd, pid) {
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
	return client, window, WindowRect(monitor.Work), read != 0 && client.Right >= minW && client.Bottom >= minH
}
