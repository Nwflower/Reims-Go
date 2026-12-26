// Package vmmdriver implements the reims-vmm Linux guest driver contract
// (driver.Driver + driver.CreatePlanProvider + driver.LogDriver) using an
// isolated VM root, JSON configuration (reims-vmm.json), and the Control Plane
// v1 JSON-lines protocol over stdio (D3, D6, D7).
package vmmdriver

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/internal/linux/driverutil"
)

const (
	// DriverID is the canonical driver identifier for the reims-vmm Linux driver.
	DriverID = "reims.driver.linux-vmm"
	// VMRoot is the dedicated relative root under DataRoot for reims-vmm VMs
	// (strictly isolated from legacy macOS VM directories).
	VMRoot = "vms/linux-vmm"

	// ConfigSchemaVersion is the current schema version for reims-vmm.json.
	ConfigSchemaVersion = 1

	configFilename    = "reims-vmm.json"
	serialLogFilename = "serial.log"
	vmmLogFilename    = "vmm.log"

	defaultCPUs      = 2
	defaultMemoryMiB = 1024
	defaultSSHPort   = 22
	minCPUs          = 1
	maxCPUs          = 8
	minMemoryMiB     = 128
	maxMemoryMiB     = 262144
)

var reVMName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// BootConfig defines direct Linux or UEFI firmware boot parameters for reims-vmm.
type BootConfig struct {
	Kernel       string `json:"kernel,omitempty"`
	Initrd       string `json:"initrd,omitempty"`
	Cmdline      string `json:"cmdline,omitempty"`
	FirmwareCode string `json:"firmware_code,omitempty"`
	FirmwareVars string `json:"firmware_vars,omitempty"`
}

// DisplayConfig controls virtio-gpu 2D scanout and optional native Win32 display window.
type DisplayConfig struct {
	Enabled bool `json:"enabled"`
	Width   int  `json:"width,omitempty"`
	Height  int  `json:"height,omitempty"`
	Window  bool `json:"window,omitempty"`
}

// DiskConfig describes one virtio-blk disk image attached to a reims-vmm VM.
type DiskConfig struct {
	Path     string `json:"path"`
	ReadOnly bool   `json:"readonly"`
}

// CloudInitConfig holds paths to cloud-init user-data and meta-data files.
type CloudInitConfig struct {
	UserData string `json:"user_data,omitempty"`
	MetaData string `json:"meta_data,omitempty"`
}

// NetConfig controls guest networking and forwarded SSH/ADB guest ports.
type NetConfig struct {
	Enabled bool `json:"enabled"`
	SSHPort int  `json:"ssh_port,omitempty"`
	ADBPort int  `json:"adb_port,omitempty"`
}

// VMConfig is the on-disk schema persisted in <vmDir>/reims-vmm.json (never vm.toml).
type VMConfig struct {
	Schema    int              `json:"schema"`
	Name      string           `json:"name,omitempty"`
	Distro    string           `json:"distro,omitempty"`
	Version   string           `json:"version,omitempty"`
	Arch      string           `json:"arch,omitempty"`
	SSHUser   string           `json:"ssh_user,omitempty"`
	CreatedAt string           `json:"created_at,omitempty"`
	CPUs      int              `json:"cpus"`
	MemoryMiB int              `json:"memory_mib"`
	Boot      BootConfig       `json:"boot"`
	Disks     []DiskConfig     `json:"disks,omitempty"`
	CloudInit *CloudInitConfig `json:"cloud_init,omitempty"`
	Net       NetConfig        `json:"net"`
	Display   *DisplayConfig   `json:"display,omitempty"`
}

// BuildBootArgs constructs the canonical reims-vmm.exe CLI argument vector for
// Control Plane v1 stdio supervision.
func BuildBootArgs(cfg VMConfig, serialLogPath string) []string {
	cpus := cfg.CPUs
	if cpus <= 0 {
		cpus = defaultCPUs
	}
	memMiB := cfg.MemoryMiB
	if memMiB <= 0 {
		memMiB = defaultMemoryMiB
	}

	args := []string{"boot"}
	if fwCode := strings.TrimSpace(cfg.Boot.FirmwareCode); fwCode != "" {
		args = append(args, "--firmware-code", fwCode)
		if fwVars := strings.TrimSpace(cfg.Boot.FirmwareVars); fwVars != "" {
			args = append(args, "--firmware-vars", fwVars)
		}
	} else {
		args = append(args, "--kernel", cfg.Boot.Kernel)
		if initrd := strings.TrimSpace(cfg.Boot.Initrd); initrd != "" {
			args = append(args, "--initrd", initrd)
		}
		if cmdline := strings.TrimSpace(cfg.Boot.Cmdline); cmdline != "" {
			args = append(args, "--cmdline", cmdline)
		}
	}
	args = append(args,
		"--cpus", strconv.Itoa(cpus),
		"--memory-mib", strconv.Itoa(memMiB),
	)
	for _, disk := range cfg.Disks {
		p := strings.TrimSpace(disk.Path)
		if p == "" {
			continue
		}
		if disk.ReadOnly {
			p += ",ro"
		}
		args = append(args, "--disk", p)
	}
	if cfg.Net.Enabled {
		args = append(args, "--net")
		if cfg.Net.SSHPort > 0 || cfg.Net.ADBPort <= 0 {
			sshPort := cfg.Net.SSHPort
			if sshPort <= 0 {
				sshPort = defaultSSHPort
			}
			args = append(args, "--port-forward", fmt.Sprintf("127.0.0.1:0:%d", sshPort))
		}
		if cfg.Net.ADBPort > 0 {
			args = append(args, "--port-forward", fmt.Sprintf("127.0.0.1:0:%d", cfg.Net.ADBPort))
		}
	}
	if cfg.Display != nil && cfg.Display.Enabled {
		if cfg.Display.Width > 0 && cfg.Display.Height > 0 {
			args = append(args, "--display", fmt.Sprintf("%dx%d", cfg.Display.Width, cfg.Display.Height))
		} else {
			args = append(args, "--gpu")
		}
		if cfg.Display.Window {
			args = append(args, "--window")
			if title := strings.TrimSpace(cfg.Name); title != "" {
				args = append(args, "--window-title", "Reims - "+title)
			}
		}
	}
	if cfg.CloudInit != nil {
		if ud := strings.TrimSpace(cfg.CloudInit.UserData); ud != "" {
			args = append(args, "--cloud-init-user-data", ud)
		}
		if md := strings.TrimSpace(cfg.CloudInit.MetaData); md != "" {
			args = append(args, "--cloud-init-meta-data", md)
		}
	}
	args = append(args,
		"--control", "stdio",
		"--serial-log", serialLogPath,
		"--non-interactive",
	)
	return args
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
