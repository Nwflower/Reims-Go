package fyrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	stateFileName = "fyrun.state.json"
	maxLogBytes   = 4 << 20
)

// RuntimeState records a live managed FyRun macOS process under its VM directory.
type RuntimeState struct {
	PID       int    `json:"pid"`
	CreatedAt int64  `json:"created_at"`
	Endpoint  string `json:"endpoint"`
	Headless  bool   `json:"headless"`
	LogPath   string `json:"log_path"`
	SerialLog string `json:"serial_log"`
}

// GuestMedia holds validated file paths for a managed Q35 x86_64 macOS guest.
type GuestMedia struct {
	CPUs, MemoryMiB    int
	Disk, OpenCore     string
	FirmwareCode, Vars string
}

// NVMeAttach describes an additional NVMe image attached via repeatable --nvme-extra.
type NVMeAttach struct {
	Path     string
	ReadOnly bool
}

// LaunchOptions configures a managed FyRun macOS VM launch in VirtualSMC mode
// (no host Apple SMC or OSK provisioning).
type LaunchOptions struct {
	Name                 string
	VMDir                string
	Resolution           string
	Network              bool
	MACAddress           string
	SSHPort              int
	Audio                bool
	AudioBackend         string
	Headless             bool
	Borderless           bool
	WindowTitle          string
	ExtraNVMe            []NVMeAttach
	Executable           string
	Graphics             string
	ROM                  string
	BridgeSwitchEndpoint string
	BridgeWait           func(context.Context) error
	LoadStatePath        string
	Env, PortForwards    []string
}

// Manager manages FyRun macOS VM lifecycle, runtime/graphics resolution, and logs.
type Manager struct {
	Config *config.Config
}

// InspectRunning returns the live RuntimeState for vmDir, cleaning up any stale
// state file left by an exited process.
func (Manager) InspectRunning(vmDir string) (RuntimeState, bool) {
	if strings.TrimSpace(vmDir) == "" {
		return RuntimeState{}, false
	}
	path := filepath.Join(vmDir, stateFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		return RuntimeState{}, false
	}
	var st RuntimeState
	if json.Unmarshal(raw, &st) != nil {
		return RuntimeState{}, false
	}
	if !isProcessAlive(st.PID, st.CreatedAt) {
		removeStateIfOwned(path, st.PID, st.CreatedAt)
		return RuntimeState{}, false
	}
	return st, true
}

// IsRunning reports whether vmDir currently has a live managed FyRun process.
func (m Manager) IsRunning(vmDir string) bool {
	_, ok := m.InspectRunning(vmDir)
	return ok
}

