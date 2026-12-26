//go:build linux

package macosdriver

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// linuxGuestDetails reports whether dir holds a Linux guest created by the
// Linux port (linux-vm.json marker), together with its running state and QEMU
// PID. reims-ctl only knows its own macOS process bookkeeping, so the Linux VM
// process written by the port's QEMU start is what decides running vs stopped.
func linuxGuestDetails(dir string) (isLinux bool, state string, pid *int) {
	if _, err := os.Stat(filepath.Join(dir, "linux-vm.json")); err != nil {
		return false, "", nil
	}
	state = "stopped"
	raw, err := os.ReadFile(filepath.Join(dir, "qemu.pid"))
	if err != nil {
		return true, state, nil
	}
	value, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || value <= 0 {
		return true, state, nil
	}
	if err := syscall.Kill(value, 0); err != nil {
		return true, state, nil
	}
	return true, "running", &value
}
