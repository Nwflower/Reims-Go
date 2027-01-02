package arm64driver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// Driver manages native ARM64 vmapple macOS VMs directly on FyRun's JIT engine.
type Driver struct {
	getConfig        func() config.Config
	images           driver.ConsoleFrameImages
	desktop          bool
	waitRebootMemory func(context.Context, int)
	pointers         sync.Map // control endpoint -> *pointerState
	supMu            sync.Mutex
	supervisors      map[string]*supervisorHandle
}

var (
	_ driver.Driver                 = (*Driver)(nil)
	_ driver.LogDriver              = (*Driver)(nil)
	_ driver.ConsoleDriver          = (*Driver)(nil)
	_ driver.DriverMetadata         = (*Driver)(nil)
	_ driver.SuspendDriver          = (*Driver)(nil)
	_ driver.GracefulShutdownDriver = (*Driver)(nil)
	_ driver.ActionDriver           = (*Driver)(nil)
)

// New constructs the built-in FyRun ARM64 macOS driver.
func New(getConfig func() config.Config, images driver.ConsoleFrameImages) *Driver {
	return &Driver{getConfig: getConfig, images: images, waitRebootMemory: func(ctx context.Context, mib int) {
		vmstart.WaitForCommitMemory(ctx, fmt.Sprintf("%dM", mib), 3*time.Second, nil)
	}}
}

// ManagedByDesktop enables window callbacks on desktop-owned launches only.
func (d *Driver) ManagedByDesktop(enabled bool) *Driver { d.desktop = enabled; return d }

func (*Driver) ID() string { return DriverID }

func (*Driver) DisplayName() plugin.LocalizedText {
	return plugin.LocalizedText{ZhCN: "macOS ARM64 (FyRun)", EnUS: "macOS ARM64 (FyRun)"}
}

func (*Driver) RuntimeKind() string     { return rt.FyRunKind }
func (*Driver) RuntimeAPIRange() string { return "^1.0.0" }

func (*Driver) Capabilities() []string {
	return []string{
		"guest.arm64",
		"serial_log",
		rt.FyRunKind,
		driver.CapConsole,
		driver.CapSnapshot,
		driver.CapAffinity,
		driver.CapGracefulShutdown,
		driver.CapSSH,
	}
}

