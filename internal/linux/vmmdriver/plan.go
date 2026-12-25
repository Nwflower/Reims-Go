package vmmdriver

import (
	"context"
	"fmt"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// CreatePlan returns deterministic, read-only creation defaults for reims-vmm,
// consuming the host WHPX facility state (D6) without mutating disk or spawning
// any subprocesses.
func (d *Driver) CreatePlan(_ context.Context, in driver.CreatePlanInput) (driver.CreatePlanSpec, error) {
	sourceMode := strings.ToLower(strings.TrimSpace(in.SourceMode))
	if sourceMode == "" {
		sourceMode = "linux-direct"
	}
	switch sourceMode {
	case "linux-direct", "cloud-image":
	default:
		return driver.CreatePlanSpec{}, fmt.Errorf("unsupported reims-vmm source mode %q (expected linux-direct or cloud-image)", in.SourceMode)
	}

	hostReady, reason := evaluateWHPXReadiness(in.Host, d.opts.Launcher != nil)

	distroSlug := strings.ToLower(strings.TrimSpace(in.Distro))
	if distroSlug == "" {
		distroSlug = "ubuntu"
	}

	cpus := defaultCPUs
	if in.Host.LogicalCPUs >= 8 {
		cpus = 4
	} else if in.Host.LogicalCPUs > 0 && in.Host.LogicalCPUs < cpus {
		cpus = in.Host.LogicalCPUs
	}

	memMiB := 2048
	if in.Host.TotalRAMGB > 0 {
		recGB := int(host.RecommendedMemoryGB(in.Host))
		if recGB > 0 && recGB*1024 < memMiB {
			memMiB = max(recGB*1024, defaultMemoryMiB)
		}
	}

	return driver.CreatePlanSpec{
		SourceMode:           sourceMode,
		SupportedSourceModes: []string{"linux-direct", "cloud-image"},
		RecommendedName:      recommendUniqueName("linux-"+distroSlug, in.ExistingNames),
		CPUs:                 cpus,
		Memory:               formatMemory(memMiB),
		DiskSize:             "32G",
		DiskController:       "virtio-blk",
		NetworkMode:          "user",
		Network:              true,
		HostReady:            hostReady,
		HostReadinessReason:  reason,
		Options: map[string]any{
			"distro":      distroSlug,
			"cpus":        cpus,
			"memory_mib":  memMiB,
			"net_enabled": true,
			"ssh_port":    defaultSSHPort,
		},
	}, nil
}

func evaluateWHPXReadiness(rep host.Report, hasMockLauncher bool) (bool, string) {
	switch rep.WHPX {
	case host.WHPXReady:
		return true, ""
	case "":
		if hasMockLauncher {
			return true, ""
		}
		return false, "Windows Hypervisor Platform (WHPX) status is unavailable"
	default:
		return false, fmt.Sprintf("Windows Hypervisor Platform (WHPX) is not ready (state: %s)", rep.WHPX)
	}
}

func (d *Driver) CreateSchema() *plugin.SettingsSchema {
	minCPU := float64(minCPUs)
	maxCPU := float64(maxCPUs)
	minMem := float64(minMemoryMiB)
	maxMem := float64(maxMemoryMiB)
	minPort := 1.0
	maxPort := 65535.0
	return &plugin.SettingsSchema{
		Title: plugin.LocalizedText{ZhCN: "创建 Linux 虚拟机 (reims-vmm)", EnUS: "Create Linux VM (reims-vmm)"},
		Scope: "vm",
		Order: []string{
			"kernel", "initrd", "cmdline", "disk", "cpus", "memory_mib",
			"distro", "net_enabled", "ssh_port", "ssh_user",
			"cloud_init_user_data", "cloud_init_meta_data",
		},
		Properties: map[string]plugin.SettingProperty{
			"kernel": {
				Type:        "string",
				Title:       plugin.LocalizedText{ZhCN: "Linux 内核文件", EnUS: "Linux Kernel"},
				Description: plugin.LocalizedText{ZhCN: "直接引导的官方 Linux 内核路径（vmlinuz / linux）", EnUS: "Path to an official Linux kernel image (vmlinuz / linux)"},
				Required:    true,
				Scope:       "vm",
			},
			"initrd": {
				Type:        "string",
				Title:       plugin.LocalizedText{ZhCN: "初始内存盘 (initrd)", EnUS: "Initial Ramdisk (initrd)"},
				Description: plugin.LocalizedText{ZhCN: "可选的 initrd / initramfs 文件路径", EnUS: "Optional path to initrd / initramfs archive"},
				Scope:       "vm",
			},
			"cmdline": {
				Type:        "string",
				Title:       plugin.LocalizedText{ZhCN: "内核启动参数", EnUS: "Kernel Command Line"},
				Description: plugin.LocalizedText{ZhCN: "传递给 Linux 内核的引导参数", EnUS: "Kernel boot command-line arguments"},
				Default:     "console=ttyS0 root=/dev/vda1 rw",
				Scope:       "vm",
			},
			"disk": {
				Type:        "string",
				FilePattern: "*.raw;*.img;*.qcow2",
				Title:       plugin.LocalizedText{ZhCN: "系统磁盘镜像", EnUS: "Disk Image"},
				Description: plugin.LocalizedText{ZhCN: "RAW 磁盘镜像路径（可选自动转换只读 QCOW2）", EnUS: "Path to RAW disk image (or read-only QCOW2 with local conversion)"},
				Scope:       "vm",
			},
			"cpus": {
				Type:    "integer",
				Title:   plugin.LocalizedText{ZhCN: "处理器核心数", EnUS: "vCPUs"},
				Default: defaultCPUs,
				Minimum: &minCPU,
				Maximum: &maxCPU,
				Scope:   "vm",
			},
			"memory_mib": {
				Type:    "integer",
				Title:   plugin.LocalizedText{ZhCN: "内存 (MiB)", EnUS: "Memory (MiB)"},
				Default: defaultMemoryMiB,
				Minimum: &minMem,
				Maximum: &maxMem,
				Scope:   "vm",
			},
			"distro": {
				Type:    "string",
				Title:   plugin.LocalizedText{ZhCN: "发行版", EnUS: "Distribution"},
				Default: "ubuntu",
				Enum:    []string{"ubuntu", "debian", "alpine", "fedora", "custom"},
				EnumLabels: []plugin.LocalizedText{
					{ZhCN: "Ubuntu", EnUS: "Ubuntu"},
					{ZhCN: "Debian", EnUS: "Debian"},
					{ZhCN: "Alpine Linux", EnUS: "Alpine Linux"},
					{ZhCN: "Fedora", EnUS: "Fedora"},
					{ZhCN: "自定义 Linux", EnUS: "Custom Linux"},
				},
				Scope: "vm",
			},
			"net_enabled": {
				Type:    "boolean",
				Title:   plugin.LocalizedText{ZhCN: "启用网络", EnUS: "Enable Network"},
				Default: true,
				Scope:   "vm",
			},
			"ssh_port": {
				Type:    "integer",
				Title:   plugin.LocalizedText{ZhCN: "客体 SSH 端口", EnUS: "Guest SSH Port"},
				Default: defaultSSHPort,
				Minimum: &minPort,
				Maximum: &maxPort,
				Scope:   "vm",
			},
			"ssh_user": {
				Type:  "string",
				Title: plugin.LocalizedText{ZhCN: "默认 SSH 用户名", EnUS: "Default SSH User"},
				Scope: "vm",
			},
			"cloud_init_user_data": {
				Type:  "string",
				Title: plugin.LocalizedText{ZhCN: "Cloud-Init user-data 路径", EnUS: "Cloud-Init user-data Path"},
				Scope: "vm",
			},
			"cloud_init_meta_data": {
				Type:  "string",
				Title: plugin.LocalizedText{ZhCN: "Cloud-Init meta-data 路径", EnUS: "Cloud-Init meta-data Path"},
				Scope: "vm",
			},
		},
	}
}

func (d *Driver) SettingsSchema() *plugin.SettingsSchema {
	minCPU := float64(minCPUs)
	maxCPU := float64(maxCPUs)
	minMem := float64(minMemoryMiB)
	maxMem := float64(maxMemoryMiB)
	minPort := 1.0
	maxPort := 65535.0
	return &plugin.SettingsSchema{
		Title: plugin.LocalizedText{ZhCN: "Linux 虚拟机设置", EnUS: "Linux VM Settings"},
		Scope: "vm",
		Order: []string{"cpus", "memory_mib", "cmdline", "net_enabled", "ssh_port", "ssh_user", "distro"},
		Properties: map[string]plugin.SettingProperty{
			"cpus": {
				Type:    "integer",
				Title:   plugin.LocalizedText{ZhCN: "处理器核心数", EnUS: "vCPUs"},
				Minimum: &minCPU,
				Maximum: &maxCPU,
				Effect:  "next_start",
				Scope:   "vm",
			},
			"memory_mib": {
				Type:    "integer",
				Title:   plugin.LocalizedText{ZhCN: "内存 (MiB)", EnUS: "Memory (MiB)"},
				Minimum: &minMem,
				Maximum: &maxMem,
				Effect:  "next_start",
				Scope:   "vm",
			},
			"cmdline": {
				Type:   "string",
				Title:  plugin.LocalizedText{ZhCN: "内核启动参数", EnUS: "Kernel Command Line"},
				Effect: "next_start",
				Scope:  "vm",
			},
			"net_enabled": {
				Type:   "boolean",
				Title:  plugin.LocalizedText{ZhCN: "启用网络", EnUS: "Enable Network"},
				Effect: "next_start",
				Scope:  "vm",
			},
			"ssh_port": {
				Type:    "integer",
				Title:   plugin.LocalizedText{ZhCN: "客体 SSH 端口", EnUS: "Guest SSH Port"},
				Minimum: &minPort,
				Maximum: &maxPort,
				Effect:  "next_start",
				Scope:   "vm",
			},
			"ssh_user": {
				Type:   "string",
				Title:  plugin.LocalizedText{ZhCN: "默认 SSH 用户名", EnUS: "Default SSH User"},
				Effect: "immediate",
				Scope:  "vm",
			},
			"distro": {
				Type:   "string",
				Title:  plugin.LocalizedText{ZhCN: "发行版", EnUS: "Distribution"},
				Effect: "immediate",
				Scope:  "vm",
			},
		},
	}
}
