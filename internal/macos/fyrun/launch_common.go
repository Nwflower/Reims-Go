package fyrun

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/reims"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// backingRoots lists the folders FyRun may open this VM's disks from: those of
// its disks and of every disk they build on, which may be on any drive, then
// the data root. A runtime whose help does not call the option repeatable
// refuses a second folder, so it gets the data root alone.
func backingRoots(help, dataRoot string, disks ...string) ([]string, error) {
	var roots []string
	if !slices.ContainsFunc(strings.Split(help, "\n"), func(line string) bool {
		return strings.Contains(line, "--backing-root") && strings.Contains(line, "repeatable")
	}) {
		disks = nil
	}
	add := func(dir string) error {
		dir, err := filepath.Abs(dir)
		if err == nil && !slices.ContainsFunc(roots, func(have string) bool { return strings.EqualFold(have, dir) }) {
			roots = append(roots, dir)
		}
		return err
	}
	for _, disk := range disks {
		if reims.IsWindowsRawDevicePath(disk) {
			continue
		}
		if err := add(filepath.Dir(disk)); err != nil {
			return nil, err
		}
		var addErr error
		if err := reims.VisitDiskBackings(disk, func(parent string) bool {
			addErr = add(filepath.Dir(parent))
			return addErr != nil
		}); err != nil || addErr != nil {
			return nil, errors.Join(err, addErr)
		}
	}
	root, err := filepath.Abs(dataRoot)
	if err != nil {
		return nil, err
	}
	return append(roots, root), nil
}

func appendBackingRoots(args, roots []string) []string {
	for _, root := range roots {
		args = append(args, "--backing-root", root)
	}
	return args
}

func (opts LaunchOptions) validateCommon(allowedAudio []string, portForwardErr, audioErrPrefix string) error {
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
		return errors.New(portForwardErr)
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
		backend := strings.ToLower(strings.TrimSpace(opts.AudioBackend))
		if !slices.Contains(allowedAudio, backend) {
			return fmt.Errorf("%s %q", audioErrPrefix, opts.AudioBackend)
		}
	}
	if strings.ContainsAny(opts.WindowTitle, "\x00\r\n") {
		return errors.New("window title must not contain control characters")
	}
	return nil
}

func (opts LaunchOptions) checkCommonHelp(help string, flags []string, audioEnabled bool, audioFlag string, extraFlags []string, missingSuffix string) error {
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
	if audioEnabled {
		flags = append(flags, audioFlag)
	}
	flags = append(flags, extraFlags...)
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
			return fmt.Errorf("installed FyRun runtime does not advertise %s%s", flag, missingSuffix)
		}
	}
	return nil
}

func (opts LaunchOptions) appendCommonArgs(args []string, audioEnabled bool, audioFlag string, extraArgs []string) []string {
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
	if audioEnabled {
		args = append(args, audioFlag)
	}
	args = append(args, extraArgs...)
	if opts.LoadStatePath != "" {
		args = append(args, "--load-state", opts.LoadStatePath)
	}
	return args
}

func (m Manager) resolveExecutable(missingPrefix string, check func(*rt.Installed) error) (exePath, runtimeDir string, err error) {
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
		return "", "", fmt.Errorf("%s: %w", missingPrefix, err)
	}
	if err = check(inst); err != nil {
		return "", "", err
	}
	return inst.ControlPath(), inst.Dir, nil
}

func prepareManagedLogs(vmDir string, attempt int) (logPath, serialPath string, err error) {
	logsDir := filepath.Join(vmDir, "logs")
	logPath = filepath.Join(logsDir, "fyrun.log")
	serialPath = filepath.Join(logsDir, "fyrun-serial.log")
	if attempt > 1 {
		if err := os.Remove(serialPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
	}
	return logPath, serialPath, nil
}

// A callback belongs to one desktop launch. A CLI or headless launch must
// never inherit another VM's close target from the parent environment.
func managedEnv(extra []string) []string {
	base := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return strings.HasPrefix(strings.ToUpper(key), "REIMS_GO_VM_CLOSE_")
	})
	return append(base, extra...)
}

func launchManagedProcess(
	ctx context.Context,
	pubOpts LaunchOptions,
	exe, endpoint string,
	args []string,
	logPath, serialPath string,
	env []string,
	attempt int,
) (ManagedProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	launcher := ExecLauncher{
		Executable: exe,
		Args:       args,
		Dir:        pubOpts.VMDir,
		Endpoint:   endpoint,
		Headless:   pubOpts.Headless,
		LogPath:    logPath,
		SerialLog:  serialPath,
		Env:        managedEnv(env),
	}
	// ExecLauncher must not wait for a ping. RVS1 checks our state before
	// permitting the network connection that can unblock the first ping.
	p, err := launcher.Launch(ctx, attempt)
	if err != nil {
		return nil, err
	}
	return publishAndWait(ctx, pubOpts, p, waitControlReady)
}
