package host

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func inspectPlatformResources(report *Report) {
	if cores, err := unix.SysctlUint32("hw.physicalcpu"); err == nil {
		report.PhysicalCores = int(cores)
	}
	if memory, err := unix.SysctlUint64("hw.memsize"); err == nil {
		report.TotalRAMGB = float64(memory) / (1 << 30)
	}
	for dir := filepath.Clean(report.DataRoot); ; dir = filepath.Dir(dir) {
		if free, ok := FreeGB(dir); ok {
			report.FreeDiskGB = free
			break
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) || filepath.Dir(dir) == dir {
			break
		}
	}
}
