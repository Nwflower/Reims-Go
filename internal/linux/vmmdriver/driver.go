package vmmdriver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/linux/driverutil"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// Options configures a FyRun Linux Driver instance.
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

// NewDriver constructs a FyRun Linux guest driver from opts.
func (o Options) NewDriver() *Driver {
	return &Driver{opts: o}
}

// Driver implements driver.Driver, driver.CreatePlanProvider, and
// driver.LogDriver for Linux VMs backed by the FyRun WHP/KVM runtime (D7).
type Driver struct {
	opts Options
	Sessions
	vmLocks        driverutil.VMLocks
	readConfigFile func(string) ([]byte, error)
}

var (
	_ driver.Driver             = (*Driver)(nil)
	_ driver.CreatePlanProvider = (*Driver)(nil)
	_ driver.LogDriver          = (*Driver)(nil)
	_ driver.SnapshotDriver     = (*Driver)(nil)
	_ driver.CloneDriver        = (*Driver)(nil)
)

func (d *Driver) ID() string {
	return driverutil.DriverID(d.opts.DriverID, d.opts.DriverIDFunc, DriverID)
}

func (d *Driver) DisplayName() plugin.LocalizedText {
	return plugin.LocalizedText{ZhCN: "Linux (FyRun)", EnUS: "Linux (FyRun)"}
}

func (d *Driver) RuntimeKind() string     { return rt.FyRunKind }
func (d *Driver) RuntimeAPIRange() string { return "^1.0.0" }

func (d *Driver) Capabilities() []string {
	return []string{
		driver.CapHosted,
		driver.CapNativeDisplay,
		driver.CapGracefulShutdown,
		driver.CapConsole,
		driver.CapSSH,
		driver.CapCloudInit,
		driver.CapUEFIISO,
		driver.CapCreatePlan,
		driver.CapSnapshot,
		driver.CapCowClone,
	}
}

func (d *Driver) dataRoot() string { return driverutil.DataRoot(d.opts.DataRoot) }

func (d *Driver) vmsRoot() string { return driverutil.VMRoot(d.dataRoot(), VMRoot) }

// Inventory scans <dataRoot>/vms/linux-fyrun directly from disk without spawning
// any external process.
func (d *Driver) Inventory(dataRoot string) ([]driver.VMInfo, error) {
	return driverutil.Inventory(driverutil.VMRoot(dataRoot, VMRoot), d.isOwnedDir, d.readConfig, d.buildVMInfo)
}

// List enumerates all FyRun Linux VMs owned by this driver under DataRoot.
func (d *Driver) List(ctx context.Context) ([]driver.VMInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Inventory and Show both use buildVMInfo, including its live Sessions lookup.
	vms, err := d.Inventory(d.dataRoot())
	for i := range vms {
		vms[i].ListIncludesSession = true
	}
	return vms, err
}

// Show returns detailed VMInfo for a single FyRun VM by name.
func (d *Driver) Show(ctx context.Context, name string) (driver.VMInfo, error) {
	return driverutil.Show(ctx, name, d.findOwnedVM, d.buildVMInfo)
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
		return fmt.Errorf("fyrun VM %q is not running", name)
	}
	return sess.client.SerialWrite(ctx, data)
}

// ReadLogs reads either the guest serial console log (serial=true) or the
// fyrun stderr runtime log (serial=false) from the VM directory.
func (d *Driver) ReadLogs(ctx context.Context, name string, serial bool) (string, error) {
	file := vmmLogFilename
	if serial {
		file = serialLogFilename
	}
	return driverutil.ReadLogs(ctx, name, file, d.findOwnedVM)
}

// Start spawns fyrun.exe under Control Plane v1 stdio supervision and waits
// for the ready event containing dynamically assigned port forwards.
func (d *Driver) Start(ctx context.Context, req driver.StartRequest) (driver.StartResult, error) {
	return StartVM(req.Ref.Name, &d.vmLocks, d.findOwnedVM, func(cfg VMConfig, vmDir string) error {
		if d.getSession(cfg.Name).Running() {
			return nil
		}
		exe, err := ResolveExecutable(d.opts.VMMPath, d.opts.ResolveVMMPath, d.dataRoot, d.opts.Launcher)
		if err != nil {
			return err
		}
		guestSSH := cfg.Net.SSHPort
		if guestSSH <= 0 {
			guestSSH = defaultSSHPort
		}
		return d.Launch(ctx, d.opts.Launcher, exe, vmDir, cfg, guestSSH, req.Stderr, d.opts.ReadyTimeout, d.opts.OnExit)
	})
}

// Stop requests graceful ACPI shutdown (returning driver.ErrGracefulShutdownTimeout
// without silent forced kill) or an immediate forced shutdown when force=true.
func (d *Driver) Stop(ctx context.Context, name string, force bool, stdout, stderr io.Writer) error {
	unlock := d.vmLocks.Lock(name)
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
	_, err = sess.client.RequestGracefulShutdown(ctx, d.opts.ACPIShutdownTimeout)
	return err
}

// Delete stops a running fyrun VM and removes its isolated directory under
// <dataRoot>/vms/linux-fyrun/<name>.
func (d *Driver) Delete(ctx context.Context, name string, keepFiles bool, stdout, stderr io.Writer) error {
	unlock := d.vmLocks.Lock(name)
	defer unlock()

	cfg, vmDir, err := d.findOwnedVM(name)
	if err != nil {
		return err
	}
	return driverutil.DeleteVM(d.dataRoot(), VMRoot, vmDir, configFilename, d.isOwnedDir, keepFiles, func() error {
		if err := d.stopLocked(ctx, cfg.Name, true, stdout, stderr); err != nil {
			return err
		}
		d.ForgetExit(cfg.Name)
		return nil
	})
}

func (d *Driver) getSession(name string) *Session { sess, _, _ := d.Lookup(name); return sess }

func (d *Driver) buildVMInfo(cfg VMConfig, vmDir string) driver.VMInfo {
	sess, lastExit, hasExit := d.Lookup(cfg.Name)
	running := sess.Running()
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
		if sess.SessionGen > 0 {
			data["session_gen"] = sess.SessionGen
		}
		if pid := sess.client.PID(); pid > 0 {
			data["vmm_pid"] = pid
		}
		if fws := sess.client.Forwards(); len(fws) > 0 {
			data["forwards"] = fws
		}
		if cfg.Net.Enabled {
			sshPort = sess.client.AssignedSSHPort(sess.GuestPort)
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
		Capabilities: d.instanceCapabilities(cfg),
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
	root := d.vmsRoot()

	return driverutil.FindVM(root, d.isOwnedDir, name, "fyrun", d.readConfig, func(c VMConfig) string { return c.Name })
}

func (d *Driver) isOwnedDir(vmDir string) bool { return driverutil.Owned(vmDir, d.ID) }

func (d *Driver) readConfig(vmDir, fallbackName string) (VMConfig, error) {
	read := d.readConfigFile
	if read == nil {
		read = os.ReadFile
	}
	raw, err := read(filepath.Join(vmDir, configFilename))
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
