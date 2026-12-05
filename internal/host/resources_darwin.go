package host

import (
	"errors"
	"math"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func inspectPlatformResources(report *Report) {
	if cores, err := unix.SysctlUint32("hw.physicalcpu"); err == nil {
		report.PhysicalCores = int(cores)
	}
	if memory, err := unix.SysctlUint64("hw.memsize"); err == nil && memory > 0 {
		const gib = 1 << 30
		report.TotalRAMGB = float64(memory) / gib
		if used, ok := darwinUsedMemory(memory); ok {
			report.AvailRAMGB = float64(memory-used) / gib
			report.MemoryLoadPct = int(math.Round(float64(used) / float64(memory) * 100))
			report.MemoryUsageKnown = true
		}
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
