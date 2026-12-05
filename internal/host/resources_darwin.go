package host

import (
	"math"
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
	report.FreeDiskGB = darwinDataFreeGB(report.DataRoot, FreeGB)
}

func darwinDataFreeGB(path string, probe func(string) (float64, bool)) float64 {
	for dir := filepath.Clean(path); ; dir = filepath.Dir(dir) {
		if free, ok := probe(dir); ok {
			return free
		}
		if filepath.Dir(dir) == dir {
			return 0
		}
	}
}
