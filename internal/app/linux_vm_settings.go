package app

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

// Linux VM settings: the Linux port stores its VM configuration in
// linux-vm.json (plus a reims-ctl-compatible vm.toml for listing). These
// helpers let the shared VM settings bindings (ValidateSet / ApplyVMSettings)
// edit a Linux VM's vCPU count and memory allocation without going through
// reims-ctl, which only knows macOS guests.

const (
	linuxVMMaxCPUs   = 8
	linuxVMMinMemory = 512    // MiB
	linuxVMMaxMemory = 131072 // MiB (128 GiB)
)

func (a *App) linuxVMSettingsTarget(name string) (string, linuxVMConfig, bool) {
	vmDir, conf, err := a.loadLinuxVM(name)
	if err != nil {
		return "", conf, false
	}
	return vmDir, conf, true
}

// validateLinuxVMSet returns (issues, true) when opts.Name is a Linux VM.
func (a *App) validateLinuxVMSet(opts reims.SetOpts) ([]reims.ValidationIssue, bool) {
	if _, _, ok := a.linuxVMSettingsTarget(opts.Name); !ok {
		return nil, false
	}
	var issues []reims.ValidationIssue
	rep := host.Inspect(a.runtimeConfig().DataRoot)
	maxCPUs := linuxVMMaxCPUs
	if rep.LogicalCPUs > 0 && rep.LogicalCPUs < maxCPUs {
		maxCPUs = rep.LogicalCPUs
	}
	if opts.CPUs != 0 && (opts.CPUs < 1 || opts.CPUs > maxCPUs) {
		issues = append(issues, reims.ValidationIssue{
			Field:   "cpus",
			Code:    "invalid_cpus",
			Message: fmt.Sprintf("vCPU 数量需在 1 到 %d 之间", maxCPUs),
		})
	}
	if opts.Memory != "" {
		memGB, ok := reims.ParseSizeGB(opts.Memory)
		if !ok {
			issues = append(issues, reims.ValidationIssue{
				Field:   "memory",
				Code:    "invalid_memory",
				Message: "内存格式无效（例如 4G）",
			})
		} else {
			memMiB := int(math.Round(memGB * 1024))
			if memMiB < linuxVMMinMemory || memMiB > linuxVMMaxMemory {
				issues = append(issues, reims.ValidationIssue{
					Field:   "memory",
					Code:    "invalid_memory",
					Message: fmt.Sprintf("内存需在 %d MB 到 %d MB 之间", linuxVMMinMemory, linuxVMMaxMemory),
				})
			} else if rep.TotalRAMGB > 0 && float64(memMiB) > rep.TotalRAMGB*1024 {
				issues = append(issues, reims.ValidationIssue{
					Field:   "memory",
					Code:    "memory_exceeds_host",
					Message: fmt.Sprintf("内存不能超过宿主机总内存 %.0f GB", rep.TotalRAMGB),
				})
			}
		}
	}
	if opts.Resolution != "" && !validLinuxResolution(opts.Resolution) {
		issues = append(issues, reims.ValidationIssue{
			Field:   "resolution",
			Code:    "invalid_resolution",
			Message: "清晰度格式无效（例如 1280x720，范围 320x200 到 7680x4320）",
		})
	}
	if opts.Displays != 0 && (opts.Displays < 1 || opts.Displays > 4) {
		issues = append(issues, reims.ValidationIssue{
			Field:   "displays",
			Code:    "invalid_displays",
			Message: "显示器数量需在 1 到 4 之间",
		})
	}
	if cp := strings.ToLower(strings.TrimSpace(opts.CompatProfile)); cp != "" && cp != "standard" && cp != "winxp" {
		issues = append(issues, reims.ValidationIssue{
			Field:   "compat_profile",
			Code:    "invalid_compat_profile",
			Message: "硬件兼容档位不合法（仅支持 standard 或 winxp）",
		})
	}
	if g := strings.ToLower(strings.TrimSpace(opts.Graphics)); g != "" {
		switch g {
		case "reims-vgpu", "vgpu", "vga", "vmware-svga", "vmware", "svga", "qxl-vga", "qxl",
			"virtio-vga", "virtio", "cirrus-vga", "cirrus":
		default:
			issues = append(issues, reims.ValidationIssue{
				Field:   "graphics",
				Code:    "invalid_graphics",
				Message: "图形设备不合法（仅支持 Reims vGPU、标准 VGA、VMware SVGA、QXL、virtio-vga 或 Cirrus）",
			})
		}
	}
	if gpu := strings.TrimSpace(opts.GPU); gpu != "" && !strings.EqualFold(gpu, "auto") {
		if !strings.HasSuffix(strings.ToLower(gpu), ".json") {
			issues = append(issues, reims.ValidationIssue{
				Field:   "gpu",
				Code:    "invalid_gpu",
				Message: "显卡选择无效（应为 auto 或 Vulkan ICD 的 .json 路径）",
			})
		} else if st, err := os.Stat(gpu); err != nil || st.IsDir() {
			issues = append(issues, reims.ValidationIssue{
				Field:   "gpu",
				Code:    "invalid_gpu",
				Message: "找不到所选 Vulkan ICD 文件: " + gpu,
			})
		}
	}
	if c := strings.ToLower(strings.TrimSpace(opts.DiskCache)); c != "" {
		switch c {
		case "default", "none", "writeback", "unsafe":
		default:
			issues = append(issues, reims.ValidationIssue{
				Field:   "disk_cache",
				Code:    "invalid_disk_cache",
				Message: "磁盘缓存不合法（仅支持 default、none、writeback 或 unsafe）",
			})
		}
	}
	return issues, true
}

