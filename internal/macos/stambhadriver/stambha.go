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
)

var (
	stambhaName        = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)
	stambhaPCIDeviceID = regexp.MustCompile(`^[0-9a-fA-F]{4}:[0-9a-fA-F]{4}$`)
)

type StambhaDriver struct {
	config func() config.Config
	images driver.ConsoleFrameImages
}

var (
	_ driver.Driver    = (*StambhaDriver)(nil)
	_ driver.LogDriver = (*StambhaDriver)(nil)
)

func StambhaRuntimeFiles() []string {
	return []string{stambhaEnginePath, stambhaQEMUPath, stambhaQEMUImgPath, stambhaEFIPath, stambhaFirmwareCode, stambhaFirmwareVars}
}

type stambhaProfile struct {
	BootVolume string `json:"boot_volume,omitempty"`
	USBImage   string `json:"usb_image,omitempty"`
	Disk       string `json:"raw_disk,omitempty"`
	MemoryMiB  int    `json:"memory_mib"`
	CPUs       int    `json:"cpus"`
	Display    bool   `json:"display"`
	Accel      string `json:"accelerator,omitempty"`
	MediaBus   string `json:"media_bus,omitempty"`
	HostedGPU  bool   `json:"hosted_gpu,omitempty"`
	GPU        string `json:"gpu,omitempty"`
	StelaArgs  string `json:"stela_args,omitempty"`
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

func (d *StambhaDriver) CreateSchema() *plugin.SettingsSchema {
	minCPUs, maxCPUs := float64(1), float64(64)
	return &plugin.SettingsSchema{Scope: "vm", Order: []string{"boot_volume", "usb_image", "media_bus", "raw_disk", "memory", "cpus", "accelerator", "hosted_gpu", "gpu", "display", "stela_args"},
		Properties: map[string]plugin.SettingProperty{
			"boot_volume": {Type: "string", Title: plugin.LocalizedText{ZhCN: "启动介质目录", EnUS: "Boot media directory"}},
			"usb_image":   {Type: "string", Title: plugin.LocalizedText{ZhCN: "USB 镜像（RAW）", EnUS: "USB image (RAW)"}},
			"media_bus":   {Type: "string", Title: plugin.LocalizedText{ZhCN: "启动镜像总线", EnUS: "Boot image bus"}, Default: "usb", Enum: []string{"usb", "nvme"}},
			"raw_disk":    {Type: "string", Title: plugin.LocalizedText{ZhCN: "可写虚拟磁盘（RAW / QCOW2）", EnUS: "Writable virtual disk (RAW / QCOW2)"}},
			"memory":      {Type: "string", Title: plugin.LocalizedText{ZhCN: "内存", EnUS: "Memory"}, Default: "16G"},
			"cpus":        {Type: "integer", Title: plugin.LocalizedText{ZhCN: "执行核心数", EnUS: "CPU cores"}, Default: 8, Minimum: &minCPUs, Maximum: &maxCPUs},
			"accelerator": {Type: "string", Title: plugin.LocalizedText{ZhCN: "CPU 加速后端", EnUS: "CPU accelerator"}, Default: "whpx", Enum: []string{"tcg", "whpx"}},
			"hosted_gpu":  {Type: "boolean", Title: plugin.LocalizedText{ZhCN: "托管 Reims Metal 显卡加速", EnUS: "Hosted Reims Metal GPU acceleration"}, Default: true},
			"gpu":         {Type: "string", Title: plugin.LocalizedText{ZhCN: "显卡选择器（auto / VID:DID / ICD）", EnUS: "GPU selector (auto / VID:DID / ICD)"}, Default: "auto"},
			"display":     {Type: "boolean", Title: plugin.LocalizedText{ZhCN: "显示窗口", EnUS: "Display window"}, Default: true},
			"stela_args":  {Type: "string", Title: plugin.LocalizedText{ZhCN: "附加 Stambha 启动参数", EnUS: "Extra Stambha boot arguments"}},
		},
	}
}

func (d *StambhaDriver) SettingsSchema() *plugin.SettingsSchema { return d.CreateSchema() }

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
		plan, env, qemuBinDir, qemuShareDir, err := d.launchPlan(ctx, dir, profile)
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
		args := rewriteStambhaArgs(plan.Args, profile, qemuShareDir, diskFormat == "qcow2", sock)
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
		env = applyStambhaEnv(env, qemuBinDir, profile, recommendedICD)
		cmd := exec.Command(plan.Exe, args...)
		cmd.Dir, cmd.Env = plan.Dir, env
		log, err := os.OpenFile(filepath.Join(dir, "qemu.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		defer log.Close()
		cmd.Stdout, cmd.Stderr = log, log
		pid, err := stambhaStartProcess(cmd, dir)
		if err != nil {
			return err
		}
		if line, _ := vmstart.ApplyVMAffinity(cfg.Locale, rep, dir, cfg.AutoPinPCores, pid, profile.CPUs, false); line != "" && stdout != nil {
			fmt.Fprintln(stdout, line)
		}
		if err := waitStambhaQMP(ctx, dir, sock, pid); err != nil {
			if proc, probeErr := stambhaLiveProcess(dir); probeErr == nil && proc.PID == pid {
				_ = proc.kill()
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

func (d *StambhaDriver) Stop(ctx context.Context, name string, force bool, _, _ io.Writer) error {
	return d.withVM(name, func(dir string, proc stambhaProcess) error {
		if proc.PID == 0 {
			return nil
		}
		socket, err := d.socketPath(dir)
		if err != nil {
			return err
		}
		if force {
			if conn, err := qmp.Dial(ctx, "unix", socket); err == nil {
				_ = conn.Execute("quit", nil)
				_ = conn.Close()
				wait, cancel := context.WithTimeout(ctx, 5*time.Second)
				err = host.WaitProcessExit(wait, uint32(proc.PID), "qemu-system-x86_64.exe")
				cancel()
				if err == nil {
					return nil
				}
			}
			return proc.kill()
		}
		conn, err := qmp.Dial(ctx, "unix", socket)
		if err != nil {
			return err
		}
		menuHandled, err := d.requestLoginWindowShutdown(ctx, conn)
		if err == nil && !menuHandled {
			err = requestStambhaShutdown(ctx, conn)
		}
		_ = conn.Close()
		// Stela interprets two power-button pulses within three seconds as a
		// held hardware button. Keep the VM lock across that interval even
		// if the caller cancels or QMP cannot confirm delivery.
		retryAfter := time.Now().Add(4 * time.Second)
		defer func() { time.Sleep(time.Until(retryAfter)) }()
		if err != nil {
			if live, checkErr := stambhaLiveProcess(dir); checkErr == nil && live.PID == 0 {
				return nil
			}
			return err
		}
		wait, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		err = host.WaitProcessExit(wait, uint32(proc.PID), "qemu-system-x86_64.exe")
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("macOS did not finish shutting down. Check the VM for apps that need attention or shut down from the Apple menu (%w)", err)
		}
		return err
	})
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