func (*Driver) CreateSchema() *plugin.SettingsSchema {
	minCPUs, maxCPUs := float64(1), float64(64)
	return &plugin.SettingsSchema{
		Scope: "vm",
		Order: []string{"restore_ipsw", "macos_version", "disk_size", "disk", "firmware", "aux", "ecid", "cpus", "memory", "resolution", "network", "ssh_port", "audio", "borderless", "config_blob"},
		Properties: map[string]plugin.SettingProperty{
			"restore_ipsw": {
				Type: "string", FilePattern: "*.ipsw",
				Title: plugin.LocalizedText{ZhCN: "IPSW 安装镜像（可选，用于全新恢复）", EnUS: "IPSW restore image (optional, for fresh restore)"},
			},
			"macos_version": {
				Type:  "string",
				Title: plugin.LocalizedText{ZhCN: "macOS 版本（下载或导入已有磁盘时填写）", EnUS: "macOS version to download or version of imported disk"},
			},
			"disk_size": {
				Type:    "string",
				Title:   plugin.LocalizedText{ZhCN: "新建系统盘容量（IPSW 恢复模式）", EnUS: "New disk size (IPSW restore mode)"},
				Default: "64G",
			},
			"disk": {
				Type: "string", FilePattern: "*.qcow2;*.img;*.raw",
				Title: plugin.LocalizedText{ZhCN: "系统磁盘镜像 (QCOW2 / RAW)", EnUS: "System disk image (QCOW2 / RAW)"},
			},
			"firmware": {
				Type: "string", FilePattern: "*.bin;*.img;*.fd",
				Title: plugin.LocalizedText{ZhCN: "AVPBooter 固件", EnUS: "AVPBooter firmware"},
			},
			"aux": {
				Type: "string", FilePattern: "*.img;*.raw;*.bin",
				Title: plugin.LocalizedText{ZhCN: "vmapple AUX NVRAM 镜像", EnUS: "vmapple AUX NVRAM image"},
			},
			"ecid": {
				Type:  "string",
				Title: plugin.LocalizedText{ZhCN: "设备 ECID（留空自动生成）", EnUS: "Machine ECID (auto-generated if empty)"},
			},
			"cpus":       {Type: "integer", Title: plugin.LocalizedText{ZhCN: "CPU 核心数", EnUS: "CPU cores"}, Default: defaultCPUs, Minimum: &minCPUs, Maximum: &maxCPUs},
			"memory":     {Type: "string", Title: plugin.LocalizedText{ZhCN: "内存大小", EnUS: "Memory"}, Default: fmt.Sprintf("%dG", int(host.DefaultMemoryGB()))},
			"resolution": {Type: "string", Title: plugin.LocalizedText{ZhCN: "显示分辨率", EnUS: "Display resolution"}, Default: defaultResolution},
			"network":    {Type: "boolean", Title: plugin.LocalizedText{ZhCN: "启用 NAT 网络", EnUS: "Enable NAT networking"}, Default: true},
			"ssh_port":   {Type: "integer", Title: plugin.LocalizedText{ZhCN: "SSH 转发端口（0 禁用）", EnUS: "SSH forward port (0 disabled)"}, Default: 0},
			"audio":      {Type: "boolean", Title: plugin.LocalizedText{ZhCN: "USB 音频 (UAC)", EnUS: "USB audio (UAC)"}, Default: true},
			"borderless": {Type: "boolean", Title: plugin.LocalizedText{ZhCN: "全屏启动", EnUS: "Launch in fullscreen"}, Default: false},
			"config_blob": {
				Type:  "string",
				Title: plugin.LocalizedText{ZhCN: "可选引导配置 Blob (path@addr)", EnUS: "Optional boot config blob (path@addr)"},
			},
		},
	}
}

func (*Driver) SettingsSchema() *plugin.SettingsSchema {
	minCPUs, maxCPUs := float64(1), float64(64)
	return &plugin.SettingsSchema{
		Scope: "vm",
		Order: []string{"cpus", "memory", "resolution", "network", "ssh_port", "audio", "borderless", "disk", "firmware", "aux", "ecid", "config_blob"},
		Properties: map[string]plugin.SettingProperty{
			"cpus":        {Type: "integer", Title: plugin.LocalizedText{ZhCN: "CPU 核心数", EnUS: "CPU cores"}, Minimum: &minCPUs, Maximum: &maxCPUs},
			"memory":      {Type: "string", Title: plugin.LocalizedText{ZhCN: "内存大小", EnUS: "Memory"}},
			"resolution":  {Type: "string", Title: plugin.LocalizedText{ZhCN: "显示分辨率", EnUS: "Display resolution"}},
			"network":     {Type: "boolean", Title: plugin.LocalizedText{ZhCN: "启用 NAT 网络", EnUS: "Enable NAT networking"}},
			"ssh_port":    {Type: "integer", Title: plugin.LocalizedText{ZhCN: "SSH 转发端口", EnUS: "SSH forward port"}},
			"audio":       {Type: "boolean", Title: plugin.LocalizedText{ZhCN: "USB 音频 (UAC)", EnUS: "USB audio (UAC)"}},
			"borderless":  {Type: "boolean", Title: plugin.LocalizedText{ZhCN: "全屏启动", EnUS: "Launch in fullscreen"}},
			"disk":        {Type: "string", FilePattern: "*.qcow2;*.img;*.raw", Title: plugin.LocalizedText{ZhCN: "系统磁盘镜像", EnUS: "System disk image"}},
			"firmware":    {Type: "string", FilePattern: "*.bin;*.img;*.fd", Title: plugin.LocalizedText{ZhCN: "AVPBooter 固件", EnUS: "AVPBooter firmware"}},
			"aux":         {Type: "string", FilePattern: "*.img;*.raw;*.bin", Title: plugin.LocalizedText{ZhCN: "vmapple AUX NVRAM 镜像", EnUS: "vmapple AUX NVRAM image"}},
			"ecid":        {Type: "string", Title: plugin.LocalizedText{ZhCN: "设备 ECID", EnUS: "Machine ECID"}},
			"config_blob": {Type: "string", Title: plugin.LocalizedText{ZhCN: "可选引导配置 Blob", EnUS: "Optional boot config blob"}},
		},
	}
}

