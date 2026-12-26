package vm

import (
	"context"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
)

// QEMUImage is the executable reims-ctl reports as a running VM's PID.
const QEMUImage = "qemu-system-x86_64.exe"

// WatchExits waits on every running VM's QEMU process not yet watched and
// calls onExit the moment one exits, so a VM that stops by itself (macOS shut
// down, QEMU quit or crashed) shows as stopped at once instead of at the next
// steady poll. watched holds the PIDs being waited on; PIDs no longer running
// are dropped so a reused PID is watched again.
func WatchExits(ctx context.Context, vms []driver.VMListItem, watched map[int]bool, onExit func()) {
	running := make(map[int]bool, len(vms))
	for _, vm := range vms {
		pid := vm.RunningPID()
		if pid == 0 {
			continue
		}
		running[pid] = true
		if watched[pid] {
			continue
		}
		watched[pid] = true
		go func() {
			if err := host.WaitProcessExit(ctx, uint32(pid), QEMUImage); err == nil {
				onExit()
			}
		}()
	}
	for pid := range watched {
		if !running[pid] {
			delete(watched, pid)
		}
	}
}
