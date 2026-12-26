package stambhadriver

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/qmp"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

const (
	StambhaDriverID        = driver.BuiltinStambhaDriverID
	StambhaRuntimeKind     = rt.StambhaKind
	stambhaAPI             = "0.1.0"
	stambhaProfileName     = "stambha.json"
	stambhaProcessRecord   = "stambha-process.json"
	stambhaHostedReimsBase = "0x300000000"
	stambhaHostedReimsIRQ  = "auto"
	stambhaHostedIRQMode   = "poll"
	stambhaStagedMediaDir  = "boot-media"
	stambhaEnginePath      = "bin/stambha-engine.exe"
	stambhaQEMUPath        = "qemu/bin/qemu-system-x86_64.exe"
	stambhaQEMUImgPath     = "qemu/bin/qemu-img.exe"
	stambhaEFIPath         = "firmware/stambha.efi"
	stambhaFirmwareCode    = "firmware/edk2-code.fd"
	stambhaFirmwareVars    = "firmware/edk2-vars.fd"

	stambhaMinMemoryGB     = 8
	stambhaMinIPSWMemoryGB = 12
	stambhaMaxMemoryGB     = 256
)

var (
	stambhaName        = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)
	stambhaPCIDeviceID = regexp.MustCompile(`^[0-9a-fA-F]{4}:[0-9a-fA-F]{4}$`)
)

type StambhaDriver struct {
	config        func() config.Config
	images        driver.ConsoleFrameImages
	BridgeEnabled func() bool
}

var (
	_ driver.Driver            = (*StambhaDriver)(nil)
	_ driver.LogDriver         = (*StambhaDriver)(nil)
	_ driver.PhaseReporter     = (*StambhaDriver)(nil)
	_ driver.InstallSupervisor = (*StambhaDriver)(nil)
)

func StambhaRuntimeFiles() []string {
	return []string{stambhaEnginePath, stambhaQEMUPath, stambhaQEMUImgPath, stambhaEFIPath, stambhaFirmwareCode, stambhaFirmwareVars}
}

type stambhaProfile struct {
	RestoreIPSW        string               `json:"restore_ipsw,omitempty"`
	DevelopmentRestore bool                 `json:"development_restore,omitempty"`
	Restore            *stambhaInstall      `json:"restore,omitempty"`
	InstallState       *stambhaInstallState `json:"install_state,omitempty"`
	GuestNet           bool                 `json:"restore_guest_network,omitempty"`
	BridgeUplink       string               `json:"bridge_uplink,omitempty"`
	BridgeMAC          string               `json:"bridge_mac,omitempty"`
	BootVolume         string               `json:"boot_volume,omitempty"`
	USBImage           string               `json:"usb_image,omitempty"`
	Disk               string               `json:"raw_disk,omitempty"`
	MemoryMiB          int                  `json:"memory_mib"`
	CPUs               int                  `json:"cpus"`
	Display            bool                 `json:"display"`
	Accel              string               `json:"accelerator,omitempty"`
	MediaBus           string               `json:"media_bus,omitempty"`
	HostedGPU          bool                 `json:"hosted_gpu,omitempty"`
	GPU                string               `json:"gpu,omitempty"`
	StelaArgs          string               `json:"stela_args,omitempty"`
}

type stambhaPlan struct {
	API    string   `json:"runtime_api"`
	Exe    string   `json:"exe_path"`
	Args   []string `json:"args"`
	Dir    string   `json:"work_dir"`
	Serial string   `json:"serial_log"`
}

func NewStambhaDriver(cfg func() config.Config, images driver.ConsoleFrameImages) *StambhaDriver {
	return &StambhaDriver{config: cfg, images: images}
}

func (*StambhaDriver) ID() string { return StambhaDriverID }

func (*StambhaDriver) DisplayName() plugin.LocalizedText {
	return plugin.LocalizedText{ZhCN: "macOS ARM64（预览）", EnUS: "macOS ARM64 (Preview)"}
}

func (*StambhaDriver) RuntimeKind() string { return StambhaRuntimeKind }

func (*StambhaDriver) RuntimeAPIRange() string { return stambhaAPI }

func (*StambhaDriver) Capabilities() []string {
	return []string{"guest.arm64", "serial_log", driver.CapAffinity}
}