// CheckStopped refuses an unreadable or malformed runtime record. A read
// failure must not be treated as permission to overwrite the VM.
func (m Manager) CheckStopped(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("missing FyRun VM directory")
	}
	if m.IsRunning(dir) {
		return errors.New("VM is already running under FyRun")
	}
	_, err := os.Lstat(filepath.Join(dir, stateFileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("cannot verify FyRun process state, check fyrun.state.json")
}

// ResolveExecutable resolves the installed FyRun runtime binary (or REIMS_FYRUN_EXE override).
func (m Manager) ResolveExecutable() (exePath, runtimeDir string, err error) {
	if envExe := strings.TrimSpace(os.Getenv("REIMS_FYRUN_EXE")); envExe != "" {
		abs, absErr := filepath.Abs(envExe)
		if absErr != nil {
			return "", "", absErr
		}
		if !isRegularNonEmpty(abs) {
			return "", "", fmt.Errorf("REIMS_FYRUN_EXE is not a regular file: %s", abs)
		}
		return abs, filepath.Dir(filepath.Dir(abs)), nil
	}
	inst, err := rt.ResolveForKind(m.Config, rt.FyRunKind)
	if err != nil {
		return "", "", fmt.Errorf("install FyRun runtime for macOS: %w", err)
	}
	if err = inst.CheckFyRunMacOS(); err != nil {
		return "", "", err
	}
	return inst.ControlPath(), inst.Dir, nil
}

// ResolveGraphics locates the trusted native reims-vgpu library and PCI option ROM
// using REIMS_FYRUN_GPU_* overrides, the FyRun runtime directory, and Config.XDGDataDir().
func (m Manager) ResolveGraphics(fyrunDir string) (dll, rom string, err error) {
	dllCandidates := []string{strings.TrimSpace(os.Getenv("REIMS_FYRUN_GPU_DLL"))}
	if fyrunDir != "" {
		dllCandidates = append(dllCandidates,
			filepath.Join(fyrunDir, "bin", "reims_vgpu_c.dll"),
			filepath.Join(fyrunDir, "lib", "reims_vgpu_c.dll"),
		)
	}
	for _, p := range dllCandidates {
		if isRegularNonEmpty(p) {
			dll = p
			break
		}
	}
	romCandidates := []string{strings.TrimSpace(os.Getenv("REIMS_FYRUN_GPU_ROM"))}
	if fyrunDir != "" {
		romCandidates = append(romCandidates,
			filepath.Join(fyrunDir, "share", "ReimsGraphics.rom"),
			filepath.Join(fyrunDir, "prebuilt", "ReimsGraphics.rom"),
		)
	}
	if m.Config != nil && strings.TrimSpace(m.Config.DataRoot) != "" {
		xdg := m.Config.XDGDataDir()
		if matches, _ := filepath.Glob(filepath.Join(xdg, "fyrun", "prebuilt", "ReimsGraphics*.rom")); len(matches) > 0 {
			romCandidates = append(romCandidates, matches...)
		}
		if matches, _ := filepath.Glob(filepath.Join(xdg, "reims-ctl", "prebuilt", "ReimsGraphics*.rom")); len(matches) > 0 {
			romCandidates = append(romCandidates, matches...)
		}
	}
	for _, p := range romCandidates {
		if isRegularNonEmpty(p) {
			rom = p
			break
		}
	}
	if dll == "" {
		return "", "", errors.New("missing reims_vgpu_c.dll for FyRun macOS graphics (install a FyRun macOS runtime or set REIMS_FYRUN_GPU_DLL)")
	}
	if rom == "" {
		return "", "", errors.New("missing ReimsGraphics.rom for FyRun macOS graphics (install the FyRun macOS runtime or set REIMS_FYRUN_GPU_ROM)")
	}
	return dll, rom, nil
}

func isRegularNonEmpty(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Size() > 0
}

func parseDisplayMode(resolution string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(resolution))
	if s == "" {
		return "1280x720", nil
	}
	if idx := strings.IndexAny(s, " @"); idx > 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, "x")
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid display resolution %q (expected WIDTHxHEIGHT)", resolution)
	}
	w, err1 := strconv.Atoi(parts[0])
	h, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || w < 640 || h < 480 || w > 65535 || h > 65535 {
		return "", fmt.Errorf("display resolution %q out of supported range 640x480..65535x65535", resolution)
	}
	return fmt.Sprintf("%dx%d", w, h), nil
}

func audioEnabled(opts LaunchOptions) bool {
	if !opts.Audio {
		return false
	}
	return !strings.EqualFold(strings.TrimSpace(opts.AudioBackend), "none")
}

