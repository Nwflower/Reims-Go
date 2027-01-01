package fyrun

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

const (
	defaultArm64PoolMiB = 512
	minArm64PoolMiB     = 64
	maxArm64PoolMiB     = 4096
)

// Arm64Media holds validated media and machine identity for a managed ARM64
// vmapple macOS guest running on FyRun's native JIT engine.
type Arm64Media struct {
	CPUs       int
	MemoryMiB  int
	Firmware   string
	Aux        string
	Disk       string
	ECID       string
	ConfigBlob string
	PoolMiB    int
}

// Arm64LaunchOptions configures a managed FyRun ARM64 vmapple macOS launch.
type Arm64LaunchOptions struct {
	Name                 string
	VMDir                string
	Resolution           string
	Network              bool
	MACAddress           string
	SSHPort              int
	PortForwards         []string
	Audio                bool
	AudioBackend         string
	Headless             bool
	Borderless           bool
	WindowTitle          string
	Executable           string
	Graphics             string
	BridgeSwitchEndpoint string
	BridgeWait           func(context.Context) error
	LoadStatePath        string
	Env                  []string
}

func arm64AudioEnabled(opts Arm64LaunchOptions) bool {
	if !opts.Audio {
		return false
	}
	return !strings.EqualFold(strings.TrimSpace(opts.AudioBackend), "none")
}

// ValidateArm64ECID checks that ecid is a valid 64-bit hexadecimal identifier.
func ValidateArm64ECID(ecid string) (string, error) {
	s := strings.TrimSpace(ecid)
	if s == "" {
		return "", errors.New("ARM64 vmapple requires a non-empty ECID")
	}
	raw := strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")
	if raw == "" || len(raw) > 16 {
		return "", fmt.Errorf("invalid ARM64 ECID %q (expected 64-bit hex)", ecid)
	}
	v, err := strconv.ParseUint(raw, 16, 64)
	if err != nil || v == 0 {
		return "", fmt.Errorf("invalid ARM64 ECID %q (expected nonzero 64-bit hex)", ecid)
	}
	return fmt.Sprintf("0x%016x", v), nil
}

// Validate fails closed if m contains missing or out-of-range media fields.
func (m Arm64Media) Validate() error {
	if m.CPUs < 1 || m.CPUs > 64 {
		return fmt.Errorf("invalid ARM64 CPU count %d (expected 1..64)", m.CPUs)
	}
	if m.MemoryMiB < 2048 || m.MemoryMiB > 262144 {
		return fmt.Errorf("invalid ARM64 memory %d MiB (expected 2048..262144)", m.MemoryMiB)
	}
	if _, err := ValidateArm64ECID(m.ECID); err != nil {
		return err
	}
	pool := m.PoolMiB
	if pool == 0 {
		pool = defaultArm64PoolMiB
	}
	if pool < minArm64PoolMiB || pool > maxArm64PoolMiB {
		return fmt.Errorf("invalid ARM64 GPU pool %d MiB (expected %d..%d)", pool, minArm64PoolMiB, maxArm64PoolMiB)
	}
	for label, p := range map[string]string{
		"firmware":    m.Firmware,
		"vmapple aux": m.Aux,
		"system disk": m.Disk,
	} {
		if strings.TrimSpace(p) == "" || strings.ContainsAny(p, "\x00\r\n") {
			return fmt.Errorf("missing or invalid ARM64 %s path", label)
		}
		if !isRegularNonEmpty(p) {
			return fmt.Errorf("missing or empty ARM64 %s file: %s", label, p)
		}
	}
	if blob := strings.TrimSpace(m.ConfigBlob); blob != "" {
		if strings.ContainsAny(blob, "\x00\r\n") {
			return errors.New("invalid ARM64 config blob path")
		}
		pathPart := blob
		if idx := strings.LastIndex(blob, "@"); idx > 0 {
			pathPart = blob[:idx]
		}
		if !isRegularNonEmpty(pathPart) {
			return fmt.Errorf("missing or empty ARM64 config blob file: %s", pathPart)
		}
	}
	return nil
}