func (d *Driver) cfg() config.Config {
	if d.getConfig == nil {
		return config.Config{}
	}
	return d.getConfig()
}

func (d *Driver) manager() fyrun.Manager {
	c := d.cfg()
	return fyrun.Manager{Config: &c}
}

func (d *Driver) vmDir(name string) (string, error) {
	if !validVMName.MatchString(name) {
		return "", fmt.Errorf("invalid VM name %q", name)
	}
	root := vmRootDir(d.cfg().DataRoot)
	if strings.TrimSpace(d.cfg().DataRoot) == "" {
		return "", errors.New("missing application data root")
	}
	return filepath.Join(root, name), nil
}

// vmLockPath returns a per-VM lock file outside dir so Delete can hold the lock
// across atomic rename and removal on Windows without holding a handle inside dir.
func vmLockPath(dir string) string {
	clean := filepath.Clean(dir)
	name := strings.ToLower(filepath.Base(clean))
	return filepath.Join(filepath.Dir(clean), ".locks", name+".lock")
}

func (d *Driver) lockVM(ctx context.Context, dir string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	lockPath := vmLockPath(dir)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, err
	}
	return filelock.AcquireTimeout(ctx, lockPath, 10*time.Second, 50*time.Millisecond)
}

func (d *Driver) lockVMByName(ctx context.Context, name string) (string, func(), error) {
	dir, err := d.vmDir(name)
	if err != nil {
		return "", nil, err
	}
	unlock, err := d.lockVM(ctx, dir)
	return dir, unlock, err
}

// trashPrefix names a VM directory that Delete has already taken out of use.
const trashPrefix = ".deleting-"

// removeStaleTrash retries directories an earlier Delete renamed but could not
// finish removing. It is best effort: a directory still in use stays for later.
func removeStaleTrash(root string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), trashPrefix) {
			_ = os.RemoveAll(filepath.Join(root, entry.Name()))
		}
	}
}

// removeLockedVMDir atomically renames dir out of the VM root while the caller
// holds the external lock, then removes the renamed directory. If Rename fails
// (for example due to an open handle on Windows), dir remains intact, owned,
// and retryable.
func removeLockedVMDir(dir string) error {
	clean := filepath.Clean(dir)
	removeStaleTrash(filepath.Dir(clean))
	var nonce [6]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	trashDir := filepath.Join(filepath.Dir(clean), fmt.Sprintf("%s%s-%s", trashPrefix, filepath.Base(clean), hex.EncodeToString(nonce[:])))
	if err := os.Rename(clean, trashDir); err != nil {
		return err
	}
	if err := os.RemoveAll(trashDir); err != nil {
		return fmt.Errorf("VM moved to %s but cleanup failed: %w", trashDir, err)
	}
	return nil
}

func (d *Driver) List(ctx context.Context) ([]driver.VMInfo, error) {
	root := vmRootDir(d.cfg().DataRoot)
	if strings.TrimSpace(d.cfg().DataRoot) == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]driver.VMInfo, 0, len(entries))
	for _, entry := range entries {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !entry.IsDir() || !validVMName.MatchString(entry.Name()) {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		if driver.ReadOwnerDriver(dir) != DriverID {
			continue
		}
		out = append(out, d.buildInfo(entry.Name(), dir))
	}
	return out, nil
}

