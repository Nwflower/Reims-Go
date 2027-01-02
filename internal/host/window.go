package host

import "github.com/Nwflower/reims-go/internal/host/window"

type WindowRect = window.WindowRect
type DisplayWindowFilter = window.DisplayWindowFilter

var ErrDisplayWindowNotFound = window.ErrDisplayWindowNotFound

func ProcessCreateTime(pid uint32) (int64, bool) { return window.ProcessCreateTime(pid) }
func FocusProcessTreeWindow(pids []uint32) bool  { return window.FocusProcessTreeWindow(pids) }
func FindProcessDisplayWindow(pids []uint32, filter DisplayWindowFilter) uintptr {
	return window.FindProcessDisplayWindow(pids, filter)
}
func IsWindowBorderlessFullscreen(hwnd uintptr) bool {
	return window.IsWindowBorderlessFullscreen(hwnd)
}
