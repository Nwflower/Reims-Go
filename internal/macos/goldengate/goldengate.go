package goldengate

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

const (
	DriverID       = driver.BuiltinGoldenGateDriverID
	RuntimeKind    = rt.GoldenGateKind
	goldenGateAPI  = "0.1.0"
	profileFile    = "goldengate.json"
	processFile    = "goldengate-process.json"
	staticCPUModel = "Haswell-noTSX,stepping=3,vendor=GenuineIntel,+ssse3,+sse4.2,+popcnt,+avx,+avx2,+aes,+xsave,+xsaveopt,-arat,-pcid,-tsc-deadline,enforce"
)

type GoldenGateDriver struct {
	config     func() config.Config
	images     driver.ConsoleFrameImages
	guestTools GuestToolsHooks
}

var (
	_ driver.Driver         = (*GoldenGateDriver)(nil)
	_ driver.LogDriver      = (*GoldenGateDriver)(nil)
	_ driver.DriverMetadata = (*GoldenGateDriver)(nil)
	_ driver.ActionDriver   = (*GoldenGateDriver)(nil)
)

func NewDriver(cfg func() config.Config, images ...driver.ConsoleFrameImages) *GoldenGateDriver {
	var img driver.ConsoleFrameImages
	if len(images) > 0 {
		img = images[0]
	}
	return &GoldenGateDriver{config: cfg, images: img}
}

func (d *GoldenGateDriver) InvokeAction(ctx context.Context, _ string, action string, params map[string]any) (any, error) {
	cfg := d.config()
	switch action {
	case "import_local_engine":
		srcDir, _ := params["dir"].(string)
		if strings.TrimSpace(srcDir) == "" {
			locals := DetectLocalEngines()
			if len(locals) == 0 {
				return nil, errors.New("no local Golden Gate engine found under Reims\\Engines")
			}
			srcDir = locals[0].Dir
		}
		return ImportLocalEngine(ctx, &cfg, srcDir)
	case "install_engine":
		onStep, _ := params["on_step"].(func(string))
		onProgress, _ := params["on_progress"].(func(int64, int64))
		return DownloadAndInstallEngine(ctx, &cfg, onStep, onProgress)
	default:
		return nil, fmt.Errorf("unsupported Golden Gate action %q", action)
	}
}

func (*GoldenGateDriver) ID() string { return DriverID }

func (*GoldenGateDriver) DisplayName() plugin.LocalizedText {
	return plugin.LocalizedText{
		ZhCN: "macOS 27 Golden Gate（x86-64 / HAO）",
		EnUS: "macOS 27 Golden Gate (x86-64 / HAO)",
	}
}

func (*GoldenGateDriver) RuntimeKind() string     { return RuntimeKind }
func (*GoldenGateDriver) RuntimeAPIRange() string { return goldenGateAPI }
func (*GoldenGateDriver) ConsoleEndpoint() string { return "qmp" }
func (*GoldenGateDriver) PasteCombo() string      { return "meta_l+v" }
func (*GoldenGateDriver) Keymap() string          { return "" }

func (*GoldenGateDriver) Capabilities() []string {
	// Keep adopted Golden Gate VMs safe: omit snapshot/resize/disk_optimize/opencore.
	return []string{driver.CapQMP, driver.CapSSH, driver.CapAffinity, driver.CapGuestTools, "serial_log"}
}

