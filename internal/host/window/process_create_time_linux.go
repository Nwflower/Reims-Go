//go:build linux

package window

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// ProcessCreateTime returns the process start time in clock ticks since boot.
// Callers compare the value for identity; it is not a Windows FILETIME.
func ProcessCreateTime(pid uint32) (int64, bool) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, false
	}
	start, ok := parseProcStartTime(string(raw))
	if !ok {
		return 0, false
	}
	return start, true
}

func parseProcStartTime(stat string) (int64, bool) {
	end := strings.LastIndex(stat, ")")
	if end < 0 || end+2 >= len(stat) {
		return 0, false
	}
	fields := strings.Fields(stat[end+2:])
	// After the command, fields[0] is state (field 3). starttime is field 22.
	const startTimeIndex = 19
	if len(fields) <= startTimeIndex {
		return 0, false
	}
	start, err := strconv.ParseInt(fields[startTimeIndex], 10, 64)
	if err != nil || start <= 0 {
		return 0, false
	}
	return start, true
}
