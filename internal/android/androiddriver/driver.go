package androiddriver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/linux/driverutil"
	"github.com/Nwflower/reims-go/internal/linux/vmmdriver"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

const (
	// DriverID is the canonical plugin driver ID for the Android WHP driver.
	DriverID = "reims.driver.android"
	// VMRoot is the isolated relative directory under DataRoot for Android VMs.
	VMRoot = "vms/android"

	configFilename      = "reims-android.json"
	serialLogFilename   = "serial.log"
	vmmLogFilename      = "vmm.log"
	dataDiskFilename    = "data.img"
	nvramVarsFilename   = "OVMF_VARS.fd"
	defaultCPUs         = 4
	defaultMemoryMiB    = 3072
	defaultDataDiskGB   = 8
	defaultADBPort      = 5555
	defaultDisplayW     = 1280
	defaultDisplayH     = 768
	minCPUs             = 1
	maxCPUs             = 8
	minMemoryMiB        = 1024
	maxMemoryMiB        = 65536
	maxDataDiskGB       = 256
	defaultReadyTimeout = 20 * time.Second
)

var reVMName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Options configures an Android WHP Driver instance.
type Options struct {
	DriverID             string
	DriverIDFunc         func() string
	DataRoot             func() string
	ADBExecutable        string
	ADBServerAddr        string
	VMMPath              string
	ResolveVMMPath       func() (string, error)
	Launcher             vmmdriver.Launcher
	ReadyTimeout         time.Duration
	ACPIShutdownTimeout  time.Duration
	ForceShutdownTimeout time.Duration
}

// NewDriver constructs an Android guest driver backed by reims-vmm.
func (o Options) NewDriver() *Driver {
	return &Driver{opts: o}
}

type androidConfig struct {
	Schema       int                      `json:"schema"`
	Name         string                   `json:"name"`
	Distro       string                   `json:"distro,omitempty"`
	Version      string                   `json:"version,omitempty"`
	Arch         string                   `json:"arch,omitempty"`
	CreatedAt    string                   `json:"created_at,omitempty"`
	CPUs         int                      `json:"cpus"`
	MemoryMiB    int                      `json:"memory_mib"`
	MediaPath    string                   `json:"media_path"`
	DataDiskPath string                   `json:"data_disk_path,omitempty"`
	DataDiskGB   int                      `json:"data_disk_gb,omitempty"`
	FirmwareCode string                   `json:"firmware_code"`
	FirmwareVars string                   `json:"firmware_vars,omitempty"`
	ADBPort      int                      `json:"adb_port"`
	Display      *vmmdriver.DisplayConfig `json:"display,omitempty"`
}

// Driver implements driver.Driver, driver.CreatePlanProvider, driver.LogDriver,
// driver.ConsoleDriver, and driver.DriverMetadata for Android x86_64 VMs on WHP.
type Driver struct {
	opts Options
	vmmdriver.Sessions
	vmLocks driverutil.VMLocks
}

var (
	_ driver.Driver             = (*Driver)(nil)
	_ driver.CreatePlanProvider = (*Driver)(nil)
	_ driver.LogDriver          = (*Driver)(nil)
	_ driver.ConsoleDriver      = (*Driver)(nil)
	_ driver.DriverMetadata     = (*Driver)(nil)
)

func (d *Driver) ID() string {
	return driverutil.DriverID(d.opts.DriverID, d.opts.DriverIDFunc, DriverID)
}

func (d *Driver) DisplayName() plugin.LocalizedText {
	return plugin.LocalizedText{ZhCN: "Android (reims-vmm)", EnUS: "Android (reims-vmm)"}
}

func (d *Driver) RuntimeKind() string     { return rt.ReimsVMMKind }
func (d *Driver) RuntimeAPIRange() string { return "^1.0.0" }
func (d *Driver) ConsoleEndpoint() string { return driver.ConsoleEndpointDriver }
func (d *Driver) PasteCombo() string      { return "ctrl+v" }
func (d *Driver) Keymap() string          { return "evdev" }

func (d *Driver) Capabilities() []string {
	return []string{
		driver.CapHosted,
		driver.CapConsole,
		driver.CapADB,
		driver.CapUEFIISO,
		driver.CapCreatePlan,
	}
}

// ADB returns an ADBClient bound to this driver's DataRoot.
func (d *Driver) ADB() *ADBClient {
	return &ADBClient{DataRoot: d.dataRoot(), ExePath: d.opts.ADBExecutable, ServerAddr: d.opts.ADBServerAddr}
}

func (d *Driver) dataRoot() string { return driverutil.DataRoot(d.opts.DataRoot) }

func (d *Driver) vmsRoot() string { return driverutil.VMRoot(d.dataRoot(), VMRoot) }

