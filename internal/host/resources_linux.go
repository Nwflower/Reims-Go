//go:build linux

package host

import (
	"bufio"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

func inspectPlatformResources(report *Report) {
	if cores := linuxPhysicalCores(); cores > 0 {
		report.PhysicalCores = cores
	} else if report.LogicalCPUs > 0 {
		report.PhysicalCores = report.LogicalCPUs
	}
	if total, avail, ok := linuxMemoryKB(); ok && total > 0 {
		const kibPerGiB = 1 << 20
		report.TotalRAMGB = float64(total) / kibPerGiB
		report.AvailRAMGB = float64(avail) / kibPerGiB
		used := total - avail
		if used < 0 {
			used = 0
		}
		report.MemoryLoadPct = int(math.Round(float64(used) / float64(total) * 100))
		report.MemoryUsageKnown = true
	}
	report.FreeDiskGB = linuxDataFreeGB(report.DataRoot, FreeGB)
	if report.LogicalCPUs == 0 {
		report.LogicalCPUs = runtime.NumCPU()
	}
}

func linuxDataFreeGB(path string, probe func(string) (float64, bool)) float64 {
	if strings.TrimSpace(path) == "" {
		path = "/"
	}
	for dir := filepath.Clean(path); ; dir = filepath.Dir(dir) {
		if free, ok := probe(dir); ok {
			return free
		}
		if filepath.Dir(dir) == dir {
			return 0
		}
	}
}

func linuxMemoryKB() (total, avail int64, ok bool) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	return parseLinuxMeminfo(f)
}

func parseLinuxMeminfo(r io.Reader) (total, avail int64, ok bool) {
	sc := bufio.NewScanner(r)
	var haveTotal, haveAvail bool
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		n, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSuffix(fields[0], ":") {
		case "MemTotal":
			total, haveTotal = n, true
		case "MemAvailable":
			avail, haveAvail = n, true
		}
	}
	if !haveTotal {
		return 0, 0, false
	}
	if !haveAvail {
		avail = 0
	}
	return total, avail, true
}

func linuxPhysicalCores() int {
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	return parseLinuxPhysicalCores(f)
}

func parseLinuxPhysicalCores(r io.Reader) int {
	sc := bufio.NewScanner(r)
	seen := map[string]bool{}
	phys, core := "", ""
	flush := func() {
		if phys == "" && core == "" {
			return
		}
		seen[phys+"/"+core] = true
		phys, core = "", ""
	}
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "physical id":
			phys = strings.TrimSpace(val)
		case "core id":
			core = strings.TrimSpace(val)
		}
	}
	flush()
	return len(seen)
}
