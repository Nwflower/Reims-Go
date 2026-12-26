package androiddriver

import (
	"context"
	"fmt"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/linux/driverutil"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// CreatePlan returns deterministic, read-only creation defaults for Android on
// reims-vmm without mutating disk or spawning subprocesses.
func (d *Driver) CreatePlan(_ context.Context, in driver.CreatePlanInput) (driver.CreatePlanSpec, error) {
	sourceMode := strings.ToLower(strings.TrimSpace(in.SourceMode))
	if sourceMode == "" {
		sourceMode = "uefi-iso"
	}
	switch sourceMode {
	case "uefi-iso":
	default:
		return driver.CreatePlanSpec{}, fmt.Errorf("unsupported Android source mode %q (expected uefi-iso)", in.SourceMode)
	}

	hostReady, reason := driverutil.WHPXReadiness(in.Host, d.opts.Launcher != nil)
	distroSlug := strings.ToLower(strings.TrimSpace(in.Distro))
	if distroSlug == "" {
		distroSlug = "blissos"
	}

	cpus := defaultCPUs
	if in.Host.LogicalCPUs > 0 && in.Host.LogicalCPUs < cpus {
		cpus = in.Host.LogicalCPUs
	}
	memMiB := defaultMemoryMiB
	if in.Host.TotalRAMGB > 0 {
		recGB := int(host.RecommendedMemoryGB(in.Host))
		if recGB > 0 && recGB*1024 < memMiB {
			memMiB = max(recGB*1024, minMemoryMiB)
		}
	}

	return driver.CreatePlanSpec{
		SourceMode:           sourceMode,
		SupportedSourceModes: []string{"uefi-iso"},
		RecommendedName:      driverutil.UniqueName("android-"+distroSlug, in.ExistingNames),
		CPUs:                 cpus,
		Memory:               fmt.Sprintf("%dM", memMiB),
		DiskSize:             fmt.Sprintf("%dG", defaultDataDiskGB),
		DiskController:       "virtio-blk",
		NetworkMode:          "user",
		Network:              true,
		HostReady:            hostReady,
		HostReadinessReason:  reason,
		Options: map[string]any{
			"distro":         distroSlug,
			"cpus":           cpus,
			"memory_mib":     memMiB,
			"data_disk_gb":   defaultDataDiskGB,
			"window_enabled": true,
		},
	}, nil
}

func (d *Driver) CreateSchema() *plugin.SettingsSchema {

	minDisk := 0.0
	maxDisk := float64(maxDataDiskGB)
	return &plugin.SettingsSchema{
		Title: plugin.LocalizedText{ZhCN: "创建 Android 虚拟机 (reims-vmm)", EnUS: "Create Android VM (reims-vmm)"},
		Scope: "vm",
		Order: []string{"distro", "media_path", "cpus", "memory_mib", "data_disk_gb", "window_enabled", "firmware_code", "firmware_vars"},
		Properties: map[string]plugin.SettingProperty{
			"distro": {
				Type:    "string",
				Title:   plugin.LocalizedText{ZhCN: "Android 发行版", EnUS: "Android Distribution"},
				Default: "blissos",
				Scope:   "vm",
			},
			"media_path": {
				Type:        "string",
				FilePattern: "*.iso",
				Title:       plugin.LocalizedText{ZhCN: "官方 x86_64 Android ISO 镜像", EnUS: "Official x86_64 Android ISO Image"},
				Required:    true,
				Scope:       "vm",
			},
			"cpus":       driverutil.CPUProperty(minCPUs, maxCPUs, defaultCPUs),
			"memory_mib": driverutil.MemoryProperty(minMemoryMiB, maxMemoryMiB, defaultMemoryMiB),
			"data_disk_gb": {
				Type:    "integer",
				Title:   plugin.LocalizedText{ZhCN: "持久化数据盘 (GiB)", EnUS: "Persistent Data Disk (GiB)"},
				Default: defaultDataDiskGB,
				Minimum: &minDisk,
				Maximum: &maxDisk,
				Scope:   "vm",
			},
			"window_enabled": {
				Type:    "boolean",
				Title:   plugin.LocalizedText{ZhCN: "启动时打开显示窗口", EnUS: "Open Display Window on Start"},
				Default: true,
				Scope:   "vm",
			},
			"firmware_code": {
				Type:        "string",
				FilePattern: "*.fd;*.bin",
				Title:       plugin.LocalizedText{ZhCN: "UEFI 固件代码", EnUS: "UEFI Firmware Code"},
				Scope:       "vm",
			},
			"firmware_vars": {
				Type:        "string",
				FilePattern: "*.fd;*.bin",
				Title:       plugin.LocalizedText{ZhCN: "UEFI 变量模板", EnUS: "UEFI Firmware Vars"},
				Scope:       "vm",
			},
		},
	}
}

func (d *Driver) SettingsSchema() *plugin.SettingsSchema {

	return &plugin.SettingsSchema{
		Title: plugin.LocalizedText{ZhCN: "Android 虚拟机设置", EnUS: "Android VM Settings"},
		Scope: "vm",
		Order: []string{"cpus", "memory_mib", "window_enabled"},
		Properties: map[string]plugin.SettingProperty{
			"cpus":       driverutil.CPUProperty(minCPUs, maxCPUs, 0),
			"memory_mib": driverutil.MemoryProperty(minMemoryMiB, maxMemoryMiB, 0),
			"window_enabled": {
				Type:   "boolean",
				Title:  plugin.LocalizedText{ZhCN: "启动时打开显示窗口", EnUS: "Open Display Window on Start"},
				Effect: "next_start",
				Scope:  "vm",
			},
		},
	}
}