// Validate fails closed if opts contains unsupported or inconsistent fields.
func (opts Arm64LaunchOptions) Validate() error {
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
		return errors.New("port forwarding requires networking enabled")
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
			return fmt.Errorf("FyRun ARM64 does not support audio backend %q", opts.AudioBackend)
		}
	}
	if strings.ContainsAny(opts.WindowTitle, "\x00\r\n") {
		return errors.New("window title must not contain control characters")
	}
	return nil
}

// CheckManagedHelp verifies that `fyrun arm64 --help` advertises every flag
// required by opts and media.
func (opts Arm64LaunchOptions) CheckManagedHelp(help string, media Arm64Media) error {
	if err := opts.Validate(); err != nil {
		return err
	}
	flags := []string{
		"--machine-profile", "--firmware", "--ecid", "--cpus", "--memory-mib",
		"--engine", "--pauth", "--realtime", "--vmapple-aux", "--virtio-blk",
		"--backing-root", "--reims-gpu-lib", "--display", "--pool-mib",
		"--control", "--serial-log", "--quiet-serial",
	}
	if strings.TrimSpace(media.ConfigBlob) != "" {
		flags = append(flags, "--load-blob")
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
	if arm64AudioEnabled(opts) {
		flags = append(flags, "--usb-uac")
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
			return fmt.Errorf("installed FyRun runtime does not advertise %s for arm64", flag)
		}
	}
	return nil
}

// BuildManagedArgs constructs the `fyrun arm64` CLI invocation for a managed
// vmapple macOS VM.
func (opts Arm64LaunchOptions) BuildManagedArgs(m Arm64Media, root, endpoint, serialLog string) ([]string, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	ecid, err := ValidateArm64ECID(m.ECID)
	if err != nil {
		return nil, err
	}
	display, err := parseDisplayMode(opts.Resolution)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.Graphics) == "" {
		return nil, errors.New("missing reims_vgpu_c.dll for FyRun ARM64 graphics")
	}
	pool := m.PoolMiB
	if pool == 0 {
		pool = defaultArm64PoolMiB
	}
	args := []string{
		"arm64",
		"--machine-profile", "vmapple",
		"--firmware", m.Firmware,
		"--ecid", ecid,
		"--cpus", strconv.Itoa(m.CPUs),
		"--memory-mib", strconv.Itoa(m.MemoryMiB),
		"--engine", "jit",
		"--pauth", "full",
		"--realtime",
		"--vmapple-aux", m.Aux,
		"--virtio-blk", m.Disk,
		"--backing-root", root,
		"--reims-gpu-lib", opts.Graphics,
		"--display", display,
		"--pool-mib", strconv.Itoa(pool),
		"--control", ControlFlagValue(endpoint),
		"--quiet-serial",
		"--serial-log", serialLog,
	}
	if blob := strings.TrimSpace(m.ConfigBlob); blob != "" {
		args = append(args, "--load-blob", blob)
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
	if arm64AudioEnabled(opts) {
		args = append(args, "--usb-uac")
	}
	if opts.LoadStatePath != "" {
		args = append(args, "--load-state", opts.LoadStatePath)
	}
	return args, nil
}

// ResolveArm64Executable resolves the installed FyRun binary for ARM64 vmapple
// (or REIMS_FYRUN_EXE override for local development).
func (m Manager) ResolveArm64Executable() (exePath, runtimeDir string, err error) {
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
		return "", "", fmt.Errorf("install FyRun runtime for ARM64 macOS: %w", err)
	}
	if err = inst.CheckFyRunArm64MacOS(); err != nil {
		return "", "", err
	}
	return inst.ControlPath(), inst.Dir, nil
}