// Validate fails closed if opts contains unsupported or inconsistent
// configuration rather than silently dropping fields.
func (opts LaunchOptions) Validate() error {
	if _, err := parseDisplayMode(opts.Resolution); err != nil {
		return err
	}
	if ep := opts.BridgeSwitchEndpoint; ep != "" && (!opts.Network || strings.TrimSpace(ep) == "" || strings.HasPrefix(ep, "switch:") || strings.ContainsAny(ep, "\x00\r\n")) {
		return errors.New("invalid FyRun network switch endpoint")
	}
	if opts.LoadStatePath != "" && (strings.TrimSpace(opts.LoadStatePath) == "" || strings.ContainsAny(opts.LoadStatePath, "\x00\r\n")) {
		return errors.New("invalid FyRun resume path")
	}
	if opts.SSHPort < 0 || opts.SSHPort > 65535 {
		return fmt.Errorf("invalid SSH port %d (expected 0..65535)", opts.SSHPort)
	}
	if (opts.SSHPort > 0 || len(opts.PortForwards) > 0) && !opts.Network {
		return errors.New("SSH port forwarding requires networking enabled")
	}
	if mac := strings.TrimSpace(opts.MACAddress); mac != "" {
		if !opts.Network {
			return errors.New("MAC address requires networking enabled")
		}
		hw, err := net.ParseMAC(mac)
		if err != nil || len(hw) != 6 {
			return fmt.Errorf("invalid MAC address %q (expected xx:xx:xx:xx:xx:xx)", opts.MACAddress)
		}
		if hw[0]&1 != 0 || (hw[0]|hw[1]|hw[2]|hw[3]|hw[4]|hw[5]) == 0 {
			return fmt.Errorf("MAC address %q must be a nonzero unicast address", opts.MACAddress)
		}
	}
	if opts.Audio {
		switch strings.ToLower(strings.TrimSpace(opts.AudioBackend)) {
		case "", "auto", "uac", "dsound", "none":
		default:
			return fmt.Errorf("FyRun does not support audio backend %q", opts.AudioBackend)
		}
	}
	if strings.ContainsAny(opts.WindowTitle, "\x00\r\n") {
		return errors.New("window title must not contain control characters")
	}
	for i, extra := range opts.ExtraNVMe {
		p := strings.TrimSpace(extra.Path)
		if p == "" {
			return fmt.Errorf("extra NVMe attachment %d requires a non-empty path", i)
		}
		if strings.ContainsAny(p, "\x00\r\n") {
			return fmt.Errorf("extra NVMe attachment %d path contains control characters", i)
		}
		if strings.HasSuffix(p, ",ro") || strings.HasSuffix(p, ",rw") {
			return fmt.Errorf("extra NVMe attachment %d path must not include mode suffix (%q); use ReadOnly instead", i, p)
		}
	}
	return nil
}

func loadGuestMedia(vmDir, name string) (GuestMedia, error) {
	doc, err := registry.ReadVMConfig(vmDir)
	if err != nil {
		return GuestMedia{}, err
	}
	q := doc.Table("q35")
	cpus, _ := doc["cpus"].(int64)
	mem, _ := doc["memory_mib"].(int64)
	controller := q["disk_controller"]
	if controller == nil {
		controller = q["storage_bus"]
	}
	if controller == nil {
		controller = doc["storage_bus"]
	}
	if doc["name"] != name || doc["profile"] != "q35-x86_64" || controller != "nvme" || cpus < 1 || cpus > 64 || mem < 2048 {
		return GuestMedia{}, errors.New("FyRun macOS requires a matching Q35 NVMe VM with 1–64 CPUs and at least 2048 MiB")
	}
	resolve := func(val any) (string, error) {
		rel, _ := val.(string)
		if rel == "" || strings.ContainsAny(rel, ",\x00\r\n") || host.IsWindowsRawDevicePath(rel) {
			return "", fmt.Errorf("unsupported VM media path %q", rel)
		}
		p := rel
		if !filepath.IsAbs(p) {
			p = filepath.Join(vmDir, p)
		}
		if !isRegularNonEmpty(p) {
			return "", fmt.Errorf("missing or empty VM media file: %s", p)
		}
		return p, nil
	}
	disk, err := resolve(doc["disk"])
	if err != nil {
		return GuestMedia{}, err
	}
	oc, err := resolve(q["opencore"])
	if err != nil {
		return GuestMedia{}, err
	}
	code, err := resolve(q["firmware_code"])
	if err != nil {
		return GuestMedia{}, err
	}
	vars, err := resolve(q["firmware_vars"])
	if err != nil {
		return GuestMedia{}, err
	}
	return GuestMedia{
		CPUs: int(cpus), MemoryMiB: int(mem),
		Disk: disk, OpenCore: oc, FirmwareCode: code, Vars: vars,
	}, nil
}

