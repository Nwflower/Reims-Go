//go:build !windows && !linux

package host

import (
	"context"
	"errors"
	"os"
)

func ProcessCreateTime(uint32) (int64, bool) { return 0, false }

// ErrOtherProcess: the PID now names a process other than the one expected.
var ErrOtherProcess = errors.New("pid belongs to another process")

// WaitProcessExit is not implemented off Windows and Linux; callers fall back to polling.
func WaitProcessExit(ctx context.Context, pid uint32, imageSuffix string) error {
	return errors.ErrUnsupported
}

// ProbeVulkanGPUs returns no adapters on hosts without a Vulkan probe.
func ProbeVulkanGPUs() []GPUInfo { return nil }

// ListDrives returns the home directory's volume on dev/preview hosts.
func ListDrives() []Drive {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	free, _ := FreeGB(home)
	return []Drive{{Root: home, FreeGB: free, System: true}}
}
