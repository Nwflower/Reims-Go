package macosdriver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/qmp"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

const (
	keyOfflineHelper    = "reimshelp"
	keyProvisionDisk    = "reimsprov"
	keyKernelIrqchip    = "kernel-irqchip"
	keyNestedVirt       = "nested-virt"
	keyWin10ColdReboot  = "win10-cold-reboot"
	keyHostMemorySMBIOS = "host-memory-smbios"
)

func optionEnabled(fn func() bool) bool { return fn == nil || fn() }

func startLog(w io.Writer, line string) {
	if w != nil && strings.TrimSpace(line) != "" {
		_, _ = fmt.Fprintln(w, line)
	}
}

func checkHostStartPrereqs(cfg config.Config, c *reims.Client, active rt.Installed, cur reims.VMDetail, rep host.Report, stdout io.Writer) error {
	prep, err := startprep.New(cfg, func(line string) { startLog(stdout, line) })
	if err != nil {
		return err
	}
	prep.Client, prep.Runtime = c, active
	if err := prep.CheckVirtualization(rep); err != nil {
		return err
	}
	return prep.CheckMemory(cur.Memory, rep)
}

func (d *ReimsMacOSDriver) Start(ctx context.Context, req driver.StartRequest) (driver.StartResult, error) {
	return d.startWithHost(ctx, req, host.Inspect)
}

func (d *ReimsMacOSDriver) startWithHost(ctx context.Context, req driver.StartRequest, inspect func(string) host.Report) (driver.StartResult, error) {
	ref := driver.NewVMRef(req.Ref.DriverID, req.Ref.Name)
	if ref.DriverID != d.ID() || ref.Name == "" || d.opts.OwnerID == "" {
		return driver.StartResult{}, fmt.Errorf("invalid macOS start request for %s:%s", ref.DriverID, ref.Name)
	}
	if d.fyRun {
		return d.startFyRun(ctx, req, false, nil, inspect)
	}
	stdout, stderr := req.Stdout, req.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	c, active, err := d.startClient()
	if err != nil {
		return driver.StartResult{}, err
	}
	cur, release, err := startprep.LockVM(ctx, c, ref.Name)
	if err != nil {
		return driver.StartResult{}, err
	}
	defer release()
	cfg := d.getConfig()
	originalArgs := cur.ExtraArgs
	suspended, err := prepareColdStart(ctx, cur, cfg.TempDir(), stdout, stderr)
	if err != nil {
		return driver.StartResult{}, err
	}
	allowed := filterGuestTools(&cur, &req, cfg.DataRoot)
	if suspended {
		cur.ExtraArgs = originalArgs
		if !allowed {
			if err := checkResumeMedia(c, active, cur, false); err != nil {
				return driver.StartResult{}, err
			}
		}
		var intentEnv []string
		for _, in := range req.Intents {
			for k, v := range in.Env {
				intentEnv = append(intentEnv, k+"="+v)
			}
		}
		return d.resumeLocked(ctx, c, active, cur, intentEnv, stdout, stderr, inspect)
	}
	if !allowed && pendingProvision(cur) {
		if err := builtin.CheckProvision(installer.ProvisionImagePath(cur.Directory), false); err != nil {
			return driver.StartResult{}, err
		}
	}
	if cur.State == "running" {
		return driver.StartResult{}, errors.New(i18n.T(cfg.Locale, "vm.already_running", ref.Name))
	}
	headless := vmstart.Headless(ctx)
	releaseDevices, err := c.PrepareDevices(ctx, cur)
	if err != nil {
		return driver.StartResult{}, err
	}
	defer releaseDevices()
	if headless && !c.SupportsStartHeadless() {
		return driver.StartResult{}, i18n.NewCodedError(c.Locale, "E_HEADLESS_UNSUPPORTED_RUNTIME", "err.headless.unsupported_runtime", nil, nil)
	}
	if d.opts.PrepareNetwork != nil {
		releaseNet, err := d.opts.PrepareNetwork(ctx, ref.Name, false)
		if err != nil {
			return driver.StartResult{}, err
		}
		if releaseNet != nil {
			defer releaseNet()
		}
	}
	rep := inspect(cfg.DataRoot)
	if err := checkHostStartPrereqs(cfg, c, active, cur, rep, stdout); err != nil {
		return driver.StartResult{}, err
	}

	ledger, err := plugin.LoadArgLedger(cur.Directory)
	if err != nil {
		return driver.StartResult{}, fmt.Errorf("read start argument ledger: %w", err)
	}
	if d.opts.MigrateLedger != nil {
		d.opts.MigrateLedger(ledger)
	}
	baseArgs := startBaseArgs(cur.ExtraArgs, d.opts.ManagedByDesktop, req.ActivePlugins)
	userExtraArgs := plugin.UserExtraArgs(baseArgs, ledger)
	ownerIntent, consumeProvisionStaged, err := d.prepareStart(ctx, cfg, c, active, ref.Name, cur, rep, userExtraArgs, stdout)
	if err != nil {
		return driver.StartResult{}, err
	}
	compat := d.prepareWHPXFallback(cfg, active, cur.Directory, userExtraArgs, rep, &ownerIntent, ledger)
	compat.Headless = headless
	intents := append(append([]plugin.StartIntent(nil), req.Intents...), ownerIntent)
	reconciled := plugin.ReconcileStartIntentsForDriver(baseArgs, ledger, req.ActivePlugins, d.opts.OwnerID, intents)
	reconciled.Changed = strings.TrimSpace(originalArgs) != reconciled.ExtraArgs
	for _, warning := range reconciled.Warnings {
		startLog(stderr, "[plugin] "+warning)
	}
	c.Env = append(c.Env, reconciled.Env...)
	var nativeAspectLock bool
	if !headless {
		nativeAspectLock, err = PrepareColdStartDisplay(ctx, c, &cur, rep.Displays, vmstart.LineWriter(func(line string) { startLog(stdout, line) }))
		if err != nil {
			return driver.StartResult{}, err
		}
		if d.opts.ManagedByDesktop && active.Manifest.HasCapability("client-window-close") {
			c.Env = append(c.Env, vmstart.CloseRequestEnv(ref.Name)...)
		}
	}
	if reconciled.Changed {
		if err := c.Set(ctx, reims.SetOpts{Name: ref.Name, ExtraArgs: &reconciled.ExtraArgs}, io.Discard, io.Discard); err != nil {
			return driver.StartResult{}, fmt.Errorf("apply reconciled start arguments: %w", err)
		}
	}
	if err := plugin.SaveArgLedger(cur.Directory, ledger); err != nil {
		return driver.StartResult{}, fmt.Errorf("save start argument ledger: %w", err)
	}
	if cur.State == "stopped" {
		if err := vmstart.ClearNativeAspectLockRuntime(cur.Directory); err != nil {
			return driver.StartResult{}, fmt.Errorf("clear native aspect lock record: %w", err)
		}
	}
	if err := c.StartWithCompatOptions(ctx, ref.Name, compat, stdout, stderr, func(msg string) { startLog(stderr, msg) }); err != nil {
		return driver.StartResult{}, err
	}
	if nativeAspectLock {
		recordNativeAspectLock(cur.Directory, stderr)
	}
	if consumeProvisionStaged {
		installer.ClearProvisionStagedMarker(cur.Directory)
	}
	return driver.StartResult{PostStart: reconciled.PostStart, NativeWindowAspectLock: nativeAspectLock}, nil
}

