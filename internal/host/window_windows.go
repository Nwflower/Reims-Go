package host

import "github.com/Nwflower/reims-go/internal/host/window"

var (
	procIsWindowVisible  = user32.NewProc("IsWindowVisible")
	procGetWindow        = user32.NewProc("GetWindow")
	procGetWindowRect    = user32.NewProc("GetWindowRect")
	procGetClientRect    = user32.NewProc("GetClientRect")
	procGetDpiForWindow  = user32.NewProc("GetDpiForWindow")
	procSetWindowPos     = user32.NewProc("SetWindowPos")
	procIsIconic         = user32.NewProc("IsIconic")
	procShowWindow       = user32.NewProc("ShowWindow")
	procSetForegroundWin = user32.NewProc("SetForegroundWindow")
)

const swpNoZOrder = 0x0004

func ForegroundPID() uint32 { return window.ForegroundPID() }

// ForegroundInPIDs reports whether the foreground window belongs to one of pids.
func ForegroundInPIDs(pids []uint32) bool {
	fg := ForegroundPID()
	if fg == 0 {
		return false
	}
	for _, pid := range pids {
		if pid == fg {
			return true
		}
	}
	return false
}

func windowPID(hwnd uintptr) uint32 { return window.PID(hwnd) }
func IsForegroundDisplayWindow(hwnd uintptr, pid uint32) bool {
	return window.IsForegroundDisplayWindow(hwnd, pid)
}

// ProcessDisplayWindow finds the VM's display window, preferring the foreground display.
func ProcessDisplayWindow(pid uint32) uintptr {
	return ProcessTreeDisplayWindow([]uint32{pid})
}

func ProcessTreeDisplayWindow(pids []uint32) uintptr { return window.ProcessTreeDisplayWindow(pids) }
func IsProcessTreeWindowFullscreen(pids []uint32) bool {
	return window.IsProcessTreeWindowFullscreen(pids)
}
func ToggleProcessTreeWindowFullscreen(pids []uint32) (bool, error) {
	return window.ToggleProcessTreeWindowFullscreen(pids)
}
func setWindowRect(hwnd uintptr, rect WindowRect, flags uintptr) error {
	return window.SetWindowRect(hwnd, rect, flags)
}
func isProcessDisplayWindow(hwnd uintptr, pid uint32) bool {
	return window.IsProcessDisplayWindow(hwnd, pid)
}