func (d *StambhaDriver) SettingsSchema() *plugin.SettingsSchema {
	minCPUs, maxCPUs := float64(1), float64(64)
	return &plugin.SettingsSchema{Scope: "vm", Order: []string{"boot_volume", "usb_image", "media_bus", "raw_disk", "memory", "cpus", "accelerator", "hosted_gpu", "gpu", "display", "stela_args"},
		Properties: map[string]plugin.SettingProperty{
			"boot_volume": {Type: "string", Title: plugin.LocalizedText{ZhCN: "启动介质目录", EnUS: "Boot media directory"}},
			"usb_image":   {Type: "string", Title: plugin.LocalizedText{ZhCN: "USB 镜像（RAW）", EnUS: "USB image (RAW)"}},
			"media_bus":   {Type: "string", Title: plugin.LocalizedText{ZhCN: "启动镜像总线", EnUS: "Boot image bus"}, Default: "usb", Enum: []string{"usb", "nvme"}},
			"raw_disk":    {Type: "string", Title: plugin.LocalizedText{ZhCN: "可写虚拟磁盘（RAW / QCOW2）", EnUS: "Writable virtual disk (RAW / QCOW2)"}},
			"memory": {
				Type:  "string",
				Title: plugin.LocalizedText{ZhCN: "虚拟机总内存", EnUS: "VM total memory"},
				Description: plugin.LocalizedText{
					ZhCN: "Stambha 运行时从中划分转译堆与代码池；配置 16G 时 macOS 可用约 9.6 GiB（最低 8G，IPSW 安装至少 12G，推荐 16G 及以上）",
					EnUS: "Shared with Stambha’s translation heap and code pool; 16G leaves macOS about 9.6 GiB (minimum 8G, 12G+ for IPSW install, 16G+ recommended)",
				},
				Default: "16G",
			},
			"cpus":        {Type: "integer", Title: plugin.LocalizedText{ZhCN: "执行核心数", EnUS: "CPU cores"}, Default: 8, Minimum: &minCPUs, Maximum: &maxCPUs},
			"accelerator": {Type: "string", Title: plugin.LocalizedText{ZhCN: "CPU 加速后端", EnUS: "CPU accelerator"}, Default: "whpx", Enum: []string{"tcg", "whpx"}},
			"hosted_gpu":  {Type: "boolean", Title: plugin.LocalizedText{ZhCN: "托管 Reims Metal 显卡加速", EnUS: "Hosted Reims Metal GPU acceleration"}, Default: true},
			"gpu":         {Type: "string", Title: plugin.LocalizedText{ZhCN: "显卡选择器（auto / VID:DID / ICD）", EnUS: "GPU selector (auto / VID:DID / ICD)"}, Default: "auto"},
			"display":     {Type: "boolean", Title: plugin.LocalizedText{ZhCN: "显示窗口", EnUS: "Display window"}, Default: true},
			"stela_args":  {Type: "string", Title: plugin.LocalizedText{ZhCN: "附加 Stambha 启动参数", EnUS: "Extra Stambha boot arguments"}},
		},
	}
}

func (d *StambhaDriver) CreateSchema() *plugin.SettingsSchema {
	schema := d.SettingsSchema()
	if _, err := d.installRuntime(); err == nil {
		schema.Order = append([]string{"restore_ipsw", "development_restore"}, schema.Order...)
		schema.Properties["restore_ipsw"] = plugin.SettingProperty{
			Type:  "string",
			Title: plugin.LocalizedText{ZhCN: "IPSW 安装镜像", EnUS: "IPSW installer image"},
			Description: plugin.LocalizedText{
				ZhCN: "选择 macOS 27.2.1 (26B131) IPSW 以准备全新系统盘，创建约需 10–15 分钟，需连接 Apple 签名服务并预留至少 86 GiB 可用空间",
				EnUS: "Select a macOS 27.2.1 (26B131) IPSW to prepare a blank system disk; takes about 10–15 minutes, contacts Apple’s signing service, and needs at least 86 GiB free",
			},
		}
		schema.Properties["development_restore"] = plugin.SettingProperty{
			Type:  "boolean",
			Title: plugin.LocalizedText{ZhCN: "开发恢复模式（无 Apple FDR 设备配置）", EnUS: "Development restore mode (no Apple FDR device provisioning)"},
			Description: plugin.LocalizedText{
				ZhCN: "通过 Apple 签名服务获取启动票据，跳过 FDR 设备配置；安装后的 macOS 保持无 FDR 设备配置与设备激活记录。关闭此项将执行标准恢复，若 Apple 拒绝虚拟设备配置则安装中止。",
				EnUS: "Requests boot tickets from Apple’s signing service and skips FDR device provisioning; the installed macOS remains without FDR provisioning or an activation record. Turning this off runs a standard restore, which stops if Apple denies virtual device provisioning.",
			},
			Default: true,
		}
	}
	return schema
}