// Check again after acquiring the VM lock. A policy change can overtake
// before-start hooks, including the environment used on resume.
func filterGuestTools(cur *reims.VMDetail, req *driver.StartRequest, root string) bool {
	choice := builtin.StoredGuestChoice(root, cur.Name)
	if (choice == nil || *choice) && (req.ActivePlugins == nil || req.ActivePlugins[builtin.IDGuestTools]) && builtin.GuestToolsAllowed(cur.Directory, cur.ExtraArgs) {
		return true
	}
	cur.ExtraArgs = reims.StripGuestToolsNetworkArgs(reims.StripGuestToolsArgs(cur.ExtraArgs))
	clear := plugin.StartIntent{PluginID: builtin.IDGuestTools, ClearKeys: []string{"guest-tools-network", "reimstools"}}
	intents := make([]plugin.StartIntent, 0, len(req.Intents))
	for _, in := range req.Intents {
		if in.PluginID != builtin.IDGuestTools {
			intents = append(intents, in)
		} else {
			clear.Warnings = append(clear.Warnings, in.Warnings...)
		}
	}
	req.Intents = append(intents, clear)
	return false
}

func recordNativeAspectLock(vmDir string, stderr io.Writer) {
	pid, err := vmstart.ReadQEMUPID(vmDir)
	if errors.Is(err, os.ErrNotExist) {
		return // The desktop can bind the PID from the next VM list.
	}
	if err != nil {
		startLog(stderr, fmt.Sprintf("Warning: read QEMU PID for native aspect lock: %v", err))
		return
	}
	createdAt, ok := host.ProcessCreateTime(uint32(pid))
	if runtime.GOOS == "windows" && (!ok || createdAt == 0) {
		startLog(stderr, fmt.Sprintf("Warning: read creation time of QEMU process %d for native aspect lock", pid))
		return
	}
	if err := vmstart.SaveNativeAspectLockRuntime(vmDir, vmstart.NativeAspectLockRuntime{PID: pid, CreatedAt: createdAt}); err != nil {
		startLog(stderr, fmt.Sprintf("Warning: save native aspect lock record: %v", err))
	}
}

