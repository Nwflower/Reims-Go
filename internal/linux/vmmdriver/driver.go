package vmmdriver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// Options configures a reims-vmm Linux Driver instance.
type Options struct {
	DriverID             string
	DriverIDFunc         func() string
	DataRoot             func() string
	VMMPath              string
	ResolveVMMPath       func() (string, error)
	Launcher             Launcher
	ReadyTimeout         time.Duration
	ACPIShutdownTimeout  time.Duration
	ForceShutdownTimeout time.Duration
	OnExit               func(vmName string, status ExitStatus)
}

// NewDriver constructs a reims-vmm Linux guest driver from opts.
func (o Options) NewDriver() *Driver {
	return &Driver{
		opts:     o,
		sessions: make(map[string]*vmSession),
		lastExit: make(map[string]ExitStatus),
		vmLocks:  make(map[string]*sync.Mutex),
	}
}

type vmSession struct {
	name      string
	client    *ControlClient
	guestSSH  int
	startedAt time.Time
	logCloser io.Closer
}

// Driver implements driver.Driver, driver.CreatePlanProvider, and
// driver.LogDriver for Linux VMs backed by the reims-vmm WHP runtime (D7).
type Driver struct {
	opts     Options
	mu       sync.Mutex
	sessions map[string]*vmSession // lowercase VM name -> live session
	lastExit map[string]ExitStatus // lowercase VM name -> most recent exit status
	vmLocks  map[string]*sync.Mutex
}

var (
	_ driver.Driver             = (*Driver)(nil)
	_ driver.CreatePlanProvider = (*Driver)(nil)
	_ driver.LogDriver          = (*Driver)(nil)
	_ driver.SnapshotDriver     = (*Driver)(nil)
	_ driver.CloneDriver        = (*Driver)(nil)
	_ driver.CloneResultDriver  = (*Driver)(nil)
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

// HasActiveSessions reports whether at least one Linux VMM child process is live.
func (d *Driver) HasActiveSessions() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, s := range d.sessions {
		if s == nil || s.client == nil || s.client.isDone() {
			continue
		}
		return true
	}
	return false
}

func (d *Driver) DisplayName() plugin.LocalizedText {
	return plugin.LocalizedText{ZhCN: "Linux (reims-vmm)", EnUS: "Linux (reims-vmm)"}
}

func (d *Driver) RuntimeKind() string     { return rt.ReimsVMMKind }
func (d *Driver) RuntimeAPIRange() string { return "^1.0.0" }

func (d *Driver) Capabilities() []string {
	return []string{
		driver.CapHosted,
		driver.CapConsole,
		driver.CapSSH,
		driver.CapCloudInit,
		driver.CapUEFIISO,
		driver.CapCreatePlan,
		driver.CapSnapshot,
		driver.CapCowClone,
	}
}

