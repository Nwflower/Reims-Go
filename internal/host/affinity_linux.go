//go:build linux

package host

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const linuxClockTicks = 100 // USER_HZ on Linux

func linuxMaskToCPUSet(mask uint64) unix.CPUSet {
	var set unix.CPUSet
	set.Zero()
	for cpu := 0; cpu < 64; cpu++ {
		if mask&(uint64(1)<<uint(cpu)) != 0 {
			set.Set(cpu)
		}
	}
	return set
}

func linuxCPUSetToMask(set *unix.CPUSet) uint64 {
	var mask uint64
	for cpu := 0; cpu < 64; cpu++ {
		if set.IsSet(cpu) {
			mask |= uint64(1) << uint(cpu)
		}
	}
	return mask
}

// SetProcessAffinityMask pins a QEMU process to the selected logical CPUs via
// sched_setaffinity, replacing the Windows-only implementation.
func SetProcessAffinityMask(pid uint32, mask uint64) error {
	if mask == 0 {
		return fmt.Errorf("empty CPU affinity mask")
	}
	set := linuxMaskToCPUSet(mask)
	return unix.SchedSetaffinity(int(pid), &set)
}

// DisableProcessPowerThrottling is a no-op on Linux; the Linux scheduler does
// not expose the Windows power-throttling policy this setting controls.
func DisableProcessPowerThrottling(pid uint32) error { return nil }

// GetProcessAffinityMask returns the current and allowed masks. Linux reports
// the allowed mask through /proc/<pid>/status; when unavailable the current
// mask is used for both.
func GetProcessAffinityMask(pid uint32) (uint64, uint64, error) {
	var set unix.CPUSet
	if err := unix.SchedGetaffinity(int(pid), &set); err != nil {
		return 0, 0, err
	}
	current := linuxCPUSetToMask(&set)
	allowed := linuxAllowedCPUMask(int(pid))
	if allowed == 0 {
		allowed = current
	}
	return current, allowed, nil
}

func linuxAllowedCPUMask(pid int) uint64 {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "Cpus_allowed_list:") {
			continue
		}
		return parseCPUList(strings.TrimSpace(strings.TrimPrefix(line, "Cpus_allowed_list:")))
	}
	return 0
}

func parseCPUList(raw string) uint64 {
	var mask uint64
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if lo, hi, ok := strings.Cut(part, "-"); ok {
			start, e1 := strconv.Atoi(strings.TrimSpace(lo))
			end, e2 := strconv.Atoi(strings.TrimSpace(hi))
			if e1 != nil || e2 != nil || end < start {
				continue
			}
			for cpu := start; cpu <= end && cpu < 64; cpu++ {
				mask |= uint64(1) << uint(cpu)
			}
			continue
		}
		if cpu, err := strconv.Atoi(part); err == nil && cpu >= 0 && cpu < 64 {
			mask |= uint64(1) << uint(cpu)
		}
	}
	return mask
}

func linuxBootTime() int64 {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "btime ") {
			if v, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(sc.Text(), "btime ")), 10, 64); err == nil {
				return v
			}
		}
	}
	return 0
}

// SampleProcessStats reads CPU time and RSS from /proc, giving the VM stats
// panel real data on Linux instead of a Windows-only error.
func SampleProcessStats(pid int) (ProcessSample, error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ProcessSample{}, err
	}
	text := string(stat)
	closeIdx := strings.LastIndex(text, ")")
	if closeIdx < 0 || closeIdx+2 >= len(text) {
		return ProcessSample{}, fmt.Errorf("unexpected /proc stat format")
	}
	fields := strings.Fields(text[closeIdx+2:])
	// Fields after comm start at state (field 3): utime=field14→idx11,
	// stime=field15→idx12, starttime=field22→idx19.
	if len(fields) < 20 {
		return ProcessSample{}, fmt.Errorf("short /proc stat format")
	}
	utime, e1 := strconv.ParseInt(fields[11], 10, 64)
	stime, e2 := strconv.ParseInt(fields[12], 10, 64)
	startTicks, e3 := strconv.ParseInt(fields[19], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil {
		return ProcessSample{}, fmt.Errorf("invalid /proc stat numbers")
	}
	sample := ProcessSample{
		PID:         pid,
		CPUDuration: time.Duration(utime+stime) * time.Second / linuxClockTicks,
		SampledAt:   time.Now(),
	}
	if boot := linuxBootTime(); boot > 0 {
		sample.CreatedAt = time.Unix(boot+startTicks/linuxClockTicks, 0)
	}
	if statm, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid)); err == nil {
		parts := strings.Fields(string(statm))
		if len(parts) >= 2 {
			if pages, err := strconv.ParseUint(parts[1], 10, 64); err == nil {
				bytes := pages * uint64(os.Getpagesize())
				sample.WorkingSet = bytes
				sample.PrivateBytes = bytes
			}
		}
	}
	return sample, nil
}