func (d *Driver) Show(ctx context.Context, name string) (driver.VMInfo, error) {
	if ctx != nil && ctx.Err() != nil {
		return driver.VMInfo{}, ctx.Err()
	}
	dir, err := d.vmDir(name)
	if err != nil {
		return driver.VMInfo{}, err
	}
	if _, err := os.Stat(filepath.Join(dir, profileName)); err != nil {
		return driver.VMInfo{}, fmt.Errorf("VM %q: %w", name, os.ErrNotExist)
	}
	return d.buildInfo(name, dir), nil
}

func (d *Driver) buildInfo(name, dir string) driver.VMInfo {
	info := driver.VMInfo{
		Name:         name,
		DriverID:     DriverID,
		DriverName:   d.DisplayName().EnUS,
		Directory:    dir,
		Capabilities: d.Capabilities(),
		GuestOS:      &driver.GuestOSInfo{Family: driver.GuestFamilyMacOS, Arch: "arm64"},
		State:        "broken",
		Phase:        driver.PhaseNormal,
		DriverData:   map[string]any{"serial_log": true},
	}
	p, err := readProfile(dir)
	if err != nil {
		return info
	}
	info.GuestOS.Version = p.Version
	info.CPUs = p.CPUs
	info.Memory = formatMemory(p.MemoryMiB)
	info.DiskPath = resolveLocalOrAbs(dir, p.Disk)
	info.Network = p.Network
	info.SSHPort = p.SSHPort
	info.State = "stopped"
	info.DriverData["cpus"] = p.CPUs
	info.DriverData["memory"] = info.Memory
	info.DriverData["resolution"] = p.Resolution
	info.DriverData["ecid"] = p.ECID
	info.DriverData["network"] = p.Network
	info.DriverData["audio"] = p.Audio
	info.DriverData["borderless"] = p.Borderless
	info.DriverData["disk"] = p.Disk
	info.DriverData["firmware"] = p.Firmware
	info.DriverData["aux"] = p.Aux
	info.DriverData["console_endpoint"] = fyrun.ControlEndpoint(dir)
	if p.ConfigBlob != "" {
		info.DriverData["config_blob"] = p.ConfigBlob
	}
	if HasEACSFirstBoot(dir) || (p.InstallState != nil && p.InstallState.Stage != "" && p.InstallState.Stage != driver.InstallStageReady) {
		info.Phase = driver.PhaseInstaller
		if p.InstallState != nil {
			info.DriverData["install_state"] = p.InstallState
			if !p.InstallState.UserStopped {
				info.DriverData["install_stage"] = p.InstallState.Stage
			}
			info.DriverData["install_error"] = p.InstallState.LastError
		}
	}

	mgr := d.manager()
	if st, running := mgr.InspectRunning(dir); running {
		pid := st.PID
		info.State = "running"
		info.PID = &pid
		info.Headless = st.Headless
	} else if susp, err := mgr.InspectSuspendState(dir); err == nil && susp != nil {
		info.State = "suspended"
		info.Capabilities = append(info.Capabilities, driver.CapResume)
		info.DriverData["suspend_info"] = susp
	}
	driver.SyncSSHEndpoint(&info)
	return info
}