func stambhaRoot(cfg config.Config) string { return filepath.Join(cfg.XDGDataDir(), "stambha", "vms") }

func (d *StambhaDriver) directory(name string) (string, error) {
	if !stambhaName.MatchString(name) {
		return "", fmt.Errorf("invalid Stambha VM name %q", name)
	}
	return filepath.Abs(filepath.Join(stambhaRoot(d.config()), name))
}

func (d *StambhaDriver) withVM(name string, fn func(string, stambhaProcess) error) error {
	dir, err := d.directory(name)
	if err != nil {
		return err
	}
	release, err := lockStambhaDir(dir)
	if err != nil {
		return err
	}
	defer release()
	if _, err := os.Stat(filepath.Join(dir, stambhaProfileName)); err != nil {
		return err
	}
	proc, err := stambhaLiveProcess(dir)
	if err != nil {
		return err
	}
	return fn(dir, proc)
}

func lockStambhaDir(dir string) (func(), error) {
	lock, err := os.OpenFile(filepath.Join(dir, ".stambha.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	ok, err := filelock.TryLock(lock)
	if err != nil || !ok {
		_ = lock.Close()
		if err == nil {
			err = errors.New("another Stambha operation is in progress")
		}
		return nil, err
	}
	return func() {
		filelock.Unlock(lock)
		_ = lock.Close()
	}, nil
}

func (d *StambhaDriver) socketPath(dir string) (string, error) {
	cfg := d.config()
	cache, _ := os.UserCacheDir()
	return stambhaSocketPath(dir, cfg.TempDir(), cache)
}

func stambhaSocketPath(vmDir string, fallbackDirs ...string) (string, error) {
	const maxSocketBytes = 103
	if path := qmp.SocketPath(vmDir); len(path) <= maxSocketBytes {
		return path, nil
	}
	hash := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(vmDir))))
	name := fmt.Sprintf("%x.qmp", hash[:8])
	for _, root := range fallbackDirs {
		if root == "" || !filepath.IsAbs(root) {
			continue
		}
		path := filepath.Join(root, "reims-q", name)
		if len(path) <= maxSocketBytes {
			return path, nil
		}
	}
	return "", errors.New("no local folder has a short enough path for the QEMU control socket")
}

func checkStambhaDiskOwners(name, disk string, vms []driver.VMInfo) error {
	current, err := os.Stat(disk)
	if err != nil {
		return err
	}
	for _, vm := range vms {
		if strings.EqualFold(vm.Name, name) || (vm.State != "running" && vm.State != "broken") {
			continue
		}
		if vm.DiskPath == "" {
			continue
		}
		other, err := os.Stat(vm.DiskPath)
		if err == nil && os.SameFile(current, other) {
			return fmt.Errorf("Stambha VM %q may still be using the same writable disk", vm.Name)
		}
		if sameStambhaPath(disk, vm.DiskPath) {
			return fmt.Errorf("Stambha VM %q may still be using the same writable disk", vm.Name)
		}
	}
	return nil
}

func prepareStartProfile(dir string, profile *stambhaProfile) (stambhaProfile, error) {
	wasRestoring := profile.Restore != nil && profile.Restore.Started
	if err := completeRestore(dir, profile); err != nil {
		if !errors.Is(err, errRestoreUnfinished) && !errors.Is(err, errRestoreTransfer) {
			return stambhaProfile{}, err
		}
		if err := resetUnfinishedRestore(dir, profile); err != nil {
			return stambhaProfile{}, err
		}
		wasRestoring = false
	}
	if err := preparePostRestoreBoot(dir, profile, wasRestoring && profile.Restore == nil); err != nil {
		return stambhaProfile{}, err
	}
	launchProfile := *profile
	if profile.Restore != nil {
		launchProfile.HostedGPU = false
		launchProfile.Display = false
	}
	return launchProfile, nil
}