func (d *GoldenGateDriver) SettingsSchema() *plugin.SettingsSchema {
	minCPUs, maxCPUs := float64(1), float64(64)
	return &plugin.SettingsSchema{
		Scope: "vm",
		Order: []string{"memory", "cpus", "resolution", "gpu", "amd_unified_layer", "guest_tools_disk", "tools_iso"},
		Properties: map[string]plugin.SettingProperty{
			"memory": {
				Type:  "string",
				Title: plugin.LocalizedText{ZhCN: "虚拟机内存", EnUS: "VM memory"},
				Description: plugin.LocalizedText{
					ZhCN: "分配给 macOS 27 的内存大小，例如 8G 或 16G（推荐 16G）",
					EnUS: "Memory allocated to macOS 27, e.g. 8G or 16G (16G recommended)",
				},
				Default: "16G",
			},
			"cpus": {
				Type: "integer", Title: plugin.LocalizedText{ZhCN: "CPU 核心数", EnUS: "CPU cores"},
				Default: 8, Minimum: &minCPUs, Maximum: &maxCPUs,
			},
			"resolution": {
				Type: "string", Title: plugin.LocalizedText{ZhCN: "显示分辨率", EnUS: "Display resolution"},
				Default: "1920x1080",
			},
			"gpu": {
				Type: "string", Title: plugin.LocalizedText{ZhCN: "显卡选择器（auto / VID:DID / ICD）", EnUS: "GPU selector (auto / VID:DID / ICD)"},
				Default: "auto",
			},
			"amd_unified_layer": {
				Type:  "boolean",
				Title: plugin.LocalizedText{ZhCN: "AMD 统一内存层（修复 Liquid Glass 阴影）", EnUS: "AMD Unified Memory Vulkan Layer (Liquid Glass fix)"},
				Description: plugin.LocalizedText{
					ZhCN: "仅在独立 AMD 显卡子进程内注入，避免 macOS 27 UI 交替暗影",
					EnUS: "Scoped only to the child QEMU process on discrete AMD GPUs to fix macOS 27 Liquid Glass alternating dark shadows",
				},
				Default: true,
			},
			"guest_tools_disk": {
				Type:  "boolean",
				Title: plugin.LocalizedText{ZhCN: "挂载宿客协作镜像（REIMSTOOLS）", EnUS: "Mount Guest Tools disk (REIMSTOOLS)"},
				Description: plugin.LocalizedText{
					ZhCN: "启动时自动生成并挂载 REIMSTOOLS 只读卷，用于安装剪贴板互通、共享文件夹与 Golden Gate 稳定性优化",
					EnUS: "Dynamically builds and mounts the read-only REIMSTOOLS USB disk on boot for clipboard sync, shared folders, and Golden Gate stability tweaks",
				},
				Default: true,
			},
			"tools_iso": {
				Type: "string", Title: plugin.LocalizedText{ZhCN: "工具镜像（ReimsTools.iso）", EnUS: "Tools ISO (ReimsTools.iso)"},
			},
		},
	}
}