// PrepareColdStartDisplay applies the monitor's recommendation before deciding
// whether the guest needs a fixed display mode.
func PrepareColdStartDisplay(ctx context.Context, c *reims.Client, cur *reims.VMDetail, displays []host.DisplayInfo, log io.Writer) (bool, error) {
	if vmstart.PrimaryDisplayOnly(ctx) {
		const key = "REIMS_VGPU_WINDOW_SCREENS"
		screens, found := reims.ReadConfiguredEnv(cur.Directory, key)
		if !found {
			screens = os.Getenv(key)
		}
		displays = vmstart.DirectStartDisplays(displays, screens)
	}
	if cur.State == "stopped" && vmstart.SupportsAutoResolution(cur.Graphics) {
		resolution, _, enabled := vmstart.ResolveAutoResolution(cur.Directory, displays, cur.Borderless, c.DisplayFixedMode)
		if enabled && resolution != "" {
			if needsAutoResolutionSync(*cur, configuredResolution(*cur), resolution) {
				if err := c.Set(ctx, reims.SetOpts{Name: cur.Name, Resolution: resolution}, log, log); err != nil {
					return false, fmt.Errorf("apply automatic display resolution: %w", err)
				}
				startLog(log, fmt.Sprintf("Auto-adjusted display resolution to %s.", resolution))
			}
			cur.Resolution = resolution
		}
	}
	if c.DisplayFixedMode && vmstart.UsesFixedGuestMode(cur.Directory, displays, cur.Borderless, cur.Resolution) {
		c.Env = append(c.Env, "REIMS_VGPU_WINDOW_FIXED_MODE=1")
	}
	return prepareWindowAspectLock(c, *cur), nil
}