// Start only publishes a running bridged VM after QMP and the authenticated data channel are ready.
func (d *StambhaDriver) Start(ctx context.Context, req driver.StartRequest) (driver.StartResult, error) {
	name, stdout := req.Ref.Name, req.Stdout
	err := d.withVM(name, func(dir string, proc stambhaProcess) error {
		if proc.PID != 0 {
			return fmt.Errorf("%s is already running", name)
		}
		profile, err := readStambhaProfile(dir)
		if err != nil {
			return err
		}
		launchProfile, err := prepareStartProfile(dir, &profile)
		if err != nil {
			return err
		}
		if vmstart.Headless(ctx) {
			launchProfile.Display = false
		}
		memoryGB := float64(profile.MemoryMiB) / 1024
		if available, ok := host.CommitAvailGB(); ok && memoryGB+host.StartMarginGB > available {
			cfg := d.config()
			suggested := host.RecommendedMemoryGB(host.Inspect(cfg.DataRoot))
			return errors.New(i18n.T(cfg.Locale, "err.commit_memory", memoryGB, available, suggested))
		}
		if err := stambhaValidateMedia(dir, &profile); err != nil {
			return err
		}
		// Two profiles can refer to one external image. Serialize the disk
		// check and startup across clients before either marks its VM running.
		release, err := filelock.AcquireTimeout(ctx, filepath.Join(filepath.Dir(dir), ".disk-start.lock"), 30*time.Second, 0)
		if err != nil {
			return err
		}
		defer release()
		vms, err := d.List(ctx)
		if err != nil {
			return err
		}
		if err := checkStambhaDiskOwners(name, profile.Disk, vms); err != nil {
			return err
		}
		plan, env, qemuBinDir, qemuShareDir, err := d.launchPlan(ctx, dir, launchProfile)
		if err != nil {
			return err
		}
		sock, err := d.socketPath(dir)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
			return err
		}
		if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		qemuImg := filepath.Join(qemuBinDir, filepath.Base(stambhaQEMUImgPath))
		diskFormat, err := inspectStambhaImage(ctx, qemuImg, profile.Disk, env)
		if err != nil {
			return err
		}
		if profile.USBImage != "" {
			format, err := inspectStambhaImage(ctx, qemuImg, profile.USBImage, env)
			if err != nil {
				return err
			}
			if format != "raw" {
				return errors.New("the boot image must be RAW")
			}
		}
		bridge, err := d.planBridge(ctx, launchProfile, plan, env, sock)
		if err != nil {
			return err
		}
		args := rewriteStambhaArgs(plan.Args, launchProfile, qemuShareDir, diskFormat == "qcow2", sock, bridge)
		cfg := d.config()
		rep := host.Inspect(cfg.DataRoot)
		if profile.Accel == "whpx" && rep.WHPX != host.WHPXReady {
			return errors.New(i18n.T(cfg.Locale, "err.whpx_"+string(rep.WHPX)))
		}
		recommendedICD := ""
		if profile.HostedGPU && (profile.GPU == "" || strings.EqualFold(profile.GPU, "auto")) {
			if rec := rep.RecommendedGPU; rec != nil {
				recommendedICD = rec.VulkanICD
			}
		}
		env = applyStambhaEnv(env, qemuBinDir, launchProfile, recommendedICD)
		cmd := exec.Command(plan.Exe, args...)
		cmd.Dir, cmd.Env = plan.Dir, env
		log, err := os.OpenFile(filepath.Join(dir, "qemu.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		defer log.Close()
		cmd.Stdout, cmd.Stderr = log, log
		if profile.Restore != nil {
			if err := beginRestore(dir, &profile); err != nil {
				return err
			}
		}
		pid, err := stambhaStartProcess(cmd, dir, !launchProfile.Display)
		if err != nil {
			if profile.Restore != nil {
				profile.Restore.Started = false
				err = errors.Join(err, driver.WriteVMRecord(dir, stambhaProfileName, profile))
			}
			return err
		}
		if line, _ := vmstart.ApplyVMAffinity(cfg.Locale, rep, dir, cfg.AutoPinPCores, pid, profile.CPUs, false); line != "" && stdout != nil {
			fmt.Fprintln(stdout, line)
		}
		err = waitStambhaQMP(ctx, dir, sock, pid)
		if err == nil && bridge != nil {
			bridge.PID = uint32(pid)
			err = vmstart.StartBridge(ctx, *bridge, cmd.SysProcAttr)
		}
		if err != nil {
			if proc, probeErr := stambhaLiveProcess(dir); probeErr == nil && proc.PID == pid {
				err = errors.Join(err, proc.kill())
			}
			return fmt.Errorf("Stambha QEMU did not start: %w (see %s)", err, filepath.Join(dir, "qemu.log"))
		}
		if stdout != nil {
			fmt.Fprintf(stdout, "Started %s (PID %d)\n", name, pid)
		}
		return nil
	})
	return driver.StartResult{}, err
}

func waitStambhaQMP(ctx context.Context, dir, socket string, pid int) error {
	wait, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	for {
		proc, err := stambhaLiveProcess(dir)
		if err != nil {
			return err
		}
		if proc.PID != pid {
			return errors.New("the QEMU process exited")
		}
		conn, err := qmp.Dial(wait, "unix", socket)
		if err == nil {
			return conn.Close()
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("%w: %v", wait.Err(), err)
		case <-poll.C:
		}
	}
}

const (
	stambhaQuitWait        = 5 * time.Second
	stambhaSetupStopWait   = 20 * time.Second
	stambhaNormalStopWait  = 90 * time.Second
	stambhaPowerPulseGuard = 4 * time.Second
)

type stambhaQMPConn interface {
	qmp.Executor
	io.Closer
}

type stambhaStopOps struct {
	pid             int
	quitWait        time.Duration
	setupGraceWait  time.Duration
	normalGraceWait time.Duration
	pulseGuard      time.Duration
	resolveSocket   func() error
	dial            func(context.Context) (stambhaQMPConn, error)
	loginShutdown   func(context.Context, stambhaQMPConn) (bool, error)
	powerShutdown   func(context.Context, qmp.Executor) error
	waitExit        func(context.Context, time.Duration) error
	kill            func() error
	isStopped       func() bool
}

func stopInstallStage(dir string, profile stambhaProfile) string {
	if profile.Restore != nil {
		return InstallStageRestoring
	}
	if profile.InstallState == nil {
		return ""
	}
	switch profile.InstallState.Stage {
	case InstallStageFirstBoot, InstallStageSetupAssistant:
		if prog, err := readInstallSerialFrom(dir, profile.InstallState.LogOffset, false, false, profile.InstallState.Stage); err == nil && prog.DesktopOrLoginReady {
			return ""
		}
		return profile.InstallState.Stage
	default:
		return ""
	}
}

func (d *StambhaDriver) Stop(ctx context.Context, name string, force bool, _, stderr io.Writer) error {
	return d.withVM(name, func(dir string, proc stambhaProcess) error {
		var socket string
		return stopStambhaVM(ctx, dir, name, force, stderr, stambhaStopOps{
			pid:             proc.PID,
			quitWait:        stambhaQuitWait,
			setupGraceWait:  stambhaSetupStopWait,
			normalGraceWait: stambhaNormalStopWait,
			pulseGuard:      stambhaPowerPulseGuard,
			resolveSocket: func() error {
				var err error
				socket, err = d.socketPath(dir)
				return err
			},
			dial: func(dialCtx context.Context) (stambhaQMPConn, error) {
				return qmp.Dial(dialCtx, "unix", socket)
			},
			loginShutdown: func(shutCtx context.Context, conn stambhaQMPConn) (bool, error) {
				raw, ok := conn.(*qmp.Conn)
				if !ok {
					return false, nil
				}
				return d.requestLoginWindowShutdown(shutCtx, raw)
			},
			powerShutdown: requestStambhaShutdown,
			waitExit: func(waitCtx context.Context, timeout time.Duration) error {
				wait, cancel := context.WithTimeout(waitCtx, timeout)
				defer cancel()
				return host.WaitProcessExit(wait, uint32(proc.PID), "qemu-system-x86_64.exe")
			},
			kill: proc.kill,
			isStopped: func() bool {
				live, err := stambhaLiveProcess(dir)
				return err == nil && live.PID == 0
			},
		})
	})
}

func stopStambhaVM(ctx context.Context, dir, name string, force bool, stderr io.Writer, ops stambhaStopOps) error {
	if err := markStambhaUserStopped(dir); err != nil && stderr != nil {
		fmt.Fprintf(stderr, "record user stop for %s: %v\n", name, err)
	}
	if ops.pid == 0 {
		return nil
	}
	if ops.resolveSocket != nil {
		if err := ops.resolveSocket(); err != nil {
			return err
		}
	}
	if ops.quitWait <= 0 {
		ops.quitWait = stambhaQuitWait
	}
	if ops.setupGraceWait <= 0 {
		ops.setupGraceWait = stambhaSetupStopWait
	}
	if ops.normalGraceWait <= 0 {
		ops.normalGraceWait = stambhaNormalStopWait
	}
	if ops.powerShutdown == nil {
		ops.powerShutdown = requestStambhaShutdown
	}

	quitEngine := func() error {
		if conn, err := ops.dial(ctx); err == nil {
			_ = conn.Execute("quit", nil)
			_ = conn.Close()
			if err := ops.waitExit(ctx, ops.quitWait); err == nil {
				return nil
			}
		}
		if ops.kill != nil {
			return ops.kill()
		}
		return nil
	}

	if force {
		return quitEngine()
	}

	var stage string
	if profile, err := readStambhaProfile(dir); err == nil {
		stage = stopInstallStage(dir, profile)
	}
	switch stage {
	case InstallStageRestoring:
		if err := quitEngine(); err != nil {
			return err
		}
		if stderr != nil {
			fmt.Fprintf(stderr, "%s: installation stopped before the restore finished; start the VM again to retry\n", name)
		}
		return nil
	case InstallStageFirstBoot:
		if err := quitEngine(); err != nil {
			return err
		}
		if stderr != nil {
			fmt.Fprintf(stderr, "%s: installation stopped during the first boot\n", name)
		}
		return nil
	}

	conn, err := ops.dial(ctx)
	if err != nil {
		return err
	}
	menuHandled := false
	if ops.loginShutdown != nil {
		menuHandled, err = ops.loginShutdown(ctx, conn)
	}
	if err == nil && !menuHandled {
		err = ops.powerShutdown(ctx, conn)
	}
	_ = conn.Close()
	// Stela interprets two power-button pulses within three seconds as a
	// held hardware button. Keep the VM lock across that interval even
	// if the caller cancels or QMP cannot confirm delivery.
	if ops.pulseGuard > 0 {
		retryAfter := time.Now().Add(ops.pulseGuard)
		defer func() { time.Sleep(time.Until(retryAfter)) }()
	}
	if err != nil {
		if ops.isStopped != nil && ops.isStopped() {
			return nil
		}
		return err
	}

	if stage == InstallStageSetupAssistant {
		err = ops.waitExit(ctx, ops.setupGraceWait)
		if err == nil {
			return nil
		}
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return err
		}
		if err := quitEngine(); err != nil {
			return err
		}
		if stderr != nil {
			fmt.Fprintf(stderr, "%s: macOS did not react during Setup Assistant; the machine was switched off\n", name)
		}
		return nil
	}

	err = ops.waitExit(ctx, ops.normalGraceWait)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("macOS did not finish shutting down. Check the VM for apps that need attention or shut down from the Apple menu (%w)", err)
	}
	return err
}