// applyLinuxVMSettings updates vCPU/memory for a Linux VM. It returns handled
// = false when opts.Name is not a Linux VM so the caller can fall back to the
// macOS flow.
func (a *App) applyLinuxVMSettings(opts reims.SetOpts) (handled bool, err error) {
	vmDir, conf, ok := a.linuxVMSettingsTarget(opts.Name)
	if !ok {
		return false, nil
	}
	if err := a.requireWritableDataRoot(); err != nil {
		return true, err
	}
	if issues, _ := a.validateLinuxVMSet(opts); len(issues) > 0 {
		return true, fmt.Errorf("%s", issues[0].Message)
	}
	changed := false
	if opts.CPUs != 0 && opts.CPUs != conf.CPUs {
		conf.CPUs = opts.CPUs
		changed = true
	}
	if opts.Memory != "" {
		memGB, ok := reims.ParseSizeGB(opts.Memory)
		if !ok {
			return true, fmt.Errorf("内存格式无效（例如 4G）")
		}
		memMiB := int(math.Round(memGB * 1024))
		if memMiB != conf.MemoryMiB {
			conf.MemoryMiB = memMiB
			changed = true
		}
	}
	if strings.TrimSpace(opts.Resolution) != "" {
		res := strings.TrimSpace(opts.Resolution)
		if conf.Resolution != res {
			conf.Resolution = res
			changed = true
		}
	}
	if opts.Displays != 0 && conf.Displays != opts.Displays {
		conf.Displays = opts.Displays
		changed = true
	}
	if ctrl := strings.ToLower(strings.TrimSpace(opts.DiskController)); ctrl != "" {
		if ctrl != "virtio" && ctrl != "ide" {
			return true, fmt.Errorf("磁盘控制器不合法: %s（仅支持 virtio 或 ide）", opts.DiskController)
		}
		if conf.DiskController != ctrl {
			conf.DiskController = ctrl
			changed = true
		}
	}
	if cp := strings.ToLower(strings.TrimSpace(opts.CompatProfile)); cp != "" {
		if cp != "standard" && cp != "winxp" {
			return true, fmt.Errorf("硬件兼容档位不合法: %s（仅支持 standard 或 winxp）", opts.CompatProfile)
		}
		if cp == "standard" {
			cp = ""
		}
		if conf.CompatProfile != cp {
			conf.CompatProfile = cp
			changed = true
		}
		if cp == "winxp" && conf.DiskController != "ide" {
			conf.DiskController = "ide"
			changed = true
		}
	}
	if g := strings.TrimSpace(opts.Graphics); g != "" {
		norm := linuxNormalizeGraphics(g)
		if conf.Graphics != norm {
			conf.Graphics = norm
			changed = true
		}
	}
	if gpu := strings.TrimSpace(opts.GPU); gpu != "" {
		if strings.EqualFold(gpu, "auto") {
			gpu = ""
		}
		if conf.GPU != gpu {
			conf.GPU = gpu
			changed = true
		}
	}
	if c := strings.TrimSpace(opts.DiskCache); c != "" {
		norm := linuxNormalizeDiskCache(c)
		if conf.DiskCache != norm {
			conf.DiskCache = norm
			changed = true
		}
	}
	if opts.Audio != nil && conf.Audio != *opts.Audio {
		conf.Audio = *opts.Audio
		changed = true
	}
	if opts.ExtraArgs != nil {
		extra := strings.TrimSpace(*opts.ExtraArgs)
		if conf.ExtraArgs != extra {
			conf.ExtraArgs = extra
			changed = true
		}
	}
	if opts.Network != nil {
		mode := "off"
		bridge := ""
		if *opts.Network {
			mode = "nat"
			if normalizeLinuxNetworkMode(conf.NetworkMode) == "bridge" {
				mode = "bridge"
				bridge = conf.Bridge
			}
		}
		if normalizeLinuxNetworkMode(conf.NetworkMode) != mode || conf.Bridge != bridge {
			conf.NetworkMode = mode
			conf.Bridge = bridge
			changed = true
		}
	}
	if !changed {
		return true, nil
	}
	if strings.TrimSpace(conf.Resolution) == "" {
		conf.Resolution = linuxDefaultResolution
	}
	if conf.Displays < 1 || conf.Displays > 4 {
		conf.Displays = 1
	}
	data, err := json.MarshalIndent(conf, "", "  ")
	if err != nil {
		return true, err
	}
	if err := os.WriteFile(filepath.Join(vmDir, "linux-vm.json"), data, 0o644); err != nil {
		return true, err
	}
	// Keep the reims-ctl descriptor in step (used by the main list / Show).
	_ = os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte(linuxVMTOML(opts.Name, conf.CPUs, conf.MemoryMiB, conf.Resolution)), 0o644)
	a.emitLog("linux-vm", fmt.Sprintf("Updated Linux VM %s: %d vCPU, %d MB RAM", opts.Name, conf.CPUs, conf.MemoryMiB))
	a.wakePoll()
	a.emitStateChanged()
	return true, nil
}