// CheckManagedHelp verifies that the installed FyRun binary advertises every
// capability required by opts and fails closed on unsupported options.
func (opts LaunchOptions) CheckManagedHelp(help string) error {
	if err := opts.Validate(); err != nil {
		return err
	}
	flags := []string{
		"--apple-profile", "--firmware-code", "--firmware-vars",
		"--nvme", "--nvme-opencore", "--backing-root", "--xhci",
		"--gpu-dylib", "--gpu-rom", "--display", "--pool-mib",
		"--cpus", "--memory-mib", "--control", "--serial-log", "--quiet-serial",
	}
	if !opts.Headless {
		flags = append(flags, "--window")
		if opts.Borderless {
			flags = append(flags, "--native-fullscreen")
		}
		if strings.TrimSpace(opts.WindowTitle) != "" {
			flags = append(flags, "--window-title")
		}
	}
	if opts.Network {
		flags = append(flags, "--net-mode")
		if strings.TrimSpace(opts.MACAddress) != "" {
			flags = append(flags, "--net-mac")
		}
		if opts.SSHPort > 0 || len(opts.PortForwards) > 0 {
			flags = append(flags, "--port-forward")
		}
	}
	if audioEnabled(opts) {
		flags = append(flags, "--usb-uac")
	}
	if len(opts.ExtraNVMe) > 0 {
		flags = append(flags, "--nvme-extra")
	}
	if opts.BridgeSwitchEndpoint != "" && !strings.Contains(help, "switch:") {
		return errors.New("installed FyRun runtime does not advertise switch: networking")
	}
	if opts.LoadStatePath != "" {
		flags = append(flags, "--load-state")
	}
	found := map[string]bool{}
	for _, tok := range strings.Fields(help) {
		found[strings.Trim(tok, "[],:")] = true
	}
	for _, flag := range flags {
		if !found[flag] {
			return fmt.Errorf("installed FyRun runtime does not advertise %s", flag)
		}
	}
	return nil
}

// BuildManagedArgs constructs the FyRun CLI invocation for a managed macOS VM
// in VirtualSMC mode. It fails closed on invalid or unsupported options.
func (opts LaunchOptions) BuildManagedArgs(m GuestMedia, root, endpoint, serialLog string) ([]string, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	display, err := parseDisplayMode(opts.Resolution)
	if err != nil {
		return nil, err
	}
	args := []string{
		"run",
		"--apple-profile", "macos",
		"--firmware-code", m.FirmwareCode,
		"--firmware-vars", m.Vars,
		"--cpus", strconv.Itoa(m.CPUs),
		"--memory-mib", strconv.Itoa(m.MemoryMiB),
		"--backing-root", root,
		"--nvme", m.Disk,
		"--nvme-opencore", m.OpenCore,
		"--xhci",
		"--gpu-dylib", opts.Graphics,
		"--gpu-rom", opts.ROM,
		"--display", display,
		"--pool-mib", "512",
		"--control", ControlFlagValue(endpoint),
		"--quiet-serial",
		"--serial-log", serialLog,
	}
	for _, extra := range opts.ExtraNVMe {
		val := strings.TrimSpace(extra.Path)
		if extra.ReadOnly {
			val += ",ro"
		}
		args = append(args, "--nvme-extra", val)
	}
	if !opts.Headless {
		args = append(args, "--window")
		if opts.Borderless {
			args = append(args, "--native-fullscreen")
		}
		if title := strings.TrimSpace(opts.WindowTitle); title != "" {
			args = append(args, "--window-title", title)
		}
	}
	if opts.Network {
		mode := "nat"
		if opts.BridgeSwitchEndpoint != "" {
			mode = "switch:" + opts.BridgeSwitchEndpoint
		}
		args = append(args, "--net-mode", mode)
		for _, fwd := range opts.PortForwards {
			args = append(args, "--port-forward", fwd)
		}
		if mac := strings.TrimSpace(opts.MACAddress); mac != "" {
			args = append(args, "--net-mac", strings.ToLower(mac))
		}
		if opts.SSHPort > 0 {
			args = append(args, "--port-forward", fmt.Sprintf("127.0.0.1:%d:22", opts.SSHPort))
		}
	}
	if audioEnabled(opts) {
		args = append(args, "--usb-uac")
	}
	if opts.LoadStatePath != "" {
		args = append(args, "--load-state", opts.LoadStatePath)
	}
	return args, nil
}

func persistStateOrKill(
	statePath string,
	state RuntimeState,
	writeFn func(string, any, os.FileMode) error,
	killFn func(int, int64) error,
) error {
	if err := writeFn(statePath, state, 0o600); err != nil {
		return errors.Join(err, killFn(state.PID, state.CreatedAt))
	}
	return nil
}

