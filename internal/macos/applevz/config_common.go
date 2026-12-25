package applevz

import (
	"fmt"
	"regexp"
)

const (
	minCPUs      = 2
	maxCPUs      = 64
	minMemoryMiB = 4096
	maxMemoryMiB = 1024 * 1024
	minDiskGiB   = 64
	maxDiskGiB   = 16 * 1024
)

var vmNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$`)

func validName(name string) bool { return vmNamePattern.MatchString(name) }

// vmConfig is the on-disk contract with the native runner. The restore path is
// passed to the installer only and is not saved once provisioning begins.
type vmConfig struct {
	Name      string `json:"name"`
	CPUs      int    `json:"cpu_count"`
	MemoryMiB int    `json:"memory_mib"`
	DiskGiB   int    `json:"disk_gib"`
}

func formatMemory(mib int) string {
	if mib%1024 == 0 {
		return fmt.Sprintf("%dG", mib/1024)
	}
	return fmt.Sprintf("%dM", mib)
}