func prepareWindowAspectLock(c *reims.Client, vm reims.VMDetail) bool {
	if !c.WindowAspectLock || !vmstart.SupportsAspectLock(vm.Graphics) {
		return false
	}
	const key = vmstart.WindowAspectLockEnv
	if vmstart.ReadVMDisplay(vm.Directory).LockAspectRatio {
		c.Env = append(c.Env, key+"=1")
	}
	// reims-ctl applies the VM's extra_env over the inherited process environment.
	value, configured := reims.ReadConfiguredEnv(vm.Directory, key)
	if !configured {
		for i := len(c.Env) - 1; i >= 0; i-- {
			name, v, _ := strings.Cut(c.Env[i], "=")
			if strings.EqualFold(name, key) {
				value = v
				break
			}
		}
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func prepareColdStart(ctx context.Context, cur reims.VMDetail, tmpDir string, stdout, stderr io.Writer) (bool, error) {
	if cur.State != "stopped" {
		return false, nil
	}
	suspended, err := reims.InspectSuspendState(cur.Directory)
	if err != nil || suspended {
		return suspended, err
	}
	err = startprep.CleanStaleSuspendBeforeStart(ctx, cur.ControlSocket(tmpDir),
		func(line string) { startLog(stdout, line) },
		func(line string) { startLog(stderr, line) })
	if errors.Is(err, reims.ErrSuspendStatePresent) {
		return true, nil
	}
	return false, err
}

func (d *ReimsMacOSDriver) prepareStart(ctx context.Context, cfg config.Config, c *reims.Client, active rt.Installed, name string, cur reims.VMDetail, rep host.Report, userExtraArgs string, log io.Writer) (plugin.StartIntent, bool, error) {
	in := plugin.StartIntent{PluginID: d.opts.OwnerID}
	consumeProvisionStaged, err := d.prepareOfflineHelper(ctx, cfg, active, cur, &in)
	if err != nil {
		return in, false, err
	}
	if err := d.prepareRecoveryBoot(ctx, cfg, active, c, name, cur.Directory, log); err != nil {
		return in, false, err
	}
	if err := d.prepareGuestLang(ctx, cfg, active, cur.Directory); err != nil {
		return in, false, err
	}
	if reims.HasGuestToolsArgs(cur.ExtraArgs) && d.opts.PrepareGuestToolsImage != nil {
		if err := d.opts.PrepareGuestToolsImage(name, cur.Directory); err != nil {
			return in, false, fmt.Errorf("build Guest Tools disk image: %w", err)
		}
	}
	if err := d.prepareColdReboot(cfg, name, cur.Directory, rep, &in); err != nil {
		return in, false, err
	}
	AppendNestedVirtIntent(&in, cfg.Locale, cur.Directory, userExtraArgs, rep)
	d.prepareHostMemorySMBIOS(cfg, rep, userExtraArgs, func() bool {
		return reims.ProbeQEMUSupportsSMBIOSMemoryType(active.QemuPath(), c.Env)
	}, &in)
	return in, consumeProvisionStaged, nil
}

func pendingProvision(cur reims.VMDetail) bool {
	return !installer.HasProvisionWipePending(cur.Directory) && installer.HasProvisionImage(cur.Directory) && (cur.HasInstaller || startprep.IsRecoveryMarkerActive(cur.Directory) || installer.HasProvisionStagedMarker(cur.Directory))
}

func (d *ReimsMacOSDriver) prepareOfflineHelper(ctx context.Context, cfg config.Config, active rt.Installed, cur reims.VMDetail, in *plugin.StartIntent) (bool, error) {
	// Per-VM REIMSPROV disk stays attached while installer, active recovery mode,
	// or a freshly staged pre-boot provisioning marker is present, and is securely
	// wiped + cleared once finish_install schedules removal or the VM leaves install.
	inRecovery := startprep.IsRecoveryMarkerActive(cur.Directory)
	wipePending := installer.HasProvisionWipePending(cur.Directory)
	staged := installer.HasProvisionStagedMarker(cur.Directory)
	consumeStaged := false
	if pendingProvision(cur) {
		if err := builtin.CheckProvision(installer.ProvisionImagePath(cur.Directory), builtin.GuestToolsAllowed(cur.Directory, cur.ExtraArgs)); err != nil {
			return false, err
		}
		in.Args = append(in.Args, plugin.ArgFragment{
			PluginID: d.opts.OwnerID,
			Key:      keyProvisionDisk,
			Tokens:   qmp.SplitArgs(reims.MergeProvisionArgs("", installer.ProvisionImagePath(cur.Directory))),
			Builtin:  true,
			Priority: 84,
		})
		if !cur.HasInstaller && !inRecovery && staged {
			consumeStaged = true
		}
	} else {
		in.ClearKeys = append(in.ClearKeys, keyProvisionDisk)
		if wipePending || (!cur.HasInstaller && !inRecovery) {
			if err := installer.SecureRemoveProvisionImage(cur.Directory); err != nil {
				in.Warnings = append(in.Warnings, "could not remove offline provisioning disk (REIMSPROV): "+err.Error())
			}
		}
	}

	if !cur.HasInstaller || !reims.IsOfflineInstallerPath(cur.InstallerPath) {
		in.ClearKeys = append(in.ClearKeys, keyOfflineHelper)
		return consumeStaged, nil
	}
	blankBytes := installer.BlankDiskBytes(ctx, active.QemuImgPath(), rt.BuildChildEnv(&cfg, active), cur.DiskPath())
	helperPath, err := installer.EnsureOfflineHelperImage(cfg.XDGCacheDir(), cur.InstallerPath, blankBytes)
	if err != nil {
		return false, fmt.Errorf("prepare offline install helper disk: %w", err)
	}
	in.Args = append(in.Args, plugin.ArgFragment{PluginID: d.opts.OwnerID, Key: keyOfflineHelper,
		Tokens: qmp.SplitArgs(reims.MergeOfflineHelperArgs("", helperPath)), Builtin: true, Priority: 85})
	return consumeStaged, nil
}

func (d *ReimsMacOSDriver) prepareRecoveryBoot(ctx context.Context, cfg config.Config, active rt.Installed, c *reims.Client, name, vmDir string, log io.Writer) error {
	marker := startprep.ReadRecoveryMarker(vmDir)
	if marker != "want" && marker != "restore" {
		return nil
	}
	show, next := marker == "want", ""
	if show {
		next = "on"
	}
	if err := d.prefetchPinnedAssets(ctx, cfg, active, installer.PinnedOpenCoreAssets, log); err != nil {
		return err
	}
	w := vmstart.LineWriter(func(line string) { startLog(log, line) })
	if err := c.UpdateOpenCore(ctx, name, show, w, w); err != nil {
		return fmt.Errorf("prepare OpenCore recovery boot picker: %w", err)
	}
	startprep.WriteRecoveryMarker(vmDir, next)
	return nil
}

func (d *ReimsMacOSDriver) prepareGuestLang(ctx context.Context, cfg config.Config, active rt.Installed, vmDir string) error {
	saved := opencore.ReadSavedGuestLang(vmDir)
	if saved == "" {
		return nil
	}
	ocPath := opencore.ResolveOpenCorePath(vmDir)
	if ocPath == "" {
		return nil
	}
	env := rt.BuildChildEnv(&cfg, active)
	if _, err := opencore.PatchImagePrevLang(ctx, ocPath, saved, active.QemuImgPath(), env); err != nil {
		return fmt.Errorf("apply macOS language %s to OpenCore: %w", saved, err)
	}
	return nil
}

func (d *ReimsMacOSDriver) prepareWHPXFallback(cfg config.Config, active rt.Installed, vmDir, userArgs string, rep host.Report, in *plugin.StartIntent, ledger *plugin.ArgLedger) reims.CompatOptions {
	in.ClearKeys = append(in.ClearKeys, keyKernelIrqchip)
	if !optionEnabled(d.opts.WHPXFallbackEnabled) || reims.HasKernelIrqchipArg(userArgs) ||
		(rep.Capabilities.Provider != "" && rep.Capabilities.Provider != host.ProviderWHPX) ||
		rep.NeedsColdRebootWorkaround || active.Manifest.HasCapability("nested-virt-nonfatal") {
		return reims.CompatOptions{}
	}
	frag := plugin.ArgFragment{PluginID: d.opts.OwnerID, Key: keyKernelIrqchip,
		Tokens: qmp.SplitArgs(reims.MergeKernelIrqchipOffArgs("")), Builtin: true, Priority: 90}
	if !rep.WHPXCaps.KernelIrqchipAvailable || rep.WHPXCaps.NestedVirtProperty {
		// Retain a previously persisted fallback fragment across subsequent
		// cold starts so machines whose probe contradicts launch do not fail
		// and retry on every boot.
		for _, existing := range ledger.Owners[frag.PluginID] {
			if existing.Key == keyKernelIrqchip {
				in.Args = append(in.Args, frag)
				return reims.CompatOptions{}
			}
		}
		// A failed launch can contradict the probe. The initial reconciliation
		// clears our old fragment before this callback can run.
		return reims.CompatOptions{WHPXFallbackEnabled: true, OnWHPXFallback: func() error {
			ledger.Owners[frag.PluginID] = append(ledger.Owners[frag.PluginID], frag)
			if err := plugin.SaveArgLedger(vmDir, ledger); err != nil {
				return fmt.Errorf("save WHPX fallback argument ledger: %w", err)
			}
			return nil
		}}
	}
	in.Args = append(in.Args, frag)
	code := rep.WHPXCaps.NestedVirtProbeError
	if code == "" {
		code = "unsupported"
	}
	in.Warnings = append(in.Warnings, i18n.M(cfg.Locale, "vmstart.compat.nested_virt", i18n.Vars{"code": code}))
	return reims.CompatOptions{} // Already applied by the initial reconciliation.
}

func (d *ReimsMacOSDriver) prepareColdReboot(cfg config.Config, name, vmDir string, rep host.Report, in *plugin.StartIntent) error {
	if !d.opts.ManagedByDesktop || !rep.NeedsColdRebootWorkaround || !optionEnabled(d.opts.ColdRebootEnabled) {
		in.ClearKeys = append(in.ClearKeys, keyWin10ColdReboot)
		return nil
	}
	sockPath := qmp.RebootSocketPath(vmDir, cfg.TempDir(), name)
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o755); err != nil {
		return fmt.Errorf("prepare cold-reboot socket: %w", err)
	}
	if err := os.Remove(sockPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("replace cold-reboot socket: %w", err)
	}
	in.Args = append(in.Args, plugin.ArgFragment{PluginID: d.opts.OwnerID, Key: keyWin10ColdReboot,
		Tokens: qmp.SplitArgs(qmp.MergeWin10RebootUnixArgs("", sockPath)), Builtin: true, Priority: 95})
	in.PostStart = append(in.PostStart, plugin.PostStartAction{PluginID: d.opts.OwnerID,
		Kind: "qmp.watch_cold_reboot", Params: map[string]any{"qmp_addr": "unix:" + sockPath}})
	return nil
}

// AppendNestedVirtIntent keeps generated VMX arguments in the driver's ledger.
func AppendNestedVirtIntent(in *plugin.StartIntent, locale i18n.Locale, vmDir, userArgs string, rep host.Report) {
	in.ClearKeys = append(in.ClearKeys, keyNestedVirt)
	cfg, err := vmstart.ReadVMNestedVirt(vmDir)
	if err != nil {
		in.Warnings = append(in.Warnings, i18n.NewCodedError(locale, "E_NESTED_VMX_CONFIG", "vmstart.nested_vmx.invalid", nil, err).Error())
		return
	}
	if !cfg.Enabled {
		return
	}
	if !rep.WHPXCaps.NestedVMX || rep.NeedsColdRebootWorkaround || strings.Contains(userArgs, "kernel-irqchip=off") {
		in.Warnings = append(in.Warnings, i18n.T(locale, "vmstart.nested_vmx.unavailable"))
		return
	}
	const property = "driver=x86_64-cpu,property=vmx,value=on"
	if strings.Contains(userArgs, "-global "+property) {
		return
	}
	in.Args = append(in.Args, plugin.ArgFragment{PluginID: in.PluginID, Key: keyNestedVirt,
		Tokens: []string{"-global", property}, Builtin: true, Priority: 90})
}

// prepareHostMemorySMBIOS appends `-smbios type=17,speed=...,memory_type=...`
// by default whenever the host's RAM spec is available, overriding reims-ctl's
// hardcoded 2666 MHz DDR4 default unless the user supplies a manual type=17 arg.
func (d *ReimsMacOSDriver) prepareHostMemorySMBIOS(_ config.Config, rep host.Report, userExtraArgs string, supportsMemType func() bool, in *plugin.StartIntent) {
	if rep.MemorySpec == nil || rep.MemorySpec.SpeedMHz <= 0 {
		in.ClearKeys = append(in.ClearKeys, keyHostMemorySMBIOS)
		return
	}
	if reims.HasSMBIOSType17Arg(userExtraArgs) {
		in.ClearKeys = append(in.ClearKeys, keyHostMemorySMBIOS)
		return
	}
	incType := supportsMemType != nil && supportsMemType()
	val := reims.BuildSMBIOSType17Value(rep.MemorySpec.SpeedMHz, rep.MemorySpec.MemoryType, incType)
	if val == "" {
		in.ClearKeys = append(in.ClearKeys, keyHostMemorySMBIOS)
		return
	}
	in.Args = append(in.Args, plugin.ArgFragment{
		PluginID: d.opts.OwnerID,
		Key:      keyHostMemorySMBIOS,
		Tokens:   []string{"-smbios", val},
		Builtin:  true,
		Priority: 75,
	})
}

func startBaseArgs(extraArgs string, managedByDesktop bool, active map[string]bool) string {
	s := extraArgs
	// The CLI has no bridge callback to replace the disk it sees in the VM
	// configuration. Keep it attached if Guest Tools is still enabled.
	if managedByDesktop || (active != nil && !active[builtin.IDGuestTools]) {
		s = reims.StripGuestToolsArgs(s)
	}
	if managedByDesktop || (active != nil && !active[builtin.IDNpcapBridge]) {
		s = reims.StripPacketBridgeArgs(s)
	}
	s = reims.StripGuestToolsNetworkArgs(s)
	s = reims.StripOfflineHelperArgs(s)
	s = reims.StripProvisionArgs(s)
	s = qmp.StripLegacyWin10RebootArgs(s)
	s = reims.StripIncomingDeferArgs(s)
	return strings.TrimSpace(s)
}

func (d *ReimsMacOSDriver) fyLaunchOptions(ctx context.Context, req driver.StartRequest, cur reims.VMDetail, active rt.Installed, rep host.Report, headless bool) (fyrun.LaunchOptions, *builtin.FyRunLaunchIntent, error) {
	cfg := d.getConfig()
	exe := active.ControlPath()
	allowed := filterGuestTools(&cur, &req, cfg.DataRoot)
	adapter := builtin.FyRunAdapter{}
	if d.opts.FyRunAdapter != nil {
		adapter = *d.opts.FyRunAdapter
	}
	// The legacy network callback starts QEMU transports. Own the switch here.
	adapter.Callbacks.PrepareVMNetwork = nil
	if !allowed {
		adapter.Callbacks.LoadAndRegisterGuestTools = nil
	}
	// LoadAndRegisterGuestTools owns registration and uses the selected
	// runtime's ControlPath as its runtime-only QEMUPath.
	opts := fyrun.LaunchOptions{Name: cur.Name, VMDir: cur.Directory, Executable: exe, Headless: headless, Borderless: cur.Borderless,
		Graphics: filepath.Join(active.Dir, "bin", "reims_vgpu_c.dll"), ROM: filepath.Join(active.Dir, "share", "ReimsGraphics.rom"),
		Audio: cur.Audio, AudioBackend: cur.AudioBackend}
	doc, err := registry.ReadFyRunConfig(cur.Directory)
	if err != nil {
		return opts, nil, err
	}
	if cur.Network {
		saved := plugin.StartIntent{PluginID: d.opts.OwnerID}
		rules, _ := doc.Table("network")["forwards"].([]any)
		for _, raw := range rules {
			row, _ := raw.(map[string]any)
			rule := plugin.PortForward{HostPort: fyInt(row["host_port"]), GuestPort: fyInt(row["guest_port"]), Protocol: fyString(row["protocol"])}
			if rule.Validate() != nil || row["bind"] == "all" || fyString(row["guest_addr"]) != "" {
				return opts, nil, errors.New("FyRun requires loopback TCP forwarding to the default guest")
			}
			saved.PortForwards = append(saved.PortForwards, rule)
		}
		req.Intents = append([]plugin.StartIntent{saved}, req.Intents...)
	}
	intent, err := adapter.BuildLaunchIntent(ctx, builtin.FyRunLaunchRequest{VMName: cur.Name, VMDir: cur.Directory, DriverID: d.ID(),
		ExtraArgs: cur.ExtraArgs, AttachGuestTools: allowed && cur.GuestToolsAttached, RuntimeCaps: active.Manifest.EffectiveCapabilities(), Headless: headless,
		DisplayResolution: cur.Resolution, NetworkEnabled: &cur.Network, SSHPort: cur.SSHPort, Intents: req.Intents})
	if err != nil {
		return opts, nil, err
	}
	ok := false
	defer func() {
		if !ok {
			intent.Cleanup()
		}
	}()
	for _, warning := range intent.Warnings {
		startLog(req.Stderr, warning)
	}
	opts.Resolution, opts.WindowTitle = intent.DisplayResolution, intent.WindowTitle
	opts.Env = mergeFyRunEnv(doc, cur.GPU, rep, intent.EnvList())
	opts.Env = appendFyRunWindowEnv(opts.Env, cur.Directory, rep.Displays, cur.Borderless, opts.Resolution, headless)
	opts.Network, opts.MACAddress = intent.NetworkMode != builtin.FyRunNetModeOff, intent.MACAddress
	for _, fwd := range intent.PortForwards {
		if err = fwd.Validate(); err != nil {
			return opts, nil, err
		}
		if intent.NetworkMode != builtin.FyRunNetModeNAT || fwd.Protocol == "udp" {
			return opts, nil, errors.New("FyRun port forwarding requires TCP and NAT")
		}
		opts.PortForwards = append(opts.PortForwards, fwd.FlagValue())
	}
	for _, extra := range intent.ExtraNVMe {
		opts.ExtraNVMe = append(opts.ExtraNVMe, fyrun.NVMeAttach{Path: extra.Path, ReadOnly: extra.ReadOnly})
	}
	if cur.NetworkMode == "custom" || cur.NetworkMode == "bridge" && intent.NetworkMode != builtin.FyRunNetModeBridge {
		return opts, nil, errors.New("repair the VM network configuration or enable the bridge plugin before starting FyRun")
	}
	if intent.NetworkMode == builtin.FyRunNetModeBridge {
		if req.ActivePlugins != nil && !req.ActivePlugins[builtin.IDNpcapBridge] {
			return opts, nil, errors.New("Npcap bridge plugin is disabled")
		}
		rec, err := reims.ReadNetworkRecord(cur.Directory)
		if err != nil {
			return opts, nil, err
		}
		request := vmstart.BridgeRequest{VMDir: cur.Directory, FyRunPath: exe, GuestMAC: intent.MACAddress, AdapterGUID: rec.UplinkGUID}
		bridge, endpoint, err := request.PrepareFyRun(ctx)
		if err != nil {
			return opts, nil, err
		}
		intent.OnCleanup(bridge.Close)
		opts.BridgeSwitchEndpoint, opts.BridgeWait = endpoint, bridge.WaitConnected
	}
	periph := ReadFyRunPeripherals(doc, cur.Directory)
	opts.Trackpad = periph.Trackpad
	opts.USBHostPath = periph.USBHostPath
	opts.VirtioFS = periph.VirtioFS
	if periph.Wireless {
		if periph.WirelessBus != "" {
			opts.WirelessBusEndpoint = periph.WirelessBus
		} else {
			ep, stopHub, err := StartFyRunWirelessHub(ctx, exe, cur.Directory)
			if err != nil {
				return opts, nil, err
			}
			intent.OnCleanup(stopHub)
			opts.WirelessBusEndpoint = ep
		}
	}
	if err = attachFyInstaller(ctx, cfg, cur, allowed, &opts); err != nil {
		return opts, nil, err
	}
	ok = true
	return opts, intent, nil
}

func attachFyInstaller(ctx context.Context, cfg config.Config, cur reims.VMDetail, allowed bool, opts *fyrun.LaunchOptions) error {
	attach := func(path string) {
		opts.ExtraNVMe = append(opts.ExtraNVMe, fyrun.NVMeAttach{Path: path, ReadOnly: true})
	}
	if cur.HasInstaller {
		mediaPath, err := installer.EnsureRawInstallerMedia(ctx, cur.InstallerPath, cur.Directory)
		if err != nil {
			return fmt.Errorf("prepare installer media: %w", err)
		}
		attach(mediaPath)
		if reims.IsOfflineInstallerPath(cur.InstallerPath) {
			img := fyrun.ImgClient{Exe: opts.Executable}
			verifier := installer.BlankDiskVerifier{CheckBlank: img.IsBlankDisk, InspectSize: func(ctx context.Context, path string) (uint64, error) {
				info, err := img.Info(ctx, path)
				return info.VirtualSize, err
			}}
			helper, err := installer.EnsureOfflineHelperImage(cfg.XDGCacheDir(), cur.InstallerPath, verifier.BlankDiskBytes(ctx, cur.DiskPath()))
			if err != nil {
				return err
			}
			attach(helper)
		}
	}
	if pendingProvision(cur) {
		path := installer.ProvisionImagePath(cur.Directory)
		if err := builtin.CheckProvision(path, allowed); err != nil {
			return err
		}
		attach(path)
	} else if installer.HasProvisionWipePending(cur.Directory) {
		return installer.SecureRemoveProvisionImage(cur.Directory)
	}
	return nil
}

func (d *ReimsMacOSDriver) prepareFyBoot(ctx context.Context, active rt.Installed, cur reims.VMDetail, resume bool) error {
	guard := d.guard()
	if err := guard.Check(cur.Directory, cur.Name, "launching FyRun"); err != nil {
		return err
	}
	if !resume {
		if err := registry.RepairFyRunConfigLocked(ctx, cur.Directory); err != nil {
			return err
		}
	}
	migrator := FyRunMigrator{Store: d.store(), FyRunExe: active.ControlPath(), Guard: guard}
	report, err := migrator.Preflight(ctx, cur.Directory)
	if err != nil {
		return err
	}
	if err = validateMigrationBlockers(report, MigrateOptions{}); err != nil {
		return err
	}
	if report.OpenCoreStatus.Classification != opencore.EFIClassStandard {
		return fmt.Errorf("%w: custom EFI detected, restore standard OpenCore before starting FyRun", ErrMigrationBlocked)
	}
	if report.StorageBus != "nvme" || !report.OpenCoreStatus.Ready || report.OpenCoreStatus.LegacyWireless {
		return fmt.Errorf("%w: migrate to NVMe and VirtualSMC OpenCore before starting FyRun (%s)", ErrMigrationBlocked, strings.Join(report.Actions, ", "))
	}
	if resume {
		return nil
	}
	if err := migrator.syncFyRunGraphicsLocked(ctx, report); err != nil {
		return err
	}
	marker := startprep.ReadRecoveryMarker(cur.Directory)
	if marker == "want" || marker == "restore" {
		return d.refreshFyPicker(ctx, cur, fyrun.ImgClient{Exe: active.ControlPath()}, marker == "want")
	}
	if cur.GuestLang != "" {
		_, err = opencore.PatchImagePrevLang(ctx, report.OpenCorePath, cur.GuestLang, "", nil)
	}
	return err
}