func (d *GoldenGateDriver) CreateSchema() *plugin.SettingsSchema {
	minCPUs, maxCPUs := float64(1), float64(64)
	minDisk, maxDisk := float64(64), float64(2048)
	return &plugin.SettingsSchema{
		Scope: "vm",
		Order: []string{"install_mode", "restore_ipsw", "disk_gib", "vm_dir", "memory", "cpus", "resolution", "adopt_dir", "adopt_disk", "import_mode"},
		Properties: map[string]plugin.SettingProperty{
			"install_mode": {
				Type:  "string",
				Title: plugin.LocalizedText{ZhCN: "创建方式", EnUS: "Installation mode"},
				Description: plugin.LocalizedText{
					ZhCN: "从 macOS 27 IPSW 全新构建，或导入已有 Golden Gate 虚拟机目录 / .qcow2 磁盘（macOS 27 仅支持 .ipsw 或已有磁盘导入）",
					EnUS: "Build a fresh macOS 27 VM from a .ipsw image, or import an existing Golden Gate VM folder / .qcow2 disk",
				},
				Enum: []string{"ipsw", "import"},
				EnumLabels: []plugin.LocalizedText{
					{ZhCN: "从 IPSW 全新构建", EnUS: "Fresh install (.ipsw)"},
					{ZhCN: "导入已有虚拟机 / 磁盘", EnUS: "Import existing VM / disk"},
				},
				Default: "ipsw",
			},
			"restore_ipsw": {
				Type:        "string",
				Title:       plugin.LocalizedText{ZhCN: "macOS 27 .ipsw 镜像", EnUS: "macOS 27 image (.ipsw)"},
				FilePattern: "*.ipsw",
				Description: plugin.LocalizedText{
					ZhCN: "选择 macOS 27.2.1 (26B131) .ipsw 镜像；若未安装 Golden Gate 引擎将自动下载",
					EnUS: "Select a macOS 27.2.1 (26B131) .ipsw image; the Golden Gate engine will be downloaded automatically if missing",
				},
			},
			"disk_gib": {
				Type:  "integer",
				Title: plugin.LocalizedText{ZhCN: "系统磁盘容量（GiB）", EnUS: "System disk size (GiB)"},
				Description: plugin.LocalizedText{
					ZhCN: "新建扁平 QCOW2 磁盘容量（推荐 100 GiB 以上）",
					EnUS: "Flat QCOW2 disk size (100 GiB recommended)",
				},
				Default: 100, Minimum: &minDisk, Maximum: &maxDisk,
			},
			"vm_dir": {
				Type:  "string",
				Title: plugin.LocalizedText{ZhCN: "虚拟机存储目录（可选）", EnUS: "VM storage folder (optional)"},
				Description: plugin.LocalizedText{
					ZhCN: "可选：选择固态硬盘上的目录存放虚拟机磁盘和临时构建文件（将在其中创建以虚拟机命名的子目录）；留空则存放在默认数据目录",
					EnUS: "Optional: choose a folder on a fast SSD (e.g. F:\\VMs) for the VM disk and build scratch; creates a subfolder named after the VM. Leave blank to use the default data folder.",
				},
			},
			"memory": {
				Type: "string", Title: plugin.LocalizedText{ZhCN: "虚拟机内存", EnUS: "VM memory"},
				Default: "16G",
			},
			"cpus": {
				Type: "integer", Title: plugin.LocalizedText{ZhCN: "CPU 核心数", EnUS: "CPU cores"},
				Default: 8, Minimum: &minCPUs, Maximum: &maxCPUs,
			},
			"resolution": {
				Type: "string", Title: plugin.LocalizedText{ZhCN: "显示分辨率", EnUS: "Display resolution"},
				Default: "1920x1080",
			},
			"adopt_dir": {
				Type:  "string",
				Title: plugin.LocalizedText{ZhCN: "已有 Golden Gate 虚拟机目录", EnUS: "Existing Golden Gate VM folder"},
				Description: plugin.LocalizedText{
					ZhCN: "指向包含 state/config.json 或 OpenCore.img 的目录；也可留空并在下方直接选择 .qcow2 磁盘",
					EnUS: "Point to a ReimsManager or Reims-Go VM folder, or leave blank and pick a .qcow2 disk below",
				},
			},
			"adopt_disk": {
				Type:        "string",
				Title:       plugin.LocalizedText{ZhCN: "已有虚拟磁盘（.qcow2）", EnUS: "Existing VM disk (.qcow2)"},
				FilePattern: "*.qcow2;*.raw;*.img",
				Description: plugin.LocalizedText{
					ZhCN: "可选：直接选择已有的 .qcow2 磁盘，将自动查找同目录或上级目录的 OpenCore 与 NVRAM",
					EnUS: "Optional: pick an existing .qcow2 disk directly instead of the folder above (sibling OpenCore and NVRAM files are auto-detected)",
				},
			},
			"import_mode": {
				Type:  "string",
				Title: plugin.LocalizedText{ZhCN: "导入方式", EnUS: "Import mode"},
				Description: plugin.LocalizedText{
					ZhCN: "“复制合并”可将多层 CoW 压平到 Reims-Go（固态盘推荐）；若数据目录在机械盘，建议选 CoW 叠加或直接引用。",
					EnUS: "Copy flattens the disk into Reims-Go (faster I/O on SSD). Use Overlay or Link if Reims-Go is on a slower drive.",
				},
				Enum: []string{"copy", "overlay", "link"},
				EnumLabels: []plugin.LocalizedText{
					{ZhCN: "复制合并", EnUS: "Copy (flatten)"},
					{ZhCN: "CoW 叠加", EnUS: "CoW overlay"},
					{ZhCN: "直接引用", EnUS: "Link in place"},
				},
				Default: "copy",
			},
		},
	}
}

func ggRoot(cfg config.Config) string {
	return filepath.Join(cfg.XDGDataDir(), "goldengate", "vms")
}

