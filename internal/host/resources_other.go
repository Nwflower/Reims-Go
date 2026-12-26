//go:build !windows && !darwin && !linux

package host

import (
	"bufio"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// inspectPlatformResources fills host facts from /proc and statfs on Linux.
func inspectPlatformResources(report *Report) {
	if physical, ok := linuxPhysicalCores(); ok {
		report.PhysicalCores = physical
	}
	if total, avail, ok := linuxMemoryGB(); ok {
		report.TotalRAMGB = total
		report.AvailRAMGB = avail
		report.MemoryUsageKnown = true
		if total > 0 {
			report.MemoryLoadPct = int((1 - avail/total) * 100)
			if report.MemoryLoadPct < 0 {
				report.MemoryLoadPct = 0
			}
			if report.MemoryLoadPct > 100 {
				report.MemoryLoadPct = 100
			}
		}
	}
	if report.TotalRAMGB > 0 {
		report.CommitAvailGB = report.AvailRAMGB
		report.CommitLimitGB = report.TotalRAMGB
	}
	report.FreeDiskGB = linuxDataFreeGB(report.DataRoot, FreeGB)
}

func linuxDataFreeGB(dataRoot string, freeFn func(string) (float64, bool)) float64 {
	if dataRoot == "" {
		return 0
	}
	dir := dataRoot
	for i := 0; i < 8; i++ {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			break
		}
		parent := strings.TrimSuffix(dir, "/")
		if parent == "" || parent == "/" {
			return 0
		}
		dir = parent
	}
	if free, ok := freeFn(dir); ok {
		return free
	}
	return 0
}

func linuxMemoryGB() (float64, float64, bool) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	var totalKB, availKB int64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			totalKB = kb
		case "MemAvailable:":
			availKB = kb
		}
	}
	if totalKB <= 0 {
		return 0, 0, false
	}
	if availKB <= 0 {
		availKB = totalKB
	}
	const gibKB = float64(1 << 20)
	return float64(totalKB) / gibKB, float64(availKB) / gibKB, true
}

func linuxPhysicalCores() (int, bool) {
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return 0, false
	}
	defer f.Close()
	seen := make(map[string]bool)
	physicalID, coreID := "", ""
	flush := func() {
		if coreID != "" {
			seen[physicalID+"/"+coreID] = true
		}
	}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		idx := strings.IndexByte(line, ':')
		if idx < 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		value := strings.TrimSpace(line[idx+1:])
		switch key {
		case "physical id":
			if coreID != "" {
				flush()
				coreID = ""
			}
			physicalID = value
		case "core id":
			coreID = value
		case "processor":
			if coreID != "" {
				flush()
				coreID = ""
			}
		}
	}
	flush()
	if len(seen) > 0 {
		return len(seen), true
	}
	return runtime.NumCPU(), true
}
