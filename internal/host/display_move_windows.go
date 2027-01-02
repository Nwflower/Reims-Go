//go:build windows

package host

import (
	"fmt"
	"strings"
	"syscall"

	"github.com/Nwflower/reims-go/internal/host/window"
)

func findDisplayMonitor(name string) (monitorInfoExW, error) {
	monitors, err := enumerateDisplayMonitors()
	if err != nil {
		return monitorInfoExW{}, fmt.Errorf("EnumDisplayMonitors: %w", err)
	}
	for _, monitor := range monitors {
		mi := monitor.info
		if name == "" && mi.Flags&monitorInfoPrimary != 0 ||
			name != "" && strings.EqualFold(name, syscall.UTF16ToString(mi.Device[:])) {
			return mi, nil
		}
	}
	return monitorInfoExW{}, fmt.Errorf("%w: %q", ErrDisplayNotFound, name)
}

// MoveProcessWindowToDisplay positions a VM display window in virtual-screen coordinates.
func MoveProcessWindowToDisplay(pid uint32, displayName string, borderless bool) (bool, error) {
	return MoveProcessTreeWindowToDisplay([]uint32{pid}, displayName, borderless)
}

// MoveProcessTreeWindowToDisplay positions the display window of a process
// tree (a launcher and the processes it started).
func MoveProcessTreeWindowToDisplay(pids []uint32, displayName string, borderless bool) (bool, error) {
	target, err := findDisplayMonitor(displayName)
	if err != nil {
		return false, err
	}
	return window.MoveToMonitor(pids, target, borderless)
}