func requestStambhaShutdown(ctx context.Context, conn qmp.Executor) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Stela translates system_powerdown into an SMC power-button pulse.
	// Send the three modifiers in the same input report before the pulse.
	// macOS can then perform an orderly shutdown and prompt to save work.
	keys := []string{"ctrl", "alt", "meta_l"}
	defer func() { err = errors.Join(err, qmp.ReleaseInputs(conn, keys, nil)) }()
	if err := qmp.PressKeys(conn, keys...); err != nil {
		return err
	}
	timer := time.NewTimer(650 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := conn.Execute("system_powerdown", nil); err != nil {
		return err
	}
	// Keep the modifiers down while Stela and the guest handle the pulse.
	time.Sleep(1500 * time.Millisecond)
	return nil
}

func (d *StambhaDriver) Delete(_ context.Context, name string, keepFiles bool, _, _ io.Writer) error {
	return d.withVM(name, func(dir string, proc stambhaProcess) error {
		if proc.PID != 0 {
			return errors.New("stop the Stambha VM before deleting it")
		}
		if keepFiles {
			if err := os.Remove(filepath.Join(dir, driver.OwnerMarkerFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return os.Remove(filepath.Join(dir, stambhaProfileName))
		}
		profile, err := readStambhaProfile(dir)
		if err != nil {
			return err
		}
		if err := ensureStambhaMediaOutsideStage(dir, profile); err != nil {
			return err
		}
		// Media and disks are references. Deleting a VM removes only its profile and staged boot files.
		if err := os.RemoveAll(filepath.Join(dir, stambhaStagedMediaDir)); err != nil {
			return err
		}
		for _, file := range []string{"serial.log", "qemu.log", "uefi-vars.fd", "stambha-process.json", driver.OwnerMarkerFile} {
			if err := os.Remove(filepath.Join(dir, file)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if sock, err := d.socketPath(dir); err == nil {
			if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return os.Remove(filepath.Join(dir, stambhaProfileName))
	})
}

func (d *StambhaDriver) ReadLogs(_ context.Context, name string, serial bool) (string, error) {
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