func (d *Driver) resolveVMMExe() (string, error) {
	// Android treats a missing optional resolver as a hint to try the installed runtime.
	resolve := func() (string, error) {
		if d.opts.ResolveVMMPath != nil {
			if p, err := d.opts.ResolveVMMPath(); err == nil {
				return p, nil
			}
		}
		return "", nil
	}
	return vmmdriver.ResolveExecutable(d.opts.VMMPath, resolve, d.dataRoot, d.opts.Launcher)
}

func (d *Driver) resolveFirmware(opts map[string]any) (code, vars string) {
	code = driverutil.StringOpt(opts, "firmware_code")
	vars = driverutil.StringOpt(opts, "firmware_vars")
	if root := d.dataRoot(); root != "" {
		if code == "" {
			cand := filepath.Join(root, "images", "ovmf-debian", "OVMF_CODE_4M.fd")
			if isFile(cand) {
				code = cand
			}
		}
		if vars == "" {
			cand := filepath.Join(root, "images", "ovmf-debian", "OVMF_VARS_4M.fd")
			if isFile(cand) {
				vars = cand
			}
		}
	}
	return code, vars
}

func (d *Driver) List(ctx context.Context) ([]driver.VMInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return driverutil.Inventory(d.vmsRoot(), d.isOwnedDir, readAndroidConfig, d.buildVMInfo)
}

func (d *Driver) Show(ctx context.Context, name string) (driver.VMInfo, error) {
	return driverutil.Show(ctx, name, d.findOwnedVM, d.buildVMInfo)
}

func (d *Driver) Start(ctx context.Context, req driver.StartRequest) (driver.StartResult, error) {
	return vmmdriver.StartVM(req.Ref.Name, &d.vmLocks, d.findOwnedVM, func(cfg androidConfig, vmDir string) error {
		if d.getSession(cfg.Name).Running() {
			return nil
		}
		exe, err := d.resolveVMMExe()
		if err != nil {
			return err
		}
		disks := []vmmdriver.DiskConfig{{Path: cfg.MediaPath, ReadOnly: true}}
		if cfg.DataDiskPath != "" {
			if !isFile(cfg.DataDiskPath) {
				return fmt.Errorf("persistent data disk %q is missing; restore the file or recreate the VM", cfg.DataDiskPath)
			}
			disks = append(disks, vmmdriver.DiskConfig{Path: cfg.DataDiskPath, ReadOnly: false})
		}
		adbPort := cfg.ADBPort
		if adbPort <= 0 {
			adbPort = defaultADBPort
		}
		vmmCfg := vmmdriver.VMConfig{
			Schema:    1,
			Name:      cfg.Name,
			CPUs:      cfg.CPUs,
			MemoryMiB: cfg.MemoryMiB,
			Boot: vmmdriver.BootConfig{
				FirmwareCode: cfg.FirmwareCode,
				FirmwareVars: cfg.FirmwareVars,
			},
			Disks:   disks,
			Net:     vmmdriver.NetConfig{Enabled: true, ADBPort: adbPort},
			Display: cfg.Display,
		}

		timeout := d.opts.ReadyTimeout
		if timeout <= 0 {
			timeout = defaultReadyTimeout
		}
		return d.Launch(ctx, d.opts.Launcher, exe, vmDir, vmmCfg, adbPort, req.Stderr, timeout, nil)
	})
}

func (d *Driver) Stop(ctx context.Context, name string, force bool, _, _ io.Writer) error {
	unlock := d.vmLocks.Lock(name)
	defer unlock()
	cfg, _, err := d.findOwnedVM(name)
	if err != nil {
		return err
	}
	return d.stopSessionLocked(ctx, cfg.Name, force)
}

func (d *Driver) stopSessionLocked(ctx context.Context, name string, force bool) error {
	sess := d.getSession(name)
	if sess == nil || sess.Client() == nil {
		return nil
	}
	if !force {
		return sess.Client().ShutdownGraceful(ctx, d.opts.ACPIShutdownTimeout, d.opts.ForceShutdownTimeout)
	}
	return sess.Client().ShutdownForce(ctx, d.opts.ForceShutdownTimeout)
}

func (d *Driver) Delete(ctx context.Context, name string, keepFiles bool, _, _ io.Writer) error {
	if !reVMName.MatchString(strings.TrimSpace(name)) {
		return fmt.Errorf("invalid Android VM name %q", name)
	}
	unlock := d.vmLocks.Lock(name)
	defer unlock()

	cfg, vmDir, err := d.findOwnedVM(name)
	if err != nil {
		return err
	}
	return driverutil.DeleteVM(d.dataRoot(), VMRoot, vmDir, configFilename, d.isOwnedDir, keepFiles, func() error {
		return d.stopSessionLocked(ctx, cfg.Name, true)
	})
}

