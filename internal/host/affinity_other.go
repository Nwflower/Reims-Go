//go:build !windows && !linux

package host

import (
	"fmt"
	"runtime"
)

func SetProcessAffinityMask(pid uint32, mask uint64) error {
	return fmt.Errorf("process CPU affinity is only supported on Windows and Linux (current OS: %s)", runtime.GOOS)
}

func GetProcessAffinityMask(pid uint32) (uint64, uint64, error) {
	return 0, 0, fmt.Errorf("process CPU affinity is only supported on Windows and Linux (current OS: %s)", runtime.GOOS)
}

func DisableProcessPowerThrottling(pid uint32) error {
	return fmt.Errorf("process power throttling control is only supported on Windows and Linux (current OS: %s)", runtime.GOOS)
}

func SampleProcessStats(pid int) (ProcessSample, error) {
	return ProcessSample{}, fmt.Errorf("process stats sampling is only supported on Windows and Linux")
}
