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
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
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
	VMMPath              string
	ResolveVMMPath       func() (string, error)
	Launcher             vmmdriver.Launcher
	ReadyTimeout         time.Duration
	ACPIShutdownTimeout  time.Duration
	ForceShutdownTimeout time.Duration
}

// NewDriver constructs an Android guest driver backed by reims-vmm.
func (o Options) NewDriver() *Driver {
	return &Driver{
		opts:     o,
		sessions: make(map[string]*androidSession),
		lastExit: make(map[string]vmmdriver.ExitStatus),
		vmLocks:  make(map[string]*sync.Mutex),
	}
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

type androidSession struct {
	name      string
	client    *vmmdriver.ControlClient
	adbPort   int
	logCloser io.Closer
}

// Driver implements driver.Driver, driver.CreatePlanProvider, driver.LogDriver,
// driver.ConsoleDriver, and driver.DriverMetadata for Android x86_64 VMs on WHP.
type Driver struct {
	opts     Options
	mu       sync.Mutex
	sessions map[string]*androidSession
	lastExit map[string]vmmdriver.ExitStatus
	vmLocks  map[string]*sync.Mutex
}

var (
	_ driver.Driver             = (*Driver)(nil)
	_ driver.CreatePlanProvider = (*Driver)(nil)
	_ driver.LogDriver          = (*Driver)(nil)
	_ driver.ConsoleDriver      = (*Driver)(nil)
	_ driver.DriverMetadata     = (*Driver)(nil)
)

func (d *Driver) ID() string {
	if id := strings.TrimSpace(d.opts.DriverID); id != "" {
		return id
	}
	if d.opts.DriverIDFunc != nil {
		if id := strings.TrimSpace(d.opts.DriverIDFunc()); id != "" {
			return id
		}
	}
	return DriverID
}

func (d *Driver) lockVM(name string) func() {
	key := strings.ToLower(strings.TrimSpace(name))
	d.mu.Lock()
	if d.vmLocks == nil {
		d.vmLocks = make(map[string]*sync.Mutex)
	}
	l := d.vmLocks[key]
	if l == nil {
		l = &sync.Mutex{}
		d.vmLocks[key] = l
	}
	d.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// HasActiveSessions reports whether at least one Android VM child process is live.
func (d *Driver) HasActiveSessions() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, s := range d.sessions {
		if s == nil || s.client == nil {
			continue
		}
		select {
		case <-s.client.Done():
		default:
			return true
		}
	}
	return false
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

// Close terminates all active reims-vmm child processes tracked by this driver.
func (d *Driver) Close() {
	d.mu.Lock()
	active := make([]*androidSession, 0, len(d.sessions))
	for k, s := range d.sessions {
		active = append(active, s)
		delete(d.sessions, k)
	}
	d.mu.Unlock()
	for _, s := range active {
		if s.client != nil {
			_ = s.client.Kill()
			<-s.client.Done()
		}
		if s.logCloser != nil {
			_ = s.logCloser.Close()
		}
	}
}

// ADB returns an ADBClient bound to this driver's DataRoot.
func (d *Driver) ADB() *ADBClient {
	return &ADBClient{DataRoot: d.dataRoot()}
}

func (d *Driver) dataRoot() string {
	if d.opts.DataRoot == nil {
		return ""
	}
	return strings.TrimSpace(d.opts.DataRoot())
}

func (d *Driver) vmsRoot() string {
	root := d.dataRoot()
	if root == "" {
		return ""
	}
	return filepath.Join(root, filepath.FromSlash(VMRoot))
}

func (d *Driver) resolveVMMExe() (string, error) {
	if p := strings.TrimSpace(d.opts.VMMPath); p != "" {
		return p, nil
	}
	if d.opts.ResolveVMMPath != nil {
		if p, err := d.opts.ResolveVMMPath(); err == nil && strings.TrimSpace(p) != "" {
			return strings.TrimSpace(p), nil
		}
	}
	if root := d.dataRoot(); root != "" {
		if inst, err := rt.ResolveForKind(&config.Config{DataRoot: root}, rt.ReimsVMMKind); err == nil && inst != nil {
			if ctl := strings.TrimSpace(inst.ControlPath()); ctl != "" {
				return ctl, nil
			}
		}
	}
	if d.opts.Launcher != nil {
		return "reims-vmm.exe", nil
	}
	return "", fmt.Errorf("reims-vmm runtime is not installed (expected runtime kind %q)", rt.ReimsVMMKind)
}

func (d *Driver) resolveFirmware(opts map[string]any) (code, vars string) {
	code = strOpt(opts, "firmware_code")
	vars = strOpt(opts, "firmware_vars")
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
	root := d.vmsRoot()
	if root == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []driver.VMInfo
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		vmDir := filepath.Join(root, entry.Name())
		if !d.isOwnedDir(vmDir) {
			continue
		}
		cfg, err := readAndroidConfig(vmDir, entry.Name())
		if err != nil {
			continue
		}
		out = append(out, d.buildVMInfo(cfg, vmDir))
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func (d *Driver) Show(ctx context.Context, name string) (driver.VMInfo, error) {
	if err := ctx.Err(); err != nil {
		return driver.VMInfo{}, err
	}
	cfg, vmDir, err := d.findOwnedVM(name)
	if err != nil {
		return driver.VMInfo{}, err
	}
	return d.buildVMInfo(cfg, vmDir), nil
}

func (d *Driver) Start(ctx context.Context, req driver.StartRequest) (driver.StartResult, error) {
	unlock := d.lockVM(req.Ref.Name)
	defer unlock()

	cfg, vmDir, err := d.findOwnedVM(req.Ref.Name)
	if err != nil {
		return driver.StartResult{}, err
	}
	key := strings.ToLower(cfg.Name)
	if existing := d.getSession(cfg.Name); existing != nil && existing.client != nil {
		select {
		case <-existing.client.Done():
		default:
			return driver.StartResult{}, nil
		}
	}
	exe, err := d.resolveVMMExe()
	if err != nil {
		return driver.StartResult{}, err
	}
	disks := []vmmdriver.DiskConfig{{Path: cfg.MediaPath, ReadOnly: true}}
	if cfg.DataDiskPath != "" {
		if !isFile(cfg.DataDiskPath) {
			return driver.StartResult{}, fmt.Errorf("persistent data disk %q is missing; restore the file or recreate the VM", cfg.DataDiskPath)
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
	args := vmmdriver.BuildBootArgs(vmmCfg, filepath.Join(vmDir, serialLogFilename))
	launcher := d.opts.Launcher
	if launcher == nil {
		launcher = vmmdriver.DefaultLauncher()
	}
	proc, err := launcher.Launch(ctx, exe, args)
	if err != nil {
		return driver.StartResult{}, fmt.Errorf("launch reims-vmm for Android %s: %w", cfg.Name, err)
	}

	var stderrSink io.Writer = req.Stderr
	var logCloser io.Closer
	if f, err := os.OpenFile(filepath.Join(vmDir, vmmLogFilename), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644); err == nil {
		logCloser = f
		if stderrSink != nil {
			stderrSink = io.MultiWriter(f, stderrSink)
		} else {
			stderrSink = f
		}
	}
	timeout := d.opts.ReadyTimeout
	if timeout <= 0 {
		timeout = defaultReadyTimeout
	}
	readyCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	sess := &androidSession{name: cfg.Name, adbPort: adbPort, logCloser: logCloser}
	client, _, startErr := vmmdriver.StartControlClient(readyCtx, proc, func(st vmmdriver.ExitStatus) {
		d.mu.Lock()
		if cur := d.sessions[key]; cur == sess {
			delete(d.sessions, key)
		}
		d.lastExit[key] = st
		d.mu.Unlock()
		if logCloser != nil {
			_ = logCloser.Close()
		}
	}, stderrSink)
	if startErr != nil {
		if logCloser != nil {
			_ = logCloser.Close()
		}
		return driver.StartResult{}, startErr
	}
	d.mu.Lock()
	sess.client = client
	d.sessions[key] = sess
	delete(d.lastExit, key)
	d.mu.Unlock()
	return driver.StartResult{}, nil
}

func (d *Driver) Stop(ctx context.Context, name string, force bool, _, _ io.Writer) error {
	unlock := d.lockVM(name)
	defer unlock()
	cfg, _, err := d.findOwnedVM(name)
	if err != nil {
		return err
	}
	return d.stopSessionLocked(ctx, cfg.Name, force)
}

func (d *Driver) stopSessionLocked(ctx context.Context, name string, force bool) error {
	sess := d.getSession(name)
	if sess == nil || sess.client == nil {
		return nil
	}
	if !force {
		return sess.client.ShutdownGraceful(ctx, d.opts.ACPIShutdownTimeout, d.opts.ForceShutdownTimeout)
	}
	return sess.client.ShutdownForce(ctx, d.opts.ForceShutdownTimeout)
}

func (d *Driver) Delete(ctx context.Context, name string, keepFiles bool, _, _ io.Writer) error {
	if !reVMName.MatchString(strings.TrimSpace(name)) {
		return fmt.Errorf("invalid Android VM name %q", name)
	}
	unlock := d.lockVM(name)
	defer unlock()

	cfg, vmDir, err := d.findOwnedVM(name)
	if err != nil {
		return err
	}
	dataRoot := d.dataRoot()
	root := filepath.Join(dataRoot, filepath.FromSlash(VMRoot))
	if dataRoot == "" || !isPathWithinRoot(vmDir, root) {
		return fmt.Errorf("refusing to delete Android VM directory %q outside %q", vmDir, root)
	}
	// Anchor removal under the configured data folder even if a directory
	// component is replaced by a link while the VM is stopping.
	data, err := os.OpenRoot(dataRoot)
	if err != nil {
		return err
	}
	defer data.Close()
	// Even a relative link to another directory inside DataRoot must not
	// turn that directory into the Android deletion root.
	for _, component := range []string{"vms", filepath.FromSlash(VMRoot)} {
		if info, err := data.Lstat(component); err != nil || !info.IsDir() {
			return fmt.Errorf("refusing to delete through unverified VM root %q", root)
		}
	}
	vms, err := data.OpenRoot(filepath.FromSlash(VMRoot))
	if err != nil {
		return err
	}
	defer vms.Close()
	dir := filepath.Base(vmDir)
	before, err := vms.Lstat(dir)
	if err != nil || !before.IsDir() {
		return fmt.Errorf("cannot verify Android VM directory %q", vmDir)
	}
	if err := d.stopSessionLocked(ctx, cfg.Name, true); err != nil {
		return err
	}
	if current, err := vms.Lstat(dir); err != nil || !os.SameFile(before, current) || !d.isOwnedDir(vmDir) {
		return fmt.Errorf("Android VM directory %q changed during shutdown", vmDir)
	}
	if !keepFiles {
		return vms.RemoveAll(dir)
	}
	for _, file := range []string{configFilename, driver.OwnerMarkerFile} {
		if err := vms.Remove(filepath.Join(dir, file)); err != nil {
			return err
		}
	}
	return nil
}

func (d *Driver) ReadLogs(ctx context.Context, name string, serial bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	_, vmDir, err := d.findOwnedVM(name)
	if err != nil {
		return "", err
	}
	file := vmmLogFilename
	if serial {
		file = serialLogFilename
	}
	raw, err := os.ReadFile(filepath.Join(vmDir, file))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return string(raw), nil
}

func (d *Driver) ConsoleScreenshot(ctx context.Context, name string, req driver.ConsoleScreenshotRequest) (driver.ConsoleScreenshotResult, error) {
	sess := d.getSession(name)
	if sess == nil || sess.client == nil {
		return driver.ConsoleScreenshotResult{}, fmt.Errorf("Android VM %q is not running", name)
	}
	return sess.client.ConsoleScreenshot(ctx, req)
}

func (d *Driver) ConsolePointer(ctx context.Context, name string, req driver.ConsolePointerRequest) error {
	sess := d.getSession(name)
	if sess == nil || sess.client == nil {
		return fmt.Errorf("Android VM %q is not running", name)
	}
	return sess.client.ConsolePointer(ctx, req)
}

func (d *Driver) ConsoleKey(ctx context.Context, name string, req driver.ConsoleKeyRequest) error {
	sess := d.getSession(name)
	if sess == nil || sess.client == nil {
		return fmt.Errorf("Android VM %q is not running", name)
	}
	return sess.client.ConsoleKey(ctx, req)
}

func (d *Driver) ConsoleType(ctx context.Context, name, text string) (int, error) {
	sess := d.getSession(name)
	if sess == nil || sess.client == nil {
		return 0, fmt.Errorf("Android VM %q is not running", name)
	}
	return sess.client.ConsoleType(ctx, text)
}

func (d *Driver) getSession(name string) *androidSession {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sessions[strings.ToLower(strings.TrimSpace(name))]
}

func (d *Driver) isOwnedDir(vmDir string) bool {
	if _, err := os.Stat(filepath.Join(vmDir, driver.OwnerMarkerFile)); err != nil {
		return false
	}
	return driver.ReadOwnerDriver(vmDir) == d.ID()
}

func (d *Driver) findOwnedVM(name string) (androidConfig, string, error) {
	target := strings.TrimSpace(name)
	if target == "" {
		return androidConfig{}, "", errors.New("VM name is required")
	}
	root := d.vmsRoot()
	if root == "" {
		return androidConfig{}, "", errors.New("data root is not configured")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return androidConfig{}, "", fmt.Errorf("Android VM %q not found", name)
	}
	var fallback androidConfig
	var fallbackDir string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		vmDir := filepath.Join(root, e.Name())
		if !d.isOwnedDir(vmDir) {
			continue
		}
		cfg, err := readAndroidConfig(vmDir, e.Name())
		if err != nil {
			continue
		}
		if cfg.Name == target {
			return cfg, vmDir, nil
		}
		if fallbackDir == "" && (strings.EqualFold(cfg.Name, target) || strings.EqualFold(e.Name(), target)) {
			fallback, fallbackDir = cfg, vmDir
		}
	}
	if fallbackDir != "" {
		return fallback, fallbackDir, nil
	}
	return androidConfig{}, "", fmt.Errorf("Android VM %q not found", name)
}

func (d *Driver) buildVMInfo(cfg androidConfig, vmDir string) driver.VMInfo {
	sess := d.getSession(cfg.Name)
	running := false
	if sess != nil && sess.client != nil {
		select {
		case <-sess.client.Done():
		default:
			running = true
		}
	}
	state := "stopped"
	ready := false
	var endpoints []driver.VMEndpoint
	if running {
		state = "running"
		ready = true
		if hostPort := sess.client.AssignedSSHPort(sess.adbPort); hostPort > 0 {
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

func isPathWithinRoot(path, root string) bool {
	absPath, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return false
	}
	absRoot, err := filepath.Abs(strings.TrimSpace(root))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absPath)
	return err == nil && rel != "." && filepath.IsLocal(rel)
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

func strOpt(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func intOpt(m map[string]any, key string) (int, bool, error) {
	if m == nil {
		return 0, false, nil
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return 0, false, nil
	}
	switch v := raw.(type) {
	case int:
		return v, true, nil
	case int64:
		return int(v), true, nil
	case float64:
		if float64(int(v)) != v {
			return 0, true, errors.New("not an integer")
		}
		return int(v), true, nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		return n, true, err
	default:
		return 0, true, errors.New("not an integer")
	}
}

func boolOpt(m map[string]any, key string) (bool, bool, error) {
	if m == nil {
		return false, false, nil
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return false, false, nil
	}
	switch v := raw.(type) {
	case bool:
		return v, true, nil
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(v))
		return b, true, err
	default:
		return false, true, errors.New("not a boolean")
	}
}
