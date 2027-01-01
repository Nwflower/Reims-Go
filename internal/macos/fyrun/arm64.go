package fyrun

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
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

// Arm64SerialNumber derives the guest's serial number from a validated ECID.
// The ECID is random per VM and never changes, so the serial is unique to the
// VM and stable across boots without being stored.
func Arm64SerialNumber(ecid string) string {
	const alphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	sum := sha256.Sum256([]byte("reims-go arm64 serial\x00" + ecid))
	serial := []byte("FYRUN")
	for _, b := range sum[:7] {
		serial = append(serial, alphabet[b%32])
	}
	return string(serial)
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

func (opts Arm64LaunchOptions) baseOptions() LaunchOptions {
	return LaunchOptions{
		VMDir:                opts.VMDir,
		Resolution:           opts.Resolution,
		Network:              opts.Network,
		MACAddress:           opts.MACAddress,
		SSHPort:              opts.SSHPort,
		PortForwards:         opts.PortForwards,
		Audio:                opts.Audio,
		AudioBackend:         opts.AudioBackend,
		Headless:             opts.Headless,
		Borderless:           opts.Borderless,
		WindowTitle:          opts.WindowTitle,
		BridgeSwitchEndpoint: opts.BridgeSwitchEndpoint,
		BridgeWait:           opts.BridgeWait,
		LoadStatePath:        opts.LoadStatePath,
	}
}

// Validate fails closed if opts contains unsupported or inconsistent fields.
func (opts Arm64LaunchOptions) Validate() error {
	return opts.baseOptions().validateCommon(
		[]string{"", "auto", "uac", "dsound", "none"},
		"port forwarding requires networking enabled",
		"FyRun ARM64 does not support audio backend",
	)
}

// CheckManagedHelp verifies that `fyrun arm64 --help` advertises every flag
// required by opts and media.
func (opts Arm64LaunchOptions) CheckManagedHelp(help string, media Arm64Media) error {
	if err := opts.Validate(); err != nil {
		return err
	}
	flags := []string{
		"--machine-profile", "--firmware", "--ecid", "--serial", "--cpus", "--memory-mib",
		"--engine", "--pauth", "--realtime", "--vmapple-aux", "--virtio-blk",
		"--backing-root", "--reims-gpu-lib", "--display", "--pool-mib",
		"--control", "--serial-log", "--quiet-serial",
	}
	if strings.TrimSpace(media.ConfigBlob) != "" {
		flags = append(flags, "--load-blob")
	}
	return opts.baseOptions().checkCommonHelp(help, flags, arm64AudioEnabled(opts), "--usb-uac", nil, " for arm64")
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
		"--serial", Arm64SerialNumber(ecid),
		"--cpus", strconv.Itoa(m.CPUs),
		"--memory-mib", strconv.Itoa(m.MemoryMiB),
		"--engine", "auto",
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
	return opts.baseOptions().appendCommonArgs(args, arm64AudioEnabled(opts), "--usb-uac", nil), nil
}

// ResolveArm64Executable resolves the installed FyRun binary for ARM64 vmapple
// (or REIMS_FYRUN_EXE override for local development).
func (m Manager) ResolveArm64Executable() (exePath, runtimeDir string, err error) {
	return m.resolveExecutable("install FyRun runtime for ARM64 macOS", (*rt.Installed).CheckFyRunArm64MacOS)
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
	logPath, serialPath, err := prepareManagedLogs(opts.VMDir, attempt)
	if err != nil {
		return nil, err
	}
	endpoint := ControlEndpoint(opts.VMDir)
	args, err := opts.BuildManagedArgs(media, root, endpoint, serialPath)
	if err != nil {
		return nil, err
	}
	return launchManagedProcess(ctx, opts.baseOptions(), exe, endpoint, args, logPath, serialPath, opts.Env, attempt)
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

// ScreenshotToPath writes the active scanout PNG to targetPath, which the
// caller may already have reserved as an empty file.
func (c ConsoleClient) ScreenshotToPath(ctx context.Context, targetPath string) error {
	if strings.TrimSpace(targetPath) == "" {
		return errors.New("screenshot path is required")
	}
	data, err := c.ScreenshotPNG(ctx)
	if err != nil {
		return err
	}
	return os.WriteFile(targetPath, data, 0o600)
}