func samePathFold(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func (d *GoldenGateDriver) directory(name string) (string, error) {
	if !reVMName.MatchString(name) {
		return "", fmt.Errorf("invalid Golden Gate VM name %q", name)
	}
	return filepath.Abs(filepath.Join(ggRoot(d.config()), name))
}

func lockGGDir(dir string) (func(), error) {
	lock, err := os.OpenFile(filepath.Join(dir, ".goldengate.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	ok, err := filelock.TryLock(lock)
	if err != nil || !ok {
		_ = lock.Close()
		if err == nil {
			err = errors.New("another Golden Gate operation is in progress")
		}
		return nil, err
	}
	return func() {
		filelock.Unlock(lock)
		_ = lock.Close()
	}, nil
}

func (d *GoldenGateDriver) withVM(name string, fn func(string, ggProcess) error) error {
	dir, err := d.directory(name)
	if err != nil {
		return err
	}
	release, err := lockGGDir(dir)
	if err != nil {
		return err
	}
	defer release()
	if _, err := os.Stat(filepath.Join(dir, profileFile)); err != nil {
		return err
	}
	proc, err := ggLiveProcess(dir)
	if err != nil {
		return err
	}
	return fn(dir, proc)
}

func (d *GoldenGateDriver) List(ctx context.Context) ([]driver.VMInfo, error) {
	items, err := os.ReadDir(ggRoot(d.config()))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []driver.VMInfo
	for _, item := range items {
		if !item.IsDir() {
			continue
		}
		if info, showErr := d.Show(ctx, item.Name()); showErr == nil {
			out = append(out, info)
		}
	}
	return out, nil
}

// Inventory keeps registered Golden Gate VMs visible even if the plugin is disabled.
func Inventory(dataRoot string) ([]driver.VMInfo, error) {
	if strings.TrimSpace(dataRoot) == "" {
		return nil, nil
	}
	cfg := config.Config{DataRoot: dataRoot}
	d := NewDriver(func() config.Config { return cfg })
	return d.List(context.Background())
}

func diskMetrics(path string) (actual, virtual int64) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0
	}
	actual = info.Size()
	f, err := os.Open(path)
	if err != nil {
		return actual, 0
	}
	defer f.Close()
	var hdr [32]byte
	if n, err := io.ReadFull(f, hdr[:]); err == nil && n == len(hdr) && string(hdr[:4]) == "QFI\xfb" {
		virtual = int64(binary.BigEndian.Uint64(hdr[24:32]))
	}
	return actual, virtual
}

func (d *GoldenGateDriver) Show(_ context.Context, name string) (driver.VMInfo, error) {
	dir, err := d.directory(name)
	if err != nil {
		return driver.VMInfo{}, err
	}
	p, err := readGGProfile(dir)
	if err != nil {
		return driver.VMInfo{}, err
	}
	proc, err := ggLiveProcess(dir)
	state := "stopped"
	var pid *int
	if err != nil {
		state = "broken"
	} else if proc.PID != 0 {
		state = "running"
		pid = &proc.PID
	}
	var endpoints []driver.VMEndpoint
	if p.LastSSHPort > 0 {
		endpoints = append(endpoints, driver.VMEndpoint{
			Kind:  driver.EndpointSSH,
			Host:  "127.0.0.1",
			Port:  p.LastSSHPort,
			Ready: state == "running",
		})
	}
	diskActual, diskVirtual := diskMetrics(p.ActiveDisk)
	return driver.VMInfo{
		Name:         name,
		DriverID:     d.ID(),
		DriverName:   d.DisplayName().EnUS,
		State:        state,
		PID:          pid,
		CPUs:         p.CPUs,
		Memory:       fmt.Sprintf("%dM", p.MemoryMiB),
		DiskSummary:  p.ActiveDisk,
		DiskPath:     p.ActiveDisk,
		Directory:    dir,
		Network:      true,
		SSHPort:      p.LastSSHPort,
		Capabilities: d.Capabilities(),
		Endpoints:    endpoints,
		GuestOS:      &driver.GuestOSInfo{Family: driver.GuestFamilyMacOS, Version: "27.2.1", Arch: "x86_64"},
		Phase:        driver.PhaseNormal,
		DriverData: map[string]any{
			"memory":             fmt.Sprintf("%dM", p.MemoryMiB),
			"cpus":               p.CPUs,
			"resolution":         p.Resolution,
			"graphics":           "reims-vgpu",
			"gpu":                p.GPU,
			"amd_unified_layer":  p.AMDUnifiedLayer,
			"guest_tools_disk":   p.mountGuestToolsDisk(),
			"tools_iso":          p.ToolsISO,
			"disk_controller":    "sata",
			"disk_actual_bytes":  diskActual,
			"disk_virtual_bytes": diskVirtual,
			"adopted":            p.Adopted,
			"import_mode":        p.ImportMode,
			"overlay_mode":       p.OverlayMode,
			"source_dir":         p.SourceDir,
			"serial_log":         filepath.Join(dir, "serial.log"),
		},
	}, nil
}

func (d *GoldenGateDriver) ReadLogs(_ context.Context, name string, serial bool) (string, error) {
	dir, err := d.directory(name)
	if err != nil {
		return "", err
	}
	logName := "qemu.log"
	if serial {
		logName = "serial.log"
	}
	f, err := os.Open(filepath.Join(dir, logName))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	const maxBytes = 1024 * 1024
	if info.Size() > maxBytes {
		if _, err := f.Seek(info.Size()-maxBytes, io.SeekStart); err != nil {
			return "", err
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes))
	return string(raw), err
}