func (d *Driver) ValidateCreate(_ context.Context, req driver.CreateRequest) []driver.ValidationIssue {
	var issues []driver.ValidationIssue
	if !validVMName.MatchString(req.Name) {
		issues = append(issues, driver.ValidationIssue{Field: "name", Message: "VM name must be 1–63 ASCII letters, digits, dots, hyphens, or underscores"})
	}
	if dir, err := d.vmDir(req.Name); err == nil {
		if _, statErr := os.Stat(dir); statErr == nil {
			issues = append(issues, driver.ValidationIssue{Field: "name", Message: fmt.Sprintf("VM %q already exists", req.Name)})
		}
	}
	if isIPSWCreateRequest(req.Options) {
		p, fieldIssues := profileFromCreateOptions(req.Name, req.Options)
		issues = append(issues, fieldIssues...)
		if err := validateMAC(p.MACAddress); err != nil {
			issues = append(issues, driver.ValidationIssue{Field: "mac_address", Message: err.Error()})
		}
		issues = append(issues, validateIPSWCreate(d.cfg(), req.Options)...)
		return issues
	}
	p, fieldIssues := profileFromCreate(req.Name, req.Options)
	issues = append(issues, fieldIssues...)
	if len(issues) > 0 {
		return issues
	}
	if err := p.media("").Validate(); err != nil {
		issues = append(issues, driver.ValidationIssue{Field: "options", Message: err.Error()})
	}
	if err := validateMAC(p.MACAddress); err != nil {
		issues = append(issues, driver.ValidationIssue{Field: "mac_address", Message: err.Error()})
	}
	return issues
}

func profileFromCreateOptions(name string, opts map[string]any) (Profile, []driver.ValidationIssue) {
	var issues []driver.ValidationIssue
	p := Profile{
		Name:       name,
		CPUs:       defaultCPUs,
		Resolution: defaultResolution,
		Network:    true,
		Audio:      true,
		PoolMiB:    defaultPoolMiB,
	}
	if opts == nil {
		opts = map[string]any{}
	}
	if v, ok, err := parseIntOption(opts["cpus"]); err != nil {
		issues = append(issues, driver.ValidationIssue{Field: "cpus", Message: err.Error()})
	} else if ok && v > 0 {
		p.CPUs = v
	}
	if mib, err := parseMemoryMiB(opts["memory"]); err != nil {
		issues = append(issues, driver.ValidationIssue{Field: "memory", Message: err.Error()})
	} else if mib > 0 {
		p.MemoryMiB = mib
	} else {
		p.MemoryMiB = int(host.DefaultMemoryGB()) * 1024
	}
	if s, _ := opts["resolution"].(string); strings.TrimSpace(s) != "" {
		p.Resolution = strings.TrimSpace(s)
	}
	if s, _ := opts["config_blob"].(string); strings.TrimSpace(s) != "" {
		p.ConfigBlob = strings.TrimSpace(s)
	}
	if s, _ := opts["mac_address"].(string); strings.TrimSpace(s) != "" {
		p.MACAddress = strings.ToLower(strings.TrimSpace(s))
	}
	if b, ok, err := parseBoolOption(opts["network"]); err != nil {
		issues = append(issues, driver.ValidationIssue{Field: "network", Message: err.Error()})
	} else if ok {
		p.Network = b
	}
	if b, ok, err := parseBoolOption(opts["audio"]); err != nil {
		issues = append(issues, driver.ValidationIssue{Field: "audio", Message: err.Error()})
	} else if ok {
		p.Audio = b
	}
	if b, ok, err := parseBoolOption(opts["borderless"]); err != nil {
		issues = append(issues, driver.ValidationIssue{Field: "borderless", Message: err.Error()})
	} else if ok {
		p.Borderless = b
	}
	if v, ok, err := parseIntOption(opts["ssh_port"]); err != nil {
		issues = append(issues, driver.ValidationIssue{Field: "ssh_port", Message: err.Error()})
	} else if ok {
		p.SSHPort = v
	}
	if v, ok, err := parseIntOption(opts["pool_mib"]); err != nil {
		issues = append(issues, driver.ValidationIssue{Field: "pool_mib", Message: err.Error()})
	} else if ok && v > 0 {
		p.PoolMiB = v
	}
	return p, issues
}