// ResolveArm64Graphics locates reims_vgpu_c.dll for ARM64 vmapple without
// requiring a Q35 PCI option ROM.
func (m Manager) ResolveArm64Graphics(fyrunDir string) (string, error) {
	candidates := []string{strings.TrimSpace(os.Getenv("REIMS_FYRUN_GPU_DLL"))}
	if fyrunDir != "" {
		candidates = append(candidates,
			filepath.Join(fyrunDir, "bin", "reims_vgpu_c.dll"),
			filepath.Join(fyrunDir, "lib", "reims_vgpu_c.dll"),
		)
	}
	if m.Config != nil && strings.TrimSpace(m.Config.DataRoot) != "" {
		if active, err := rt.ResolveForKind(m.Config, rt.DefaultKind); err == nil && active != nil && active.Dir != "" {
			candidates = append(candidates,
				filepath.Join(active.Dir, "bin", "reims_vgpu_c.dll"),
				filepath.Join(active.Dir, "lib", "reims_vgpu_c.dll"),
			)
		}
	}
	for _, p := range candidates {
		if isRegularNonEmpty(p) {
			return p, nil
		}
	}
	return "", errors.New("missing reims_vgpu_c.dll for FyRun ARM64 graphics (bundle it in the FyRun runtime or set REIMS_FYRUN_GPU_DLL)")
}

// LaunchArm64VM starts a managed FyRun ARM64 vmapple child and waits for its
// JSON-lines control pipe to become ready.
func (m Manager) LaunchArm64VM(ctx context.Context, opts Arm64LaunchOptions, media Arm64Media, attempt int) (ManagedProcess, error) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		return nil, errors.New("FyRun ARM64 macOS engine currently requires Windows x64")
	}
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if err := media.Validate(); err != nil {
		return nil, err
	}
	if err := m.CheckStopped(opts.VMDir); err != nil {
		return nil, err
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
		exe, fyrunDir, err = m.ResolveArm64Executable()
		if err != nil {
			return nil, err
		}
	}
	if opts.Graphics == "" {
		opts.Graphics, err = m.ResolveArm64Graphics(fyrunDir)
		if err != nil {
			return nil, err
		}
	}
	probeCtx, cancelProbe := context.WithTimeout(ctx, 15*time.Second)
	defer cancelProbe()
	helpOut, err := host.RunHidden(probeCtx, nil, exe, "arm64", "--help")
	if err != nil {
		return nil, fmt.Errorf("probe FyRun arm64 capabilities: %w", err)
	}
	if err := opts.CheckManagedHelp(string(helpOut), media); err != nil {
		return nil, err
	}
	if m.Config == nil || strings.TrimSpace(m.Config.DataRoot) == "" {
		return nil, errors.New("missing FyRun data root")
	}
	root, err := resolveArm64BackingRoot(m.Config.DataRoot, media.Disk)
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
	endpoint := ControlEndpoint(opts.VMDir)
	args, err := opts.BuildManagedArgs(media, root, endpoint, serialPath)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	launcher := ExecLauncher{
		Executable: exe,
		Args:       args,
		Dir:        opts.VMDir,
		Endpoint:   endpoint,
		Headless:   opts.Headless,
		LogPath:    logPath,
		SerialLog:  serialPath,
		Env:        append(os.Environ(), opts.Env...),
	}
	p, err := launcher.Launch(ctx, attempt)
	if err != nil {
		return nil, err
	}
	pubOpts := LaunchOptions{
		VMDir:      opts.VMDir,
		BridgeWait: opts.BridgeWait,
	}
	return publishAndWait(ctx, pubOpts, p, waitControlReady)
}

// resolveArm64BackingRoot keeps --backing-root confined to DataRoot when the
// disk lives under DataRoot, or to the external disk's immediate directory when
// referencing an existing image outside DataRoot (refusing filesystem roots).
func resolveArm64BackingRoot(dataRoot, diskPath string) (string, error) {
	root, err := filepath.Abs(dataRoot)
	if err != nil {
		return "", err
	}
	diskAbs, err := filepath.Abs(diskPath)
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(root, diskAbs); err == nil && filepath.IsLocal(rel) {
		return root, nil
	}
	dir := filepath.Dir(diskAbs)
	if dir == diskAbs {
		return "", fmt.Errorf("ARM64 disk %q must not reside directly at the filesystem root", diskPath)
	}
	return dir, nil
}

// ScreenshotToPath writes the active scanout PNG directly to targetPath via
// FyRun's display.screenshot RPC.
func (c ConsoleClient) ScreenshotToPath(ctx context.Context, targetPath string) error {
	if strings.TrimSpace(targetPath) == "" {
		return errors.New("screenshot path is required")
	}
	return c.rpc(ctx, "display.screenshot", map[string]string{"path": targetPath}, nil)
}
