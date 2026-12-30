// Package vmmdriver implements the reims-vmm Linux guest driver contract
// (driver.Driver + driver.CreatePlanProvider + driver.LogDriver) using an
// isolated VM root, JSON configuration (reims-vmm.json), and the Control Plane
// v1 JSON-lines protocol over stdio (D3, D6, D7).
package vmmdriver

import (
	"fmt"
	"regexp"

	"github.com/Nwflower/reims-go/internal/linux/driverutil"
	"github.com/Nwflower/reims-go/internal/linux/vmmproto"
)

const (
	// DriverID is the canonical driver identifier for the reims-vmm Linux driver.
	DriverID = vmmproto.DriverID
	// VMRoot is the dedicated relative root under DataRoot for reims-vmm VMs
	// (strictly isolated from legacy macOS VM directories).
	VMRoot = "vms/linux-vmm"

	// ConfigSchemaVersion is the current schema version for reims-vmm.json.
	ConfigSchemaVersion = 1

	configFilename    = "reims-vmm.json"
	serialLogFilename = "serial.log"
	vmmLogFilename    = "vmm.log"

	defaultCPUs      = vmmproto.DefaultCPUs
	defaultMemoryMiB = vmmproto.DefaultMemoryMiB
	defaultSSHPort   = vmmproto.DefaultSSHPort
	minCPUs          = 1
	maxCPUs          = 8
	minMemoryMiB     = 128
	maxMemoryMiB     = 262144
)

var reVMName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type BootConfig = vmmproto.BootConfig
type DisplayConfig = vmmproto.DisplayConfig
type DiskConfig = vmmproto.DiskConfig
type CloudInitConfig = vmmproto.CloudInitConfig
type NetConfig = vmmproto.NetConfig
type VMConfig = vmmproto.VMConfig

func BuildBootArgs(cfg VMConfig, serialLogPath string) []string {
	return vmmproto.BuildBootArgs(cfg, serialLogPath)
}

func isPathWithinRoot(path, root string) bool { return driverutil.WithinRoot(path, root) }

func formatMemory(mib int) string {
	if mib <= 0 {
		return ""
	}
	if mib%1024 == 0 {
		return fmt.Sprintf("%dG", mib/1024)
	}
	return fmt.Sprintf("%dM", mib)
}
