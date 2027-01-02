//go:build !windows

package budget

import (
	"os"
	"strconv"
	"strings"
)

// SampleHost reads Linux /proc/meminfo physical available and swap headroom in MiB.
func SampleHost() Sample {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return Sample{Known: false, Source: "unknown"}
	}
	var memAvailKB, swapFreeKB uint64
	var hasAvail bool
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemAvailable:":
			memAvailKB = v
			hasAvail = true
		case "SwapFree:":
			swapFreeKB = v
		}
	}
	if !hasAvail {
		return Sample{Known: false, Source: "unknown"}
	}
	physMiB := memAvailKB / 1024
	return Sample{
		Known:             true,
		Source:            "proc_meminfo",
		PhysAvailNowMiB:   physMiB,
		CommitFreeNowMiB:  physMiB + swapFreeKB/1024,
		PagefileGrowthMiB: 0,
	}
}