func profileFromCreate(name string, opts map[string]any) (Profile, []driver.ValidationIssue) {
	p, issues := profileFromCreateOptions(name, opts)
	if version, _ := opts["macos_version"].(string); !strings.EqualFold(strings.TrimSpace(version), "latest") {
		p.Version = strings.TrimSpace(version)
	}
	if opts == nil {
		opts = map[string]any{}
	}
	if s, _ := opts["disk"].(string); strings.TrimSpace(s) != "" {
		p.Disk = strings.TrimSpace(s)
	} else {
		issues = append(issues, driver.ValidationIssue{Field: "disk", Message: "system disk image is required"})
	}
	if s, _ := opts["firmware"].(string); strings.TrimSpace(s) != "" {
		p.Firmware = strings.TrimSpace(s)
	} else {
		issues = append(issues, driver.ValidationIssue{Field: "firmware", Message: "AVPBooter firmware path is required"})
	}
	if s, _ := opts["aux"].(string); strings.TrimSpace(s) != "" {
		p.Aux = strings.TrimSpace(s)
	} else {
		issues = append(issues, driver.ValidationIssue{Field: "aux", Message: "vmapple AUX NVRAM image path is required"})
	}
	if s, _ := opts["ecid"].(string); strings.TrimSpace(s) != "" {
		norm, err := fyrun.ValidateArm64ECID(s)
		if err != nil {
			issues = append(issues, driver.ValidationIssue{Field: "ecid", Message: err.Error()})
		} else {
			p.ECID = norm
		}
	} else {
		p.ECID = "0xbef438ead01a47b6"
	}
	return p, issues
}

func (d *Driver) Create(ctx context.Context, req driver.CreateRequest, stdout, stderr io.Writer) error {
	if issues := d.ValidateCreate(ctx, req); len(issues) > 0 {
		return errors.New(issues[0].Message)
	}
	dir, unlock, err := d.lockVMByName(ctx, req.Name)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		return fmt.Errorf("VM %q already exists or is inaccessible", req.Name)
	}
	if isIPSWCreateRequest(req.Options) {
		return d.createFromIPSW(ctx, req, stdout, stderr)
	}
	p, _ := profileFromCreate(req.Name, req.Options)
	if s, _ := req.Options["ecid"].(string); strings.TrimSpace(s) == "" {
		ecid, err := generateECID()
		if err != nil {
			return err
		}
		p.ECID = ecid
	}
	if p.MACAddress == "" && p.Network {
		mac, err := generateMAC()
		if err != nil {
			return err
		}
		p.MACAddress = mac
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := writeProfile(dir, p); err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	if err := driver.WriteOwnerDriver(dir, DriverID); err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	return nil
}

func (d *Driver) ValidateSet(_ context.Context, req driver.SetRequest) []driver.ValidationIssue {
	dir, err := d.vmDir(req.Name)
	if err != nil {
		return []driver.ValidationIssue{{Field: "name", Message: err.Error()}}
	}
	p, err := readProfile(dir)
	if err != nil {
		return []driver.ValidationIssue{{Field: "name", Message: err.Error()}}
	}
	next, issues := applyChanges(p, req.Changes)
	if len(issues) > 0 {
		return issues
	}
	if err := next.media(dir).Validate(); err != nil {
		issues = append(issues, driver.ValidationIssue{Field: "changes", Message: err.Error()})
	}
	if err := validateMAC(next.MACAddress); err != nil {
		issues = append(issues, driver.ValidationIssue{Field: "mac_address", Message: err.Error()})
	}
	return issues
}