// StartVM starts a standalone child and reaps it on exit.
func (m Manager) StartVM(ctx context.Context, opts LaunchOptions, stdout, stderr io.Writer) (RuntimeState, error) {
	p, err := m.LaunchVM(ctx, opts, 1)
	if err != nil {
		return RuntimeState{}, err
	}
	st := p.State()
	if stdout != nil {
		_, _ = fmt.Fprintf(stdout, "Started %s under FyRun (PID %d)\n", opts.Name, st.PID)
	}
	go func() {
		_, _ = p.Wait()
		removeStateIfOwned(filepath.Join(opts.VMDir, stateFileName), st.PID, st.CreatedAt)
	}()
	return st, nil
}

// LaunchVM returns a ready child for Supervisor. The caller owns Wait.
func (m Manager) LaunchVM(ctx context.Context, opts LaunchOptions, attempt int) (ManagedProcess, error) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		return nil, errors.New("FyRun macOS engine currently requires Windows x64")
	}
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if err := m.CheckStopped(opts.VMDir); err != nil {
		return nil, err
	}
	legacy, err := registry.InspectLegacyState(opts.VMDir)
	if err != nil {
		return nil, err
	}
	if legacy.ActivePID || legacy.Suspended() {
		return nil, errors.New("stop legacy QEMU and resolve its suspend state first")
	}
	if suspended, err := reims.InspectSuspendState(opts.VMDir); err != nil {
		return nil, err
	} else if suspended {
		return nil, errors.New("resolve the QEMU suspend state before starting FyRun")
	}
	resume, err := m.ResumeStatePath(opts.VMDir)
	if err != nil {
		return nil, err
	}
	if resume != opts.LoadStatePath {
		return nil, errors.New("FyRun suspend state changed before launch")
	}
	exe, fyrunDir := opts.Executable, ""
	if exe == "" {
		var err error
		exe, fyrunDir, err = m.ResolveExecutable()
		if err != nil {
			return nil, err
		}
	}
	if opts.Graphics == "" || opts.ROM == "" {
		dll, rom, err := m.ResolveGraphics(fyrunDir)
		if err != nil {
			return nil, err
		}
		if opts.Graphics == "" {
			opts.Graphics = dll
		}
		if opts.ROM == "" {
			opts.ROM = rom
		}
	}
	probeCtx, cancelProbe := context.WithTimeout(ctx, 15*time.Second)
	defer cancelProbe()
	helpOut, err := host.RunHidden(probeCtx, nil, exe, "run", "--help")
	if err != nil {
		return nil, fmt.Errorf("probe FyRun capabilities: %w", err)
	}
	if err := opts.CheckManagedHelp(string(helpOut)); err != nil {
		return nil, err
	}
	media, err := loadGuestMedia(opts.VMDir, opts.Name)
	if err != nil {
		return nil, err
	}

	logsDir := filepath.Join(opts.VMDir, "logs")
	logPath := filepath.Join(logsDir, "fyrun.log")
	serialPath := filepath.Join(logsDir, "fyrun-serial.log")
	if attempt > 1 {
		if err := os.Remove(serialPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if m.Config == nil || m.Config.DataRoot == "" {
		return nil, errors.New("missing FyRun data root")
	}
	root, err := filepath.Abs(m.Config.DataRoot)
	if err != nil {
		return nil, err
	}
	endpoint := ControlEndpoint(opts.VMDir)
	args, err := opts.BuildManagedArgs(media, root, endpoint, serialPath)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	launcher := ExecLauncher{Executable: exe, Args: args, Dir: opts.VMDir, Endpoint: endpoint, Headless: opts.Headless, LogPath: logPath, SerialLog: serialPath, Env: append(os.Environ(), opts.Env...)}
	// ExecLauncher must not wait for a ping. RVS1 checks our state before
	// permitting the network connection that can unblock the first ping.
	p, err := launcher.Launch(ctx, attempt)
	if err != nil {
		return nil, err
	}
	return publishAndWait(ctx, opts, p, waitControlReady)
}

func publishAndWait(ctx context.Context, opts LaunchOptions, p ManagedProcess, ping func(context.Context, string, int, int64, time.Duration) error) (ManagedProcess, error) {
	st := p.State()
	path := filepath.Join(opts.VMDir, stateFileName)
	abort := func(err error) (ManagedProcess, error) {
		var killErr error
		if child, ok := p.(*execManagedProcess); ok {
			if isProcessAlive(st.PID, st.CreatedAt) {
				killErr = child.cmd.Process.Kill()
			}
		} else {
			killErr = p.Kill()
		}
		if killErr == nil || errors.Is(killErr, os.ErrProcessDone) || !isProcessAlive(st.PID, st.CreatedAt) {
			_, _ = p.Wait()
			removeStateIfOwned(path, st.PID, st.CreatedAt)
			return nil, err
		}
		return nil, errors.Join(err, killErr)
	}
	if st.PID <= 0 || st.CreatedAt <= 0 {
		return abort(errors.New("cannot verify FyRun process creation time"))
	}
	if err := atomicfile.WriteJSON(path, st, 0600); err != nil {
		return abort(err)
	}
	if err := ping(ctx, st.Endpoint, st.PID, st.CreatedAt, 20*time.Second); err != nil {
		detail := tailFyRunError(st.LogPath)
		if detail != "" {
			return abort(fmt.Errorf("FyRun control handshake failed: %s (see %s): %w", detail, st.LogPath, err))
		}
		return abort(fmt.Errorf("FyRun control handshake failed (see %s): %w", st.LogPath, err))
	}
	if opts.BridgeWait != nil {
		wait, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err := opts.BridgeWait(wait); err != nil {
			return abort(fmt.Errorf("FyRun switch handshake failed: %w", err))
		}
	}
	return p, nil
}

func waitControlReady(ctx context.Context, endpoint string, pid int, createdAt int64, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if !isProcessAlive(pid, createdAt) {
			return errors.New("FyRun exited before control plane became ready")
		}
		rpcCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := callRPC(rpcCtx, endpoint, "ping", nil)
		cancel()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return errors.New("timed out waiting for FyRun control plane")
}

// StopVM stops a managed FyRun macOS VM via its JSON-lines control pipe.
func (m Manager) StopVM(ctx context.Context, vmDir string, force bool, timeout time.Duration) error {
	st, ok := m.InspectRunning(vmDir)
	if !ok {
		return nil
	}
	if st.CreatedAt <= 0 || st.Endpoint != ControlEndpoint(vmDir) {
		return errors.New("refusing to stop an unverified FyRun process")
	}
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	mode := "acpi"
	if force {
		mode = "force"
	}
	if st.Endpoint != "" {
		rpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, _ = callRPC(rpcCtx, st.Endpoint, "shutdown", map[string]string{"mode": mode})
		cancel()
	}
	wait := timeout
	if force && wait > 5*time.Second {
		wait = 5 * time.Second
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if !isProcessAlive(st.PID, st.CreatedAt) {
			removeStateIfOwned(filepath.Join(vmDir, stateFileName), st.PID, st.CreatedAt)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	if force {
		if err := killVerifiedProcess(st.PID, st.CreatedAt); err != nil {
			return err
		}
		removeStateIfOwned(filepath.Join(vmDir, stateFileName), st.PID, st.CreatedAt)
		return nil
	}
	return fmt.Errorf("FyRun VM did not shut down within %s", wait)
}

func removeStateIfOwned(statePath string, pid int, createdAt int64) {
	raw, err := os.ReadFile(statePath)
	if err != nil {
		return
	}
	var st RuntimeState
	if json.Unmarshal(raw, &st) == nil && st.PID == pid && st.CreatedAt == createdAt {
		_ = os.Remove(statePath)
	}
}

func killVerifiedProcess(pid int, createdAt int64) error {
	if !isProcessAlive(pid, createdAt) {
		return nil
	}
	if createdAt <= 0 {
		return errors.New("missing process creation time")
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer proc.Release()
	if actual, ok := host.ProcessCreateTime(uint32(pid)); !ok || actual != createdAt {
		return errors.New("cannot verify FyRun process identity")
	}
	return proc.Kill()
}

// ReadLogs returns up to the latest 4 MiB of FyRun's process or serial log.
func (Manager) ReadLogs(vmDir string, serial bool) (string, error) {
	name := "fyrun.log"
	if serial {
		name = "fyrun-serial.log"
	}
	f, err := os.Open(filepath.Join(vmDir, "logs", name))
	if err != nil {
		return "", err
	}
	defer f.Close()
	if info, statErr := f.Stat(); statErr == nil && info.Size() > maxLogBytes {
		_, _ = f.Seek(info.Size()-maxLogBytes, io.SeekStart)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxLogBytes))
	if err != nil {
		return "", err
	}
	return host.RedactText(string(raw)), nil
}