// Close terminates all active reims-vmm child processes tracked by this driver.
func (d *Driver) Close() {
	d.mu.Lock()
	active := make([]*vmSession, 0, len(d.sessions))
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

func (d *Driver) launcher() Launcher {
	if d.opts.Launcher != nil {
		return d.opts.Launcher
	}
	return execLauncher{}
}

func (d *Driver) resolveVMMExe() (string, error) {
	if p := strings.TrimSpace(d.opts.VMMPath); p != "" {
		return p, nil
	}
	if d.opts.ResolveVMMPath != nil {
		p, err := d.opts.ResolveVMMPath()
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(p) != "" {
			return strings.TrimSpace(p), nil
		}
	}
	if root := d.dataRoot(); root != "" {
		inst, err := rt.ResolveForKind(&config.Config{DataRoot: root}, rt.ReimsVMMKind)
		if err == nil && inst != nil {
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

// Inventory scans <dataRoot>/vms/linux-vmm directly from disk without spawning
// any external process.
func (d *Driver) Inventory(dataRoot string) ([]driver.VMInfo, error) {
	root := strings.TrimSpace(dataRoot)
	if root == "" {
		return nil, nil
	}
	vmsDir := filepath.Join(root, filepath.FromSlash(VMRoot))
	entries, err := os.ReadDir(vmsDir)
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
		vmDir := filepath.Join(vmsDir, entry.Name())
		if !d.isOwnedDir(vmDir) {
			continue
		}
		cfg, err := d.readConfig(vmDir, entry.Name())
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

// List enumerates all reims-vmm VMs owned by this driver under DataRoot.
func (d *Driver) List(ctx context.Context) ([]driver.VMInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return d.Inventory(d.dataRoot())
}

// Show returns detailed VMInfo for a single reims-vmm VM by name.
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

// Endpoints returns the active connection endpoints for vmName (e.g. dynamic
// localhost SSH forward when running).
func (d *Driver) Endpoints(ctx context.Context, name string) ([]driver.VMEndpoint, error) {
	vm, err := d.Show(ctx, name)
	if err != nil {
		return nil, err
	}
	return vm.Endpoints, nil
}

// SerialWrite sends input bytes to a running VM's serial console via Control Plane v1.
func (d *Driver) SerialWrite(ctx context.Context, name, data string) error {
	sess := d.getSession(name)
	if sess == nil || sess.client == nil {
		return fmt.Errorf("reims-vmm VM %q is not running", name)
	}
	return sess.client.SerialWrite(ctx, data)
}

// ReadLogs reads either the guest serial console log (serial=true) or the
// reims-vmm stderr runtime log (serial=false) from the VM directory.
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

// Start spawns reims-vmm.exe under Control Plane v1 stdio supervision and waits
// for the ready event containing dynamically assigned port forwards.
func (d *Driver) Start(ctx context.Context, req driver.StartRequest) (driver.StartResult, error) {
	unlock := d.lockVM(req.Ref.Name)
	defer unlock()

	cfg, vmDir, err := d.findOwnedVM(req.Ref.Name)
	if err != nil {
		return driver.StartResult{}, err
	}
	key := strings.ToLower(cfg.Name)
	if existing := d.getSession(cfg.Name); existing != nil && !existing.client.isDone() {
		return driver.StartResult{}, nil
	}

	exe, err := d.resolveVMMExe()
	if err != nil {
		return driver.StartResult{}, err
	}
	serialPath := filepath.Join(vmDir, serialLogFilename)
	args := BuildBootArgs(cfg, serialPath)

	proc, err := d.launcher().Launch(ctx, exe, args)
	if err != nil {
		return driver.StartResult{}, fmt.Errorf("launch reims-vmm for %s: %w", cfg.Name, err)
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

	readyTimeout := d.opts.ReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = defaultReadyTimeout
	}
	readyCtx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()

	guestSSH := cfg.Net.SSHPort
	if guestSSH <= 0 {
		guestSSH = defaultSSHPort
	}
	sess := &vmSession{
		name:      cfg.Name,
		guestSSH:  guestSSH,
		startedAt: time.Now().UTC(),
		logCloser: logCloser,
	}

	client, _, startErr := StartControlClient(readyCtx, proc, func(st ExitStatus) {
		d.mu.Lock()
		if cur := d.sessions[key]; cur == sess {
			delete(d.sessions, key)
		}
		d.lastExit[key] = st
		d.mu.Unlock()
		if logCloser != nil {
			_ = logCloser.Close()
		}
		if d.opts.OnExit != nil {
			d.opts.OnExit(cfg.Name, st)
		}
	}, stderrSink)
	if startErr != nil {
		if logCloser != nil {
			_ = logCloser.Close()
		}
		return driver.StartResult{}, startErr
	}

	d.mu.Lock()
	if client.isDone() {
		d.mu.Unlock()
		return driver.StartResult{}, nil
	}
	sess.client = client
	d.sessions[key] = sess
	delete(d.lastExit, key)
	d.mu.Unlock()

	return driver.StartResult{}, nil
}

// Stop requests graceful ACPI shutdown (with timeout fallback to force) or an
// immediate forced shutdown when force=true.
func (d *Driver) Stop(ctx context.Context, name string, force bool, stdout, stderr io.Writer) error {
	unlock := d.lockVM(name)
	defer unlock()
	return d.stopLocked(ctx, name, force, stdout, stderr)
}

func (d *Driver) stopLocked(ctx context.Context, name string, force bool, _, _ io.Writer) error {
	cfg, _, err := d.findOwnedVM(name)
	if err != nil {
		return err
	}
	sess := d.getSession(cfg.Name)
	if sess == nil || sess.client == nil || sess.client.isDone() {
		return nil
	}
	if force {
		return sess.client.ShutdownForce(ctx, d.opts.ForceShutdownTimeout)
	}
	return sess.client.ShutdownGraceful(ctx, d.opts.ACPIShutdownTimeout, d.opts.ForceShutdownTimeout)
}

// Delete stops a running reims-vmm VM and removes its isolated directory under
// <dataRoot>/vms/linux-vmm/<name>.
func (d *Driver) Delete(ctx context.Context, name string, keepFiles bool, stdout, stderr io.Writer) error {
	unlock := d.lockVM(name)
	defer unlock()

	cfg, vmDir, err := d.findOwnedVM(name)
	if err != nil {
		return err
	}
	vmsRoot := d.vmsRoot()
	if vmsRoot == "" || !isPathWithinRoot(vmDir, vmsRoot) {
		return fmt.Errorf("refusing to delete VM directory %q outside %q", vmDir, vmsRoot)
	}
	if err := d.stopLocked(ctx, cfg.Name, true, stdout, stderr); err != nil {
		return err
	}
	d.mu.Lock()
	delete(d.lastExit, strings.ToLower(cfg.Name))
	d.mu.Unlock()

	if !keepFiles {
		return os.RemoveAll(vmDir)
	}
	_ = os.Remove(filepath.Join(vmDir, driver.OwnerMarkerFile))
	_ = os.Remove(filepath.Join(vmDir, configFilename))
	return nil
}

func (d *Driver) getSession(name string) *vmSession {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sessions[key]
}

func (d *Driver) buildVMInfo(cfg VMConfig, vmDir string) driver.VMInfo {
	key := strings.ToLower(cfg.Name)
	d.mu.Lock()
	sess := d.sessions[key]
	lastExit, hasExit := d.lastExit[key]
	d.mu.Unlock()

	running := sess != nil && sess.client != nil && !sess.client.isDone()
	state := "stopped"
	ready := false
	sshPort := 0
	var endpoints []driver.VMEndpoint

	serialPath := filepath.Join(vmDir, serialLogFilename)
	consoleKind := "serial"
	headless := true
	if cfg.Display != nil && cfg.Display.Enabled {
		consoleKind = "virtio-gpu"
		headless = !cfg.Display.Window
	}
	data := map[string]any{
		"schema":           cfg.Schema,
		"cpus":             cfg.CPUs,
		"memory_mib":       cfg.MemoryMiB,
		"cmdline":          cfg.Boot.Cmdline,
		"net_enabled":      cfg.Net.Enabled,
		"ssh_port":         cfg.Net.SSHPort,
		"ssh_user":         cfg.SSHUser,
		"distro":           cfg.Distro,
		"gpu_enabled":      cfg.Display != nil && cfg.Display.Enabled,
		"window_enabled":   cfg.Display != nil && cfg.Display.Window,
		"serial_log":       serialPath,
		"console_kind":     consoleKind,
		"control_protocol": ControlProtocolVersion,
		"kernel":           cfg.Boot.Kernel,
		"firmware_code":    cfg.Boot.FirmwareCode,
	}
	if running {
		state = "running"
		ready = true
		if pid := sess.client.PID(); pid > 0 {
			data["vmm_pid"] = pid
		}
		if fws := sess.client.Forwards(); len(fws) > 0 {
			data["forwards"] = fws
		}
		if cfg.Net.Enabled {
			sshPort = sess.client.AssignedSSHPort(sess.guestSSH)
			if sshPort > 0 {
				ep := driver.VMEndpoint{
					Kind:  driver.EndpointSSH,
					Host:  "127.0.0.1",
					Port:  sshPort,
					User:  cfg.SSHUser,
					Ready: true,
				}
				if driver.ValidateEndpoint(ep) == nil {
					endpoints = append(endpoints, ep)
				}
			}
		}
	} else if hasExit {
		data["last_exit_code"] = lastExit.Code
		data["last_exit_reason"] = lastExit.Reason
	}

	diskPath := ""
	if len(cfg.Disks) > 0 {
		diskPath = cfg.Disks[0].Path
	}
	arch := cfg.Arch
	if arch == "" {
		arch = "amd64"
	}

	return driver.VMInfo{
		Name:         cfg.Name,
		DriverID:     d.ID(),
		DriverName:   d.DisplayName().EnUS,
		State:        state,
		Headless:     headless,
		PID:          nil, // CapHosted drivers must not expose a host-managed PID.
		CPUs:         cfg.CPUs,
		Memory:       formatMemory(cfg.MemoryMiB),
		DiskPath:     diskPath,
		Directory:    vmDir,
		Network:      cfg.Net.Enabled,
		SSHPort:      sshPort,
		Capabilities: d.Capabilities(),
		DriverData:   data,
		GuestOS: &driver.GuestOSInfo{
			Family:  driver.GuestFamilyLinux,
			Distro:  cfg.Distro,
			Version: cfg.Version,
			Arch:    arch,
		},
		Phase:     driver.PhaseNormal,
		Ready:     &ready,
		Endpoints: endpoints,
	}
}

func (d *Driver) findOwnedVM(name string) (VMConfig, string, error) {
	target := strings.TrimSpace(name)
	if target == "" {
		return VMConfig{}, "", errors.New("VM name is required")
	}
	root := d.vmsRoot()
	if root == "" {
		return VMConfig{}, "", fmt.Errorf("reims-vmm VM %q not found", name)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return VMConfig{}, "", fmt.Errorf("reims-vmm VM %q not found", name)
	}
	var foldedCfg VMConfig
	var foldedDir string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		vmDir := filepath.Join(root, entry.Name())
		if !d.isOwnedDir(vmDir) {
			continue
		}
		cfg, err := d.readConfig(vmDir, entry.Name())
		if err != nil {
			continue
		}
		if cfg.Name == target {
			return cfg, vmDir, nil
		}
		if foldedDir == "" && (strings.EqualFold(cfg.Name, target) || strings.EqualFold(entry.Name(), target)) {
			foldedCfg = cfg
			foldedDir = vmDir
		}
	}
	if foldedDir != "" {
		return foldedCfg, foldedDir, nil
	}
	return VMConfig{}, "", fmt.Errorf("reims-vmm VM %q not found", name)
}

func (d *Driver) isOwnedDir(vmDir string) bool {
	marker := filepath.Join(vmDir, driver.OwnerMarkerFile)
	if _, err := os.Stat(marker); err != nil {
		return false
	}
	return driver.ReadOwnerDriver(vmDir) == d.ID()
}

func (d *Driver) readConfig(vmDir, fallbackName string) (VMConfig, error) {
	raw, err := os.ReadFile(filepath.Join(vmDir, configFilename))
	if err != nil {
		return VMConfig{}, err
	}
	var cfg VMConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return VMConfig{}, err
	}
	if cfg.Name == "" {
		cfg.Name = fallbackName
	}
	if cfg.Schema == 0 {
		cfg.Schema = ConfigSchemaVersion
	}
	if cfg.Arch == "" {
		cfg.Arch = "amd64"
	}
	return cfg, nil
}