func applyChanges(p Profile, changes map[string]any) (Profile, []driver.ValidationIssue) {
	var issues []driver.ValidationIssue
	for key, val := range changes {
		switch key {
		case "cpus":
			if v, ok, err := parseIntOption(val); err != nil {
				issues = append(issues, driver.ValidationIssue{Field: key, Message: err.Error()})
			} else if ok {
				p.CPUs = v
			}
		case "memory":
			if mib, err := parseMemoryMiB(val); err != nil {
				issues = append(issues, driver.ValidationIssue{Field: key, Message: err.Error()})
			} else if mib > 0 {
				p.MemoryMiB = mib
			}
		case "resolution":
			if s, _ := val.(string); strings.TrimSpace(s) != "" {
				p.Resolution = strings.TrimSpace(s)
			}
		case "network":
			if b, ok, err := parseBoolOption(val); err != nil {
				issues = append(issues, driver.ValidationIssue{Field: key, Message: err.Error()})
			} else if ok {
				p.Network = b
			}
		case "audio":
			if b, ok, err := parseBoolOption(val); err != nil {
				issues = append(issues, driver.ValidationIssue{Field: key, Message: err.Error()})
			} else if ok {
				p.Audio = b
			}
		case "borderless":
			if b, ok, err := parseBoolOption(val); err != nil {
				issues = append(issues, driver.ValidationIssue{Field: key, Message: err.Error()})
			} else if ok {
				p.Borderless = b
			}
		case "ssh_port":
			if v, ok, err := parseIntOption(val); err != nil {
				issues = append(issues, driver.ValidationIssue{Field: key, Message: err.Error()})
			} else if ok {
				p.SSHPort = v
			}
		case "disk":
			if s, _ := val.(string); strings.TrimSpace(s) != "" {
				p.Disk = strings.TrimSpace(s)
			}
		case "firmware":
			if s, _ := val.(string); strings.TrimSpace(s) != "" {
				p.Firmware = strings.TrimSpace(s)
			}
		case "aux":
			if s, _ := val.(string); strings.TrimSpace(s) != "" {
				p.Aux = strings.TrimSpace(s)
			}
		case "ecid":
			if s, _ := val.(string); strings.TrimSpace(s) != "" {
				norm, err := fyrun.ValidateArm64ECID(s)
				if err != nil {
					issues = append(issues, driver.ValidationIssue{Field: key, Message: err.Error()})
				} else {
					p.ECID = norm
				}
			}
		case "config_blob":
			if s, ok := val.(string); ok {
				p.ConfigBlob = strings.TrimSpace(s)
			}
		case "mac_address":
			if s, ok := val.(string); ok {
				p.MACAddress = strings.ToLower(strings.TrimSpace(s))
			}
		case "pool_mib":
			if v, ok, err := parseIntOption(val); err != nil {
				issues = append(issues, driver.ValidationIssue{Field: key, Message: err.Error()})
			} else if ok && v > 0 {
				p.PoolMiB = v
			}
		}
	}
	return p, issues
}

func (d *Driver) Set(ctx context.Context, req driver.SetRequest, _, _ io.Writer) error {
	if issues := d.ValidateSet(ctx, req); len(issues) > 0 {
		return errors.New(issues[0].Message)
	}
	dir, unlock, err := d.lockVMByName(ctx, req.Name)
	if err != nil {
		return err
	}
	defer unlock()
	if err := d.manager().CheckStopped(dir); err != nil {
		return err
	}
	p, err := readProfile(dir)
	if err != nil {
		return err
	}
	next, _ := applyChanges(p, req.Changes)
	return writeProfile(dir, next)
}

func (d *Driver) Delete(ctx context.Context, name string, keepFiles bool, _, _ io.Writer) error {
	dir, err := d.vmDir(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("VM %q: %w", name, os.ErrNotExist)
	}
	unlock, err := d.lockVM(ctx, dir)
	if err != nil {
		return err
	}
	defer unlock()

	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("VM %q: %w", name, os.ErrNotExist)
	}
	mgr := d.manager()
	if err := mgr.CheckStopped(dir); err != nil {
		return err
	}
	if !keepFiles && driver.ReadOwnerDriver(dir) != DriverID {
		return errors.New("cannot remove unowned ARM64 VM files")
	}
	if err := d.stopSupervisor(ctx, dir); err != nil {
		return err
	}
	if err := mgr.CheckStopped(dir); err != nil {
		return err
	}
	if keepFiles {
		return os.Remove(filepath.Join(dir, driver.OwnerMarkerFile))
	}
	return removeLockedVMDir(dir)
}

func (d *Driver) ReadLogs(_ context.Context, name string, serial bool) (string, error) {
	dir, err := d.vmDir(name)
	if err != nil {
		return "", err
	}
	return d.manager().ReadLogs(dir, serial)
}