func (d *Driver) ReadLogs(ctx context.Context, name string, serial bool) (string, error) {
	file := vmmLogFilename
	if serial {
		file = serialLogFilename
	}
	return driverutil.ReadLogs(ctx, name, file, d.findOwnedVM)
}

func (d *Driver) ConsoleScreenshot(ctx context.Context, name string, req driver.ConsoleScreenshotRequest) (driver.ConsoleScreenshotResult, error) {
	sess := d.getSession(name)
	if sess == nil || sess.Client() == nil {
		return driver.ConsoleScreenshotResult{}, fmt.Errorf("Android VM %q is not running", name)
	}
	return sess.Client().ConsoleScreenshot(ctx, req)
}

func (d *Driver) ConsolePointer(ctx context.Context, name string, req driver.ConsolePointerRequest) error {
	sess := d.getSession(name)
	if sess == nil || sess.Client() == nil {
		return fmt.Errorf("Android VM %q is not running", name)
	}
	return sess.Client().ConsolePointer(ctx, req)
}

func (d *Driver) ConsoleKey(ctx context.Context, name string, req driver.ConsoleKeyRequest) error {
	sess := d.getSession(name)
	if sess == nil || sess.Client() == nil {
		return fmt.Errorf("Android VM %q is not running", name)
	}
	return sess.Client().ConsoleKey(ctx, req)
}

func (d *Driver) ConsoleType(ctx context.Context, name, text string) (int, error) {
	sess := d.getSession(name)
	if sess == nil || sess.Client() == nil {
		return 0, fmt.Errorf("Android VM %q is not running", name)
	}
	return sess.Client().ConsoleType(ctx, text)
}

func (d *Driver) getSession(name string) *vmmdriver.Session {
	sess, _, _ := d.Lookup(name)
	return sess
}

func (d *Driver) isOwnedDir(vmDir string) bool { return driverutil.Owned(vmDir, d.ID) }

func (d *Driver) findOwnedVM(name string) (androidConfig, string, error) {
	root := d.vmsRoot()
	if root == "" && strings.TrimSpace(name) != "" {
		return androidConfig{}, "", errors.New("data root is not configured")
	}
	return driverutil.FindVM(root, d.isOwnedDir, name, "Android", readAndroidConfig, func(c androidConfig) string { return c.Name })
}

func (d *Driver) buildVMInfo(cfg androidConfig, vmDir string) driver.VMInfo {
	sess := d.getSession(cfg.Name)
	running := sess.Running()
	state := "stopped"
	ready := false
	var endpoints []driver.VMEndpoint
	if running {
		state = "running"
		ready = true
		if hostPort := sess.Client().AssignedSSHPort(sess.GuestPort); hostPort > 0 {
			ep := driver.VMEndpoint{
				Kind:   driver.EndpointADB,
				Serial: fmt.Sprintf("127.0.0.1:%d", hostPort),
				Ready:  true,
			}
			if driver.ValidateEndpoint(ep) == nil {
				endpoints = append(endpoints, ep)
			}
		}
	}
	headless := cfg.Display == nil || !cfg.Display.Window
	return driver.VMInfo{
		Name:         cfg.Name,
		DriverID:     d.ID(),
		DriverName:   d.DisplayName().EnUS,
		State:        state,
		Headless:     headless,
		CPUs:         cfg.CPUs,
		Memory:       fmt.Sprintf("%dM", cfg.MemoryMiB),
		DiskPath:     cfg.DataDiskPath,
		Directory:    vmDir,
		Network:      true,
		Capabilities: d.Capabilities(),
		DriverData: map[string]any{
			"cpus":           cfg.CPUs,
			"memory_mib":     cfg.MemoryMiB,
			"window_enabled": !headless,
			"media_path":     cfg.MediaPath,
			"data_disk_gb":   cfg.DataDiskGB,
			"console_kind":   "virtio-gpu",
			"firmware_code":  cfg.FirmwareCode,
		},
		GuestOS: &driver.GuestOSInfo{
			Family:  driver.GuestFamilyAndroid,
			Distro:  cfg.Distro,
			Version: cfg.Version,
			Arch:    "amd64",
		},
		Phase:     driver.PhaseNormal,
		Ready:     &ready,
		Endpoints: endpoints,
	}
}

func readAndroidConfig(vmDir, fallback string) (androidConfig, error) {
	raw, err := os.ReadFile(filepath.Join(vmDir, configFilename))
	if err != nil {
		return androidConfig{}, err
	}
	var cfg androidConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return androidConfig{}, err
	}
	if cfg.Name == "" {
		cfg.Name = fallback
	}
	return cfg, nil
}

func isFile(path string) bool {
	info, err := os.Stat(strings.TrimSpace(path))
	return err == nil && !info.IsDir()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
